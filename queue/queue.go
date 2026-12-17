// Package queue keeps work that has to be done in a SQLite database, so that a list of a
// hundred thousand things outlives the program that was doing them.
//
//	db, err := sql.Open("sqlite", "work.db?_pragma=journal_mode(wal)&_pragma=busy_timeout(5000)")
//	store, err := queue.Open(ctx, db)
//	q, err := store.Queue(ctx, "uploads")
//	go q.Run(ctx, 4, func(ctx context.Context, job queue.Job, progress queue.Progress) error {
//		return upload(ctx, job.Data, progress)
//	})
//	id, err := q.New(ctx, queue.Batch{Title: "my photos"}, slices.Values(jobs))
//
// The driver is the caller's choice: this package imports none. What a job is, and how
// it is done, is also the caller's business: here it has a kind, some bytes and a size.
//
// Jobs come in batches, which is what a person asks for at once. A queue can be paused, a
// batch can be canceled, and what failed can be tried again. A failure that is not about
// the job but about everything, like having no network, does not cost it anything: see
// [Hold]. If the program ends, or dies, what was not finished is done the next time.
//
// A database is for one program at a time: two would do the same work twice.
package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync"
	"time"
)

// State is what there is to say of a job.
type State int

const (
	// Waiting is a job that has not been done, be it being done or not.
	Waiting State = iota
	Done
	// Skipped is one that had nothing to do: see [ErrSkipped].
	Skipped
	Failed
	Canceled

	states = iota
)

func (s State) String() string {
	if s < 0 || int(s) >= states {
		return fmt.Sprintf("state %d", int(s))
	}
	return [states]string{"waiting", "done", "skipped", "failed", "canceled"}[s]
}

// Job is something to do.
type Job struct {
	ID    int64
	Batch int64

	// Key tells it from the others of its batch: to add one that is already there does
	// nothing. So what finds the jobs can be a job too, and be done again from the
	// beginning if it was interrupted. With an empty one nothing is looked at.
	Key  string
	Kind string
	Data []byte // what whoever does it has to know
	Size int64  // how much it counts in the totals

	State State
	Tries int       // how many times it has failed
	Error string    // why, the last time
	Ended time.Time // when it got to the state it has
}

// Tally is an amount of jobs, and what their sizes add up to.
type Tally struct{ Jobs, Size int64 }

func (t *Tally) add(jobs, size int64) { t.Jobs, t.Size = t.Jobs+jobs, t.Size+size }

// Batch is a group of jobs that were asked for together.
type Batch struct {
	ID    int64
	Title string
	Data  []byte // whatever the caller wants to remember of it
	Added time.Time

	// How its jobs are. The ones that are being done also count among the ones that
	// wait, because they would if the program ended now.
	Waiting, Done, Skipped, Failed, Canceled, Running Tally
	// Moved is how much is done of the ones that are being done.
	Moved int64
}

// Finished tells whether there is nothing left to do.
func (b Batch) Finished() bool { return b.Waiting.Jobs == 0 }

func (b *Batch) tally(s State) *Tally {
	return [states]*Tally{&b.Waiting, &b.Done, &b.Skipped, &b.Failed, &b.Canceled}[s]
}

// ErrSkipped is for a Do to say that there was nothing to do. It can be wrapped.
var ErrSkipped = errors.New("there was nothing to do")

// What the context of a job says when it ends before its time.
var (
	ErrPaused   = errors.New("the queue was paused")
	ErrCanceled = errors.New("it was canceled")
)

// ErrNoBatch is for a batch that is not there, or no longer is.
var ErrNoBatch = errors.New("there is no such batch")

// held is an error that is not about the job.
type held struct{ error }

func (h held) Unwrap() error { return h.error }

// Hold is for a Do to say that what went wrong is not the job: there is no network, or
// the other end is down, and any other job would fail the same. The job goes back to the
// queue, behind the others, and nothing else begins until a while has passed: some seconds
// the first time, and up to some minutes if it goes on. Then one job is tried alone, and
// when one goes well all goes on.
//
// If it is always the same job that says so, while others go well, it was the job after
// all, and after some times it fails like any other.
func Hold(err error) error { return held{err} }

const (
	firstHold = 5 * time.Second
	longHold  = 5 * time.Minute
	strikes   = 3
)

// Store is a database with queues.
type Store struct {
	db *sql.DB

	mu     sync.Mutex // whoever writes: SQLite takes one at a time
	queues map[string]*Queue
}

var schema = []string{
	`CREATE TABLE IF NOT EXISTS queue_batches (
		id    INTEGER PRIMARY KEY AUTOINCREMENT,
		queue TEXT NOT NULL,
		title TEXT NOT NULL,
		data  BLOB,
		added INTEGER NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS queue_jobs (
		id    INTEGER PRIMARY KEY AUTOINCREMENT,
		queue TEXT NOT NULL,
		batch INTEGER NOT NULL,
		key   TEXT NOT NULL,
		kind  TEXT NOT NULL,
		data  BLOB,
		size  INTEGER NOT NULL,
		state INTEGER NOT NULL DEFAULT 0,
		tries INTEGER NOT NULL DEFAULT 0,
		error TEXT NOT NULL DEFAULT '',
		ended INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS queue_jobs_next ON queue_jobs (queue, state, id)`,
	`CREATE INDEX IF NOT EXISTS queue_jobs_batch ON queue_jobs (batch, state, id)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS queue_jobs_key ON queue_jobs (batch, key) WHERE key <> ''`,
}

// Open prepares a database to have queues in it, along with whatever else it has. The
// database goes on being the caller's, to close it when no queue is running any more.
func Open(ctx context.Context, db *sql.DB) (*Store, error) {
	for _, stmt := range schema {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return nil, fmt.Errorf("preparing the queues: %w", err)
		}
	}
	return &Store{db: db, queues: map[string]*Queue{}}, nil
}

// Queue returns the queue of a name, which is always the same one, with all that was in
// it the last time. It does nothing until it is run.
func (s *Store) Queue(ctx context.Context, name string) (*Queue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q := s.queues[name]; q != nil {
		return q, nil
	}
	q := &Queue{store: s, name: name, wake: make(chan struct{}, 1), batches: map[int64]*Batch{}, running: map[int64]*running{}, trouble: map[int64]*trouble{}}
	rows, err := s.db.QueryContext(ctx, `SELECT id, title, data, added FROM queue_batches WHERE queue = ?`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		b := new(Batch)
		var added int64
		if err := rows.Scan(&b.ID, &b.Title, &b.Data, &added); err != nil {
			return nil, err
		}
		b.Added = time.UnixMilli(added)
		q.batches[b.ID] = b
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for id := range q.batches {
		if err := q.count(ctx, id); err != nil {
			return nil, err
		}
	}
	s.queues[name] = q
	return q, nil
}

// Queue is a list of jobs, done in the order they were added. It is safe for concurrent
// use.
type Queue struct {
	store *Store
	name  string
	wake  chan struct{} // something changed for whoever waits for work

	// mu is never held while waiting for the database to write something long. When
	// both are needed, that of the store goes first.
	mu      sync.Mutex
	batches map[int64]*Batch
	running map[int64]*running
	trouble map[int64]*trouble // the jobs that were held
	paused  bool
	working bool
	workers int
	moved   int64

	heldUntil time.Time
	heldFor   time.Duration // zero is that nothing is wrong
	heldWhy   error
	worked    int64 // how many jobs have ended well

	broken error // why nothing more can be done: the database does not take it
}

type running struct {
	job         Job
	done, total int64
	since       time.Time
	cancel      context.CancelCauseFunc
}

// trouble is what is remembered of a job that was held.
type trouble struct {
	worked  int64 // how many had ended well by then
	strikes int
}

// count works out how the jobs of a batch are from what the database says.
func (q *Queue) count(ctx context.Context, batch int64) error {
	rows, err := q.store.db.QueryContext(ctx, `SELECT state, count(*), sum(size) FROM queue_jobs WHERE batch = ? GROUP BY state`, batch)
	if err != nil {
		return err
	}
	defer rows.Close()
	var sums [states]Tally
	for rows.Next() {
		var state State
		var t Tally
		if err := rows.Scan(&state, &t.Jobs, &t.Size); err != nil {
			return err
		}
		if state >= 0 && int(state) < states {
			sums[state] = t
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if b := q.batches[batch]; b != nil {
		for s := range states {
			*b.tally(State(s)) = sums[s]
		}
	}
	return nil
}

// poke tells whoever waits for work to look again.
func (q *Queue) poke() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// New adds a batch, of which only the Title and the Data matter, with its jobs, if they
// are known already, and returns its ID. There can be any number of jobs: they are added
// as they come, and the first ones can be done before the last ones are known.
func (q *Queue) New(ctx context.Context, batch Batch, jobs iter.Seq[Job]) (id int64, err error) {
	b := &Batch{Title: batch.Title, Data: batch.Data, Added: time.Now()}
	q.store.mu.Lock()
	res, err := q.store.db.ExecContext(ctx, `INSERT INTO queue_batches (queue, title, data, added) VALUES (?, ?, ?, ?)`, q.name, b.Title, b.Data, b.Added.UnixMilli())
	if err == nil {
		b.ID, err = res.LastInsertId()
	}
	if err == nil {
		q.mu.Lock()
		q.batches[b.ID] = b
		q.mu.Unlock()
	}
	q.store.mu.Unlock()
	if err != nil {
		return 0, err
	}
	if jobs != nil {
		err = q.Add(ctx, b.ID, jobs)
	}
	return b.ID, err
}

// atOnce is how many jobs go to the database in one go.
const atOnce = 500

// Add adds jobs to a batch that is there. Of each one only the Key, the Kind, the Data
// and the Size matter.
func (q *Queue) Add(ctx context.Context, batch int64, jobs iter.Seq[Job]) error {
	some := make([]Job, 0, atOnce)
	for j := range jobs {
		if some = append(some, j); len(some) < atOnce {
			continue
		}
		if err := q.add(ctx, batch, some); err != nil {
			return err
		}
		some = some[:0]
	}
	if len(some) == 0 {
		return nil
	}
	return q.add(ctx, batch, some)
}

func (q *Queue) add(ctx context.Context, batch int64, jobs []Job) error {
	q.store.mu.Lock()
	defer q.store.mu.Unlock()
	q.mu.Lock()
	b := q.batches[batch]
	q.mu.Unlock()
	if b == nil {
		return ErrNoBatch
	}
	args := make([]any, 0, len(jobs)*6)
	size := int64(0)
	for _, j := range jobs {
		size += max(j.Size, 0)
		args = append(args, q.name, batch, j.Key, j.Kind, j.Data, max(j.Size, 0))
	}
	values := strings.TrimSuffix(strings.Repeat("(?, ?, ?, ?, ?, ?), ", len(jobs)), ", ")
	res, err := q.store.db.ExecContext(ctx, `INSERT OR IGNORE INTO queue_jobs (queue, batch, key, kind, data, size) VALUES `+values, args...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != int64(len(jobs)) { // some were there
		if err := q.count(ctx, batch); err != nil {
			return err
		}
	} else {
		q.mu.Lock()
		b.Waiting.add(n, size)
		q.mu.Unlock()
	}
	q.poke()
	return nil
}

// Progress is how a Do tells how much is done of a job, and of how much. Both can go
// back.
type Progress func(done, total int64)

// Do does a job. An error is why it could not be done, except the ones that come from
// the context, when the job has to end before its time.
type Do func(ctx context.Context, job Job, progress Progress) error

// Run does what there is in the queue and what is added to it, some jobs at a time, until
// the context ends, or the database fails. The ones that are being done then are
// interrupted, and done again the next time.
func (q *Queue) Run(ctx context.Context, workers int, do Do) error {
	q.mu.Lock()
	if q.working {
		q.mu.Unlock()
		return errors.New("the queue is already being worked on")
	}
	q.working = true
	q.workers = max(workers, 1)
	q.mu.Unlock()
	var wg sync.WaitGroup
	defer func() {
		wg.Wait()
		q.mu.Lock()
		q.working = false
		q.mu.Unlock()
	}()
	for {
		wait := time.Hour
		r, jctx, err := q.next(ctx, &wait)
		if err != nil {
			return err
		}
		if r != nil {
			wg.Go(func() { q.do(jctx, r, do) })
			continue
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-q.wake:
		case <-time.After(wait):
		}
	}
}

// Workers changes how many jobs are done at once, while the queue runs. The ones that are
// being done go on.
func (q *Queue) Workers(n int) {
	q.mu.Lock()
	q.workers = max(n, 1)
	q.mu.Unlock()
	q.poke()
}

// next takes the job that has to be done now, if there is one. wait is how long there is
// to wait, at most, to ask again.
func (q *Queue) next(ctx context.Context, wait *time.Duration) (*running, context.Context, error) {
	q.store.mu.Lock()
	defer q.store.mu.Unlock()
	q.mu.Lock()
	defer q.mu.Unlock()
	if ctx.Err() != nil {
		return nil, nil, context.Cause(ctx)
	}
	if q.broken != nil {
		return nil, nil, q.broken
	}
	if left := time.Until(q.heldUntil); left > 0 {
		*wait = left
		return nil, nil, nil
	}
	workers := q.workers
	if q.heldFor > 0 { // the first one after that is to see how things are
		workers = 1
	}
	if q.paused || len(q.running) >= workers {
		return nil, nil, nil
	}
	busy, troubled := make([]string, 0, len(q.running)), make([]string, 0, len(q.trouble))
	for id := range q.running {
		busy = append(busy, fmt.Sprint(id))
	}
	for id := range q.trouble {
		troubled = append(troubled, fmt.Sprint(id))
	}
	j, err := q.first(ctx, append(troubled, busy...))
	if errors.Is(err, sql.ErrNoRows) && len(troubled) > 0 {
		j, err = q.first(ctx, busy)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return nil, nil, err
	}
	jctx, cancel := context.WithCancelCause(ctx)
	r := &running{job: j, total: j.Size, since: time.Now(), cancel: cancel}
	q.running[j.ID] = r
	return r, jctx, nil
}

// first returns the first job that waits, leaving some out.
func (q *Queue) first(ctx context.Context, but []string) (j Job, err error) {
	err = q.store.db.QueryRowContext(ctx, `SELECT id, batch, key, kind, data, size, tries, error FROM queue_jobs
		WHERE queue = ? AND state = 0 AND id NOT IN (`+strings.Join(but, ",")+`) ORDER BY id LIMIT 1`, q.name).
		Scan(&j.ID, &j.Batch, &j.Key, &j.Kind, &j.Data, &j.Size, &j.Tries, &j.Error)
	return j, err
}

func (q *Queue) do(ctx context.Context, r *running, do Do) {
	err := do(ctx, r.job, func(done, total int64) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.moved += max(done-r.done, 0)
		r.done, r.total = done, total
	})
	if err != nil && ctx.Err() != nil { // whatever it says, it was told to stop
		err = stopped{context.Cause(ctx)}
	}
	q.end(r, err)
}

// stopped is why a job ended before its time.
type stopped struct{ why error }

func (s stopped) Error() string { return s.why.Error() }

// end takes note of how a job went.
func (q *Queue) end(r *running, err error) {
	q.store.mu.Lock()
	defer q.store.mu.Unlock()
	q.mu.Lock()
	defer q.mu.Unlock()
	defer q.poke()
	job := r.job
	r.cancel(nil)
	delete(q.running, job.ID)

	was := job.Size
	var hold held
	stop, isStop := err.(stopped)
	switch {
	case err == nil:
		job.State, job.Error = Done, ""
		if r.total > 0 || r.done > 0 {
			job.Size = max(r.total, r.done)
		}
		q.worked++
		q.heldFor, q.heldWhy, q.heldUntil = 0, nil, time.Time{}
	case isStop && stop.why == ErrCanceled:
		job.State, job.Error = Canceled, ""
	case isStop: // to be done another time
	case errors.Is(err, ErrSkipped):
		job.State, job.Error = Skipped, ""
	case errors.As(err, &hold):
		job.Tries++
		job.Error = err.Error()
		if q.strike(job.ID) {
			job.State = Failed
			break
		}
		if now := time.Now(); now.After(q.heldUntil) { // the ones that were going on at the same time say the same
			q.heldFor = min(max(q.heldFor*2, firstHold), longHold)
			q.heldUntil = now.Add(q.heldFor)
		}
		q.heldWhy = hold.error
	default:
		job.State, job.Error = Failed, err.Error()
		job.Tries++
	}
	if job.State != Waiting {
		delete(q.trouble, job.ID)
	}
	if b := q.batches[job.Batch]; b != nil {
		b.Waiting.add(-1, -was)
		b.tally(job.State).add(1, job.Size)
	}
	// Not with the context of the job, which may be over.
	_, err = q.store.db.Exec(`UPDATE queue_jobs SET state = ?, tries = ?, error = ?, size = ?, ended = ? WHERE id = ?`,
		int(job.State), job.Tries, job.Error, job.Size, time.Now().UnixMilli(), job.ID)
	if err != nil { // the same job would be done again and again
		q.broken = fmt.Errorf("what is done cannot be written down: %w", err)
	}
}

// strike tells whether a job that says that all is wrong has said it too many times while
// others went well.
func (q *Queue) strike(id int64) bool {
	t := q.trouble[id]
	if t == nil {
		q.trouble[id] = &trouble{worked: q.worked}
		return false
	}
	if q.worked > t.worked {
		t.strikes++
		t.worked = q.worked
	}
	return t.strikes >= strikes
}

// Pause stops all work. What is being done is interrupted, and will be done again.
func (q *Queue) Pause() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.paused = true
	for _, r := range q.running {
		r.cancel(ErrPaused)
	}
}

// Resume goes on with the work, also if it was waiting for something to get better.
func (q *Queue) Resume() {
	q.mu.Lock()
	q.paused = false
	q.heldUntil, q.heldFor, q.heldWhy = time.Time{}, 0, nil
	q.mu.Unlock()
	q.poke()
}

// Cancel gives up what is not finished of a batch.
func (q *Queue) Cancel(ctx context.Context, batch int64) error {
	q.store.mu.Lock()
	defer q.store.mu.Unlock()
	q.mu.Lock()
	b := q.batches[batch]
	var keep []string
	for id, r := range q.running {
		if r.job.Batch == batch {
			r.cancel(ErrCanceled) // it will say so itself when it ends
			keep = append(keep, fmt.Sprint(id))
		}
	}
	q.mu.Unlock()
	if b == nil {
		return ErrNoBatch
	}
	_, err := q.store.db.ExecContext(ctx, `UPDATE queue_jobs SET state = ?, ended = ? WHERE batch = ? AND state = 0 AND id NOT IN (`+strings.Join(keep, ",")+`)`,
		int(Canceled), time.Now().UnixMilli(), batch)
	return errors.Join(err, q.count(ctx, batch))
}

// CancelJobs gives up some jobs. The ones that are finished stay as they are.
func (q *Queue) CancelJobs(ctx context.Context, ids ...int64) error {
	q.store.mu.Lock()
	defer q.store.mu.Unlock()
	touched := map[int64]bool{}
	for _, id := range ids {
		q.mu.Lock()
		r := q.running[id]
		if r != nil {
			r.cancel(ErrCanceled)
		}
		q.mu.Unlock()
		if r != nil {
			continue
		}
		var batch int64
		err := q.store.db.QueryRowContext(ctx, `UPDATE queue_jobs SET state = ?, ended = ? WHERE id = ? AND queue = ? AND state = 0 RETURNING batch`,
			int(Canceled), time.Now().UnixMilli(), id, q.name).Scan(&batch)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		touched[batch] = true
	}
	for batch := range touched {
		if err := q.count(ctx, batch); err != nil {
			return err
		}
	}
	return nil
}

// Retry puts back in the queue what failed of a batch, and what was canceled too if it is
// asked for.
func (q *Queue) Retry(ctx context.Context, batch int64, canceled bool) error {
	q.store.mu.Lock()
	defer q.store.mu.Unlock()
	q.mu.Lock()
	b := q.batches[batch]
	q.mu.Unlock()
	if b == nil {
		return ErrNoBatch
	}
	also := Failed
	if canceled {
		also = Canceled
	}
	_, err := q.store.db.ExecContext(ctx, `UPDATE queue_jobs SET state = 0, ended = 0 WHERE batch = ? AND state IN (?, ?)`, batch, int(Failed), int(also))
	err = errors.Join(err, q.count(ctx, batch))
	q.poke()
	return err
}

// ErrUnfinished is why a batch cannot be forgotten.
var ErrUnfinished = errors.New("the batch is not finished")

// Forget deletes a finished batch, and its jobs, from the database.
func (q *Queue) Forget(ctx context.Context, batch int64) error {
	q.store.mu.Lock()
	defer q.store.mu.Unlock()
	q.mu.Lock()
	b := q.batches[batch]
	var busy bool
	if b != nil {
		if busy = !b.Finished(); !busy {
			delete(q.batches, batch)
		}
	}
	q.mu.Unlock()
	switch {
	case b == nil:
		return ErrNoBatch
	case busy:
		return ErrUnfinished
	}
	_, err := q.store.db.ExecContext(ctx, `DELETE FROM queue_jobs WHERE batch = ?`, batch)
	if err == nil {
		_, err = q.store.db.ExecContext(ctx, `DELETE FROM queue_batches WHERE id = ?`, batch)
	}
	return err
}

// Batches are the ones there are, the oldest first.
func (q *Queue) Batches() []Batch {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Batch, 0, len(q.batches))
	for _, b := range q.batches {
		out = append(out, *b)
	}
	slices.SortFunc(out, func(a, b Batch) int { return int(a.ID - b.ID) })
	for _, r := range q.running {
		for i := range out {
			if out[i].ID == r.job.Batch {
				out[i].Running.add(1, r.total)
				out[i].Moved += r.done
			}
		}
	}
	return out
}

// Batch returns one of them.
func (q *Queue) Batch(id int64) (Batch, error) {
	for _, b := range q.Batches() {
		if b.ID == id {
			return b, nil
		}
	}
	return Batch{}, ErrNoBatch
}

// Running is a job that is being done.
type Running struct {
	Job
	Moved, Total int64 // how much of it is done, and of how much
	Since        time.Time
}

// Status is what a queue is doing.
type Status struct {
	Paused  bool
	Running []Running // the first that began, first
	// HeldUntil is when the work goes on, if it is waiting for something to get better,
	// and HeldWhy what was wrong.
	HeldUntil time.Time
	HeldWhy   error
	// Moved is how much has been done since the queue was opened, adding up also what
	// had to be done again. How it grows is the speed.
	Moved int64
}

// Status says what the queue is doing now.
func (q *Queue) Status() Status {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := Status{Paused: q.paused, Moved: q.moved, Running: make([]Running, 0, len(q.running))}
	if time.Now().Before(q.heldUntil) {
		s.HeldUntil, s.HeldWhy = q.heldUntil, q.heldWhy
	}
	for _, r := range q.running {
		s.Running = append(s.Running, Running{Job: r.job, Moved: r.done, Total: r.total, Since: r.since})
	}
	slices.SortFunc(s.Running, func(a, b Running) int { return int(a.ID - b.ID) })
	return s
}

// Jobs returns some jobs of a batch that are in a state, in order: the ones after a given
// ID, and no more than limit.
func (q *Queue) Jobs(ctx context.Context, batch int64, state State, after int64, limit int) ([]Job, error) {
	rows, err := q.store.db.QueryContext(ctx, `SELECT id, batch, key, kind, data, size, state, tries, error, ended FROM queue_jobs
		WHERE queue = ? AND batch = ? AND state = ? AND id > ? ORDER BY id LIMIT ?`, q.name, batch, int(state), after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		var j Job
		var ended int64
		if err := rows.Scan(&j.ID, &j.Batch, &j.Key, &j.Kind, &j.Data, &j.Size, &j.State, &j.Tries, &j.Error, &ended); err != nil {
			return nil, err
		}
		if ended != 0 {
			j.Ended = time.UnixMilli(ended)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}
