package queue

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func database(t testing.TB, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)&_pragma=busy_timeout(5000)&_pragma=synchronous(normal)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func open(t testing.TB, path string) *Queue {
	t.Helper()
	s, err := Open(t.Context(), database(t, path))
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.Queue(t.Context(), "work")
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func fresh(t testing.TB) *Queue { return open(t, filepath.Join(t.TempDir(), "q.db")) }

// numbered are jobs with a key, of size 10.
func numbered(from, to int) iter.Seq[Job] {
	return func(yield func(Job) bool) {
		for i := from; i < to; i++ {
			if !yield(Job{Key: fmt.Sprint(i), Kind: "n", Data: []byte{byte(i)}, Size: 10}) {
				return
			}
		}
	}
}

// work runs a queue until the test ends or the function it returns is called, which
// returns how Run ended.
func work(t testing.TB, q *Queue, workers int, do Do) (stop func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- q.Run(ctx, workers, do) }()
	var once sync.Once
	var err error
	stop = func() error {
		once.Do(func() { cancel(); err = <-done })
		return err
	}
	t.Cleanup(func() { stop() })
	return stop
}

func eventually(t testing.TB, what string, is func() bool) {
	t.Helper()
	n := 2000
	if raced {
		n *= 10
	}
	for range n {
		if is() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("it never came to be that %s", what)
}

func finished(q *Queue, id int64) func() bool {
	return func() bool { b, err := q.Batch(id); return err == nil && b.Finished() }
}

func sums(b Batch) string {
	out := ""
	for s := range states {
		if n := b.tally(State(s)); n.Jobs != 0 || n.Size != 0 {
			out += fmt.Sprintf("%v %d (%d) ", State(s), n.Jobs, n.Size)
		}
	}
	return strings.TrimSpace(out)
}

// same checks that what is known of a batch and what is written down are the same.
func (q *Queue) same(t testing.TB, id int64, want string) {
	t.Helper()
	b, err := q.Batch(id)
	if err != nil {
		t.Fatal(err)
	}
	if got := sums(b); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if err := q.count(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if b, _ := q.Batch(id); sums(b) != want {
		t.Errorf("written down: %s\nwant          %s", sums(b), want)
	}
}

func TestDone(t *testing.T) {
	q := fresh(t)
	const n = 1234 // more than what goes in one statement
	var mu sync.Mutex
	times, most := map[string]int{}, 0
	id, err := q.New(t.Context(), Batch{Title: "some", Data: []byte("x")}, numbered(0, n))
	if err != nil {
		t.Fatal(err)
	}
	q.same(t, id, "waiting 1234 (12340)")
	work(t, q, 4, func(ctx context.Context, j Job, p Progress) error {
		mu.Lock()
		times[j.Key]++
		most = max(most, len(q.Status().Running))
		mu.Unlock()
		if j.Batch != id || j.Kind != "n" || len(j.Data) != 1 || j.Size != 10 {
			t.Errorf("%+v", j)
		}
		p(5, 10)
		p(10, 10)
		if j.Key == "7" {
			p(25, 25) // it was larger than it seemed
		}
		return nil
	})
	eventually(t, "it finishes", finished(q, id))
	if len(times) != n || most != 4 {
		t.Errorf("%d were done, %d at once", len(times), most)
	}
	for key, n := range times {
		if n != 1 {
			t.Errorf("%s was done %d times", key, n)
		}
	}
	q.same(t, id, "done 1234 (12355)")
	if s := q.Status(); len(s.Running) != 0 || s.Moved != 12355 || s.Paused || s.HeldWhy != nil {
		t.Errorf("%+v", s)
	}
	b := q.Batches()
	if len(b) != 1 || b[0].Title != "some" || string(b[0].Data) != "x" || time.Since(b[0].Added) > time.Minute {
		t.Errorf("%+v", b)
	}
	// What is added later is done too.
	if err := q.Add(t.Context(), id, numbered(n, n+10)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the rest too", func() bool { b, _ := q.Batch(id); return b.Done.Jobs == n+10 })
}

func TestOrder(t *testing.T) {
	q := fresh(t)
	var got []string
	for i := range 3 {
		if _, err := q.New(t.Context(), Batch{}, numbered(i*3, i*3+3)); err != nil {
			t.Fatal(err)
		}
	}
	stop := work(t, q, 1, func(_ context.Context, j Job, _ Progress) error { got = append(got, j.Key); return nil })
	eventually(t, "it finishes", finished(q, 3))
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if s := strings.Join(got, ""); s != "012345678" {
		t.Error(s)
	}
}

// What finds the jobs can be a job itself, and be interrupted and done again without
// doing anything twice.
func TestFoundByAJob(t *testing.T) {
	q := fresh(t)
	var mu sync.Mutex
	times, finds := map[string]int{}, 0
	id, err := q.New(t.Context(), Batch{}, slices.Values([]Job{{Kind: "find"}}))
	if err != nil {
		t.Fatal(err)
	}
	work(t, q, 3, func(ctx context.Context, j Job, _ Progress) error {
		if j.Kind != "find" {
			mu.Lock()
			times[j.Key]++
			mu.Unlock()
			return nil
		}
		finds++
		if err := q.Add(ctx, j.Batch, numbered(0, 700)); err != nil {
			return err
		}
		if finds == 1 {
			q.Pause()
			<-ctx.Done()
			return ctx.Err()
		}
		return q.Add(ctx, j.Batch, numbered(500, 1000))
	})
	eventually(t, "it pauses", func() bool { s := q.Status(); return s.Paused && len(s.Running) == 0 })
	if finished(q, id)() {
		t.Error("what finds them did not finish")
	}
	q.Resume()
	eventually(t, "it finishes", finished(q, id))
	if len(times) != 1000 || finds != 2 {
		t.Errorf("%d done, found %d times", len(times), finds)
	}
	for key, n := range times {
		if n != 1 {
			t.Errorf("%s was done %d times", key, n)
		}
	}
	q.same(t, id, "done 1001 (10000)")
}

func TestPause(t *testing.T) {
	q := fresh(t)
	id, err := q.New(t.Context(), Batch{}, numbered(0, 20))
	if err != nil {
		t.Fatal(err)
	}
	free := make(chan bool)
	work(t, q, 4, func(ctx context.Context, j Job, p Progress) error {
		p(3, 10)
		select {
		case <-free:
			return nil
		case <-ctx.Done():
			if why := context.Cause(ctx); why != ErrPaused {
				t.Errorf("%v", why)
			}
			return errors.New("something that comes from being interrupted")
		}
	})
	eventually(t, "some are being done", func() bool { b, _ := q.Batch(id); return b.Running.Jobs == 4 && b.Moved == 12 })
	b, _ := q.Batch(id)
	if sums(b) != "waiting 20 (200)" || b.Running.Size != 40 {
		t.Errorf("%+v", b)
	}
	if s := q.Status(); len(s.Running) != 4 || s.Running[0].Key != "0" || s.Running[3].Moved != 3 || s.Running[3].Total != 10 || time.Since(s.Running[0].Since) > time.Minute {
		t.Errorf("%+v", s)
	}
	q.Pause()
	eventually(t, "none is being done", func() bool { return len(q.Status().Running) == 0 })
	time.Sleep(50 * time.Millisecond)
	if s := q.Status(); !s.Paused || len(s.Running) != 0 {
		t.Errorf("%+v", s)
	}
	q.same(t, id, "waiting 20 (200)")
	if jobs, err := q.Jobs(t.Context(), id, Waiting, 0, 100); err != nil || len(jobs) != 20 || jobs[0].Tries != 0 || jobs[0].Error != "" {
		t.Errorf("%+v, %v", jobs, err)
	}
	close(free)
	q.Resume()
	eventually(t, "it finishes", finished(q, id))
	q.same(t, id, "done 20 (200)")
}

func TestWorkers(t *testing.T) {
	q := fresh(t)
	id, err := q.New(t.Context(), Batch{}, numbered(0, 30))
	if err != nil {
		t.Fatal(err)
	}
	free := make(chan bool)
	work(t, q, 1, func(ctx context.Context, _ Job, _ Progress) error {
		select {
		case <-free:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	running := func(n int) func() bool { return func() bool { return len(q.Status().Running) == n } }
	eventually(t, "one is being done", running(1))
	q.Workers(5)
	eventually(t, "five are", running(5))
	q.Workers(2)
	time.Sleep(20 * time.Millisecond)
	if !running(5)() {
		t.Error("the ones that were being done were interrupted")
	}
	for range 4 {
		free <- true
	}
	eventually(t, "two are", running(2))
	time.Sleep(20 * time.Millisecond)
	if !running(2)() {
		t.Errorf("%d are being done", len(q.Status().Running))
	}
	close(free)
	eventually(t, "it finishes", finished(q, id))
}

func TestCancel(t *testing.T) {
	q := fresh(t)
	one, err := q.New(t.Context(), Batch{}, numbered(0, 10))
	if err != nil {
		t.Fatal(err)
	}
	two, err := q.New(t.Context(), Batch{}, numbered(10, 20))
	if err != nil {
		t.Fatal(err)
	}
	free := make(chan bool)
	work(t, q, 3, func(ctx context.Context, j Job, _ Progress) error {
		if j.Key == "0" {
			return nil
		}
		select {
		case <-free:
			return nil
		case <-ctx.Done():
			if why := context.Cause(ctx); why != ErrCanceled {
				t.Errorf("%v", why)
			}
			return ctx.Err()
		}
	})
	eventually(t, "some are being done", func() bool { b, _ := q.Batch(one); return b.Done.Jobs == 1 && b.Running.Jobs == 3 })
	if err := q.Cancel(t.Context(), one); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it is canceled", finished(q, one))
	q.same(t, one, "done 1 (10) canceled 9 (90)")
	eventually(t, "the others go on", func() bool { b, _ := q.Batch(two); return b.Running.Jobs == 3 })

	// Some jobs, one of them being done.
	running := q.Status().Running[0].ID
	if err := q.CancelJobs(t.Context(), running, running+9, running+9, 1, 999); err != nil {
		t.Fatal(err)
	}
	close(free)
	eventually(t, "it finishes", finished(q, two))
	q.same(t, two, "done 8 (80) canceled 2 (20)")
	q.same(t, one, "done 1 (10) canceled 9 (90)")
	if jobs, err := q.Jobs(t.Context(), two, Canceled, running, 5); err != nil || len(jobs) != 1 || jobs[0].ID != running+9 || jobs[0].State != Canceled || time.Since(jobs[0].Ended) > time.Minute {
		t.Errorf("%+v, %v", jobs, err)
	}
	if err := q.Cancel(t.Context(), 99); !errors.Is(err, ErrNoBatch) {
		t.Error(err)
	}

	// What was canceled can be asked for again.
	if err := q.Retry(t.Context(), one, false); err != nil || !finished(q, one)() {
		t.Errorf("nothing failed: %v", err)
	}
	if err := q.Retry(t.Context(), one, true); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it is done", finished(q, one))
	q.same(t, one, "done 10 (100)")
}

func TestFailed(t *testing.T) {
	q := fresh(t)
	id, err := q.New(t.Context(), Batch{}, numbered(0, 6))
	if err != nil {
		t.Fatal(err)
	}
	var mended sync.Map
	work(t, q, 2, func(_ context.Context, j Job, _ Progress) error {
		_, ok := mended.Load(j.Key)
		switch {
		case ok && j.Tries != 1:
			t.Errorf("%+v", j)
		case !ok && j.Key == "2":
			return errors.New("it is broken")
		case !ok && j.Key == "3":
			return fmt.Errorf("it took too long: %w", context.DeadlineExceeded) // one of its own
		case j.Key == "4":
			return fmt.Errorf("it is there: %w", ErrSkipped)
		}
		return nil
	})
	eventually(t, "it finishes", finished(q, id))
	q.same(t, id, "done 3 (30) skipped 1 (10) failed 2 (20)")
	jobs, err := q.Jobs(t.Context(), id, Failed, 0, 10)
	if err != nil || len(jobs) != 2 || jobs[0].Key != "2" || jobs[0].Error != "it is broken" || jobs[0].Tries != 1 || jobs[1].Error != "it took too long: context deadline exceeded" {
		t.Errorf("%+v, %v", jobs, err)
	}
	mended.Store("2", true)
	if err := q.Retry(t.Context(), id, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it finishes again", finished(q, id))
	q.same(t, id, "done 4 (40) skipped 1 (10) failed 1 (10)")
	if jobs, err := q.Jobs(t.Context(), id, Failed, 0, 10); err != nil || len(jobs) != 1 || jobs[0].Tries != 2 {
		t.Errorf("%+v, %v", jobs, err)
	}
	if err := q.Retry(t.Context(), 99, false); !errors.Is(err, ErrNoBatch) {
		t.Error(err)
	}
}

// hurry makes a queue that waits for something to get better not wait so long.
func hurry(t *testing.T, q *Queue) {
	done := make(chan bool)
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
			q.mu.Lock()
			if time.Until(q.heldUntil) > 10*time.Millisecond {
				q.heldUntil = time.Now().Add(10 * time.Millisecond)
			}
			q.mu.Unlock()
			q.poke()
		}
	}()
}

// Without a network nothing fails: it waits, and then goes on.
func TestHold(t *testing.T) {
	q := fresh(t)
	id, err := q.New(t.Context(), Batch{}, numbered(0, 200))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	down, broke, tries, most := false, false, 0, 0
	stop := work(t, q, 4, func(_ context.Context, j Job, _ Progress) error {
		time.Sleep(time.Millisecond)
		n := len(q.Status().Running)
		mu.Lock()
		defer mu.Unlock()
		if j.Key == "50" && !broke {
			down, broke = true, true
		}
		if down {
			tries++
			if tries > 10 {
				most = max(most, n)
			}
			return fmt.Errorf("%s: %w", j.Key, Hold(errors.New("there is no network")))
		}
		return nil
	})
	eventually(t, "it is held", func() bool { return q.Status().HeldWhy != nil })
	s := q.Status()
	if left := time.Until(s.HeldUntil); s.HeldWhy.Error() != "there is no network" || left > firstHold || left < firstHold-time.Second {
		t.Errorf("%+v", s)
	}
	hurry(t, q)
	eventually(t, "it tries now and then", func() bool { mu.Lock(); defer mu.Unlock(); return tries > 30 })
	q.mu.Lock()
	long := q.heldFor
	q.mu.Unlock()
	if long != longHold || most != 1 {
		t.Errorf("it waits for %v, and tries %d at once", long, most)
	}
	if b, _ := q.Batch(id); b.Failed.Jobs != 0 || b.Finished() {
		t.Errorf("%s", sums(b))
	}
	mu.Lock()
	down, tries = false, -1000
	mu.Unlock()
	eventually(t, "it goes on", finished(q, id))
	stop()
	q.same(t, id, "done 200 (2000)")
	if len(q.trouble) != 0 {
		t.Errorf("%d are remembered", len(q.trouble))
	}
}

// One that always says that everything is wrong, when it is not, neither stops the
// others nor is tried for ever. While there are no others it could be true.
func TestHoldForNothing(t *testing.T) {
	for _, workers := range []int{1, 3} {
		q := fresh(t)
		id, err := q.New(t.Context(), Batch{}, numbered(0, 1))
		if err != nil {
			t.Fatal(err)
		}
		hurry(t, q)
		var mu sync.Mutex
		tries := 0
		tried := func(n int) func() bool { return func() bool { mu.Lock(); defer mu.Unlock(); return tries >= n } }
		work(t, q, workers, func(_ context.Context, j Job, _ Progress) error {
			if j.Key == "0" {
				mu.Lock()
				defer mu.Unlock()
				tries++
				return Hold(errors.New("the store is down"))
			}
			return nil
		})
		eventually(t, "it tries many times", tried(20))
		if finished(q, id)() {
			t.Error("it gave up with nothing else to compare with")
		}
		n := 1
		for ; n < 10 && !finished(q, id)(); n++ {
			if err := q.Add(t.Context(), id, numbered(n, n+1)); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the other one is done", func() bool { b, _ := q.Batch(id); return b.Done.Jobs == int64(n) })
			mu.Lock()
			now := tries
			mu.Unlock()
			eventually(t, "it tries again", func() bool { return tried(now+2)() || finished(q, id)() })
		}
		if n != 4 {
			t.Errorf("with %d workers it gave up when %d others had gone well", workers, n-1)
		}
		q.same(t, id, fmt.Sprintf("done %d (%d) failed 1 (10)", n-1, 10*(n-1)))
		if jobs, err := q.Jobs(t.Context(), id, Failed, 0, 10); err != nil || len(jobs) != 1 || jobs[0].Error != "the store is down" {
			t.Errorf("%+v, %v", jobs, err)
		}
	}
}

func TestResumeDoesNotWait(t *testing.T) {
	q := fresh(t)
	id, err := q.New(t.Context(), Batch{}, numbered(0, 1))
	if err != nil {
		t.Fatal(err)
	}
	tries := 0
	work(t, q, 1, func(context.Context, Job, Progress) error {
		if tries++; tries == 1 {
			return Hold(errors.New("down"))
		}
		return nil
	})
	eventually(t, "it is held", func() bool { return q.Status().HeldWhy != nil })
	start := time.Now()
	q.Resume()
	eventually(t, "it finishes", finished(q, id))
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("it waited %v", took)
	}
}

func TestForget(t *testing.T) {
	q := fresh(t)
	one, _ := q.New(t.Context(), Batch{}, numbered(0, 5))
	two, err := q.New(t.Context(), Batch{}, numbered(5, 10))
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Forget(t.Context(), one); !errors.Is(err, ErrUnfinished) {
		t.Error(err)
	}
	if err := q.Cancel(t.Context(), one); err != nil {
		t.Fatal(err)
	}
	if err := q.Forget(t.Context(), one); err != nil {
		t.Error(err)
	}
	for _, err := range []error{q.Forget(t.Context(), one), q.Add(t.Context(), one, numbered(0, 1)), q.Cancel(t.Context(), one)} {
		if !errors.Is(err, ErrNoBatch) {
			t.Error(err)
		}
	}
	if b := q.Batches(); len(b) != 1 || b[0].ID != two {
		t.Errorf("%+v", b)
	}
	var left int
	if err := q.store.db.QueryRow(`SELECT count(*) FROM queue_jobs`).Scan(&left); err != nil || left != 5 {
		t.Errorf("%d are left, %v", left, err)
	}
	if _, err := q.New(t.Context(), Batch{Title: "empty"}, nil); err != nil {
		t.Error(err)
	}
}

// Two queues of the same database do not know of each other.
func TestQueuesApart(t *testing.T) {
	q := fresh(t)
	other, err := q.store.Queue(t.Context(), "other")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := q.store.Queue(t.Context(), "other"); err != nil || again != other {
		t.Errorf("it is another one: %v", err)
	}
	one, _ := q.New(t.Context(), Batch{}, numbered(0, 300))
	two, err := other.New(t.Context(), Batch{}, numbered(0, 300))
	if err != nil {
		t.Fatal(err)
	}
	do := func(of int64) Do {
		return func(_ context.Context, j Job, _ Progress) error {
			if j.Batch != of {
				t.Errorf("%d was for the other one", j.ID)
			}
			return nil
		}
	}
	work(t, q, 2, do(one))
	eventually(t, "it is working", func() bool { q.mu.Lock(); defer q.mu.Unlock(); return q.working })
	if err := q.Run(t.Context(), 1, do(one)); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("%v", err)
	}
	eventually(t, "the first one finishes", finished(q, one))
	if b, _ := other.Batch(two); b.Waiting.Jobs != 300 {
		t.Errorf("%s", sums(b))
	}
	if err := other.CancelJobs(t.Context(), 1); err != nil { // it is of the first one
		t.Error(err)
	}
	work(t, other, 2, do(two))
	eventually(t, "and the other", finished(other, two))
	if _, err := q.Batch(two); !errors.Is(err, ErrNoBatch) {
		t.Errorf("%v", err)
	}
}

func TestNextTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.db")
	q := open(t, path)
	id, err := q.New(t.Context(), Batch{Title: "for later", Data: []byte("to")}, numbered(0, 10))
	if err != nil {
		t.Fatal(err)
	}
	stop := work(t, q, 2, func(ctx context.Context, j Job, _ Progress) error {
		switch {
		case j.Key == "1":
			return errors.New("no")
		case j.ID <= 4:
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	})
	eventually(t, "some are done", func() bool { b, _ := q.Batch(id); return b.Done.Jobs == 3 && b.Running.Jobs == 2 })
	stop()
	q.store.db.Close()

	q = open(t, path)
	q.same(t, id, "waiting 6 (60) done 3 (30) failed 1 (10)")
	if b, _ := q.Batch(id); b.Title != "for later" || string(b.Data) != "to" || time.Since(b.Added) > time.Minute || b.Added.IsZero() {
		t.Errorf("%+v", b)
	}
	work(t, q, 2, func(_ context.Context, j Job, _ Progress) error { return nil })
	eventually(t, "the rest is done", finished(q, id))
	q.same(t, id, "done 9 (90) failed 1 (10)")
}

// What the program does that is killed in the middle.
func TestMain(m *testing.M) {
	path := os.Getenv("QUEUE_TEST_VICTIM")
	if path == "" {
		os.Exit(m.Run())
	}
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)&_pragma=busy_timeout(5000)&_pragma=synchronous(normal)") // as the program
	if err != nil {
		panic(err)
	}
	s, err := Open(context.Background(), db)
	if err != nil {
		panic(err)
	}
	q, err := s.Queue(context.Background(), "work")
	if err != nil {
		panic(err)
	}
	if _, err := q.New(context.Background(), Batch{Title: "x"}, numbered(0, 5000)); err != nil {
		panic(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second) // if nobody kills it
	defer cancel()
	q.Run(ctx, 4, func(_ context.Context, j Job, _ Progress) error {
		f, err := os.OpenFile(path+".log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o666)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = fmt.Fprintln(f, j.Key)
		return err
	})
}

// If the program dies nothing is lost, and only what it was doing is done twice.
func TestKilled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "q.db")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "QUEUE_TEST_VICTIM="+path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	log := func() []string {
		raw, _ := os.ReadFile(path + ".log")
		return strings.Fields(string(raw))
	}
	eventually(t, "it has done some", func() bool { return len(log()) > 100 })
	cmd.Process.Kill()
	cmd.Wait()
	before := log()
	if len(before) >= 5000 {
		t.Fatalf("it had finished")
	}
	q := open(t, path)
	b := q.Batches()
	if len(b) != 1 || b[0].Waiting.Jobs+b[0].Done.Jobs != 5000 || b[0].Done.Jobs < 90 {
		t.Fatalf("%+v", b)
	}
	var mu sync.Mutex
	times := map[string]int{}
	for _, key := range before {
		times[key]++
	}
	work(t, q, 4, func(_ context.Context, j Job, _ Progress) error {
		mu.Lock()
		times[j.Key]++
		mu.Unlock()
		return nil
	})
	eventually(t, "it finishes", finished(q, b[0].ID))
	twice := 0
	for _, n := range times {
		if n > 1 {
			twice++
		}
	}
	if len(times) != 5000 || twice > 4 {
		t.Errorf("%d were done, %d of them twice", len(times), twice)
	}
	t.Logf("%d before, %d twice", len(before), twice)
}

// If what is done cannot be written down, it does not go on doing it for ever.
func TestDatabaseFails(t *testing.T) {
	q := fresh(t)
	if _, err := q.New(t.Context(), Batch{}, numbered(0, 100)); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	n := 0
	ended := make(chan error, 1)
	go func() {
		ended <- q.Run(t.Context(), 2, func(context.Context, Job, Progress) error {
			mu.Lock()
			defer mu.Unlock()
			if n++; n == 10 {
				q.store.db.Close()
			}
			return nil
		})
	}()
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "closed") {
			t.Errorf("%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("it goes on")
	}
	if n > 12 {
		t.Errorf("%d were done", n)
	}
}

// A long queue does not make each job slower.
func TestLong(t *testing.T) {
	if testing.Short() {
		t.Skip("it is long")
	}
	if raced {
		t.Skip("it measures how long it takes, and the race detector changes that")
	}
	q := fresh(t)
	const n = 20_000
	start := time.Now()
	id, err := q.New(t.Context(), Batch{}, numbered(0, n))
	if err != nil {
		t.Fatal(err)
	}
	added := time.Since(start)
	start = time.Now()
	stop := work(t, q, 4, func(context.Context, Job, Progress) error { return nil })
	eventually(t, "some thousands are done", func() bool { b, _ := q.Batch(id); return b.Done.Jobs > 3000 })
	stop()
	b, _ := q.Batch(id)
	done := time.Since(start)
	start = time.Now()
	if err := q.Cancel(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	canceled := time.Since(start)
	start = time.Now()
	if err := q.Forget(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d added in %v, %v for each one done, canceled in %v, forgotten in %v", n, added, done/time.Duration(b.Done.Jobs), canceled, time.Since(start))
}
