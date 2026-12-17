package desk

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/queue"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/transfer"
)

// line is one of the queues, with what there is to say of it.
type line struct {
	*queue.Queue
	name  string
	Title string
	log   io.Writer

	mu      sync.Mutex
	samples []sample
	rate    int64            // bytes a second, lately
	told    map[int64]bool   // the batches that finished and it was said
	notes   map[int64]string // what a job that has no size says of itself, by job
	left    bool             // it is paused because of what was left the last time
	dead    error            // why nothing is done any more
}

type sample struct {
	at    time.Time
	moved int64
}

// The colors of the log.
const (
	plain  = "\x1b[0m"
	red    = "\x1b[91m"
	green  = "\x1b[92m"
	yellow = "\x1b[93m"
	blue   = "\x1b[96m"
	gray   = "\x1b[90m"
)

// say writes a line in the log: what happened, in a word, and to what.
func (l *line) say(color, word, what string) {
	fmt.Fprintf(l.log, "%s%-8s%s  %s\n", color, word, plain, text.Visible(what))
}

// note is what a job that has no size says of how it goes. An empty one is the end.
func (l *line) note(job int64, what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.notes[job] = what; what == "" {
		delete(l.notes, job)
	}
}

// broken is for when the queue ends by itself, which is because its database failed.
func (l *line) broken(err error) {
	l.mu.Lock()
	l.dead = err
	l.mu.Unlock()
	l.say(red, "stopped", err.Error())
}

// about is what is remembered of a batch, besides its title.
type about struct {
	// Touches are the folders that are not going to have what they had.
	Touches []place `json:"touches,omitempty"`
}

// ask adds something the user asked for.
func (l *line) ask(ctx context.Context, title string, touches []place, jobs []queue.Job) error {
	data, err := json.Marshal(about{touches})
	if err != nil {
		return err
	}
	// Once the user has said yes it is done, even if the page that asked is gone.
	ctx = context.WithoutCancel(ctx)
	if _, err := l.New(ctx, queue.Batch{Title: title, Data: data}, slices.Values(jobs)); err != nil {
		return err
	}
	l.say(blue, "asked", title)
	return nil
}

// tidy is for when the program opens: it forgets what went well the last time, and
// leaves for later what was not finished.
func (l *line) tidy(ctx context.Context) error {
	for _, b := range l.Batches() {
		switch {
		case !b.Finished():
			l.left = true
		case b.Failed.Jobs == 0 || time.Since(b.Added) > 30*24*time.Hour:
			if err := l.Forget(ctx, b.ID); err != nil {
				return err
			}
		default:
			l.told[b.ID] = true
		}
	}
	if l.left {
		l.Pause()
	}
	return nil
}

// watch works out the speed, and says when a batch ends.
func (l *line) watch(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			l.look(now)
		}
	}
}

func (l *line) look(now time.Time) {
	moved := l.Status().Moved
	batches := l.Batches()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.samples = append(l.samples, sample{now, moved})
	for len(l.samples) > 2 && now.Sub(l.samples[0].at) > 6*time.Second {
		l.samples = l.samples[1:]
	}
	first := l.samples[0]
	if dt := now.Sub(first.at).Seconds(); dt > 0 {
		l.rate = int64(float64(moved-first.moved) / dt)
	}
	for _, b := range batches {
		switch finished := b.Finished(); {
		case !finished:
			delete(l.told, b.ID)
		case !l.told[b.ID]:
			l.told[b.ID] = true
			color := green
			if b.Failed.Jobs > 0 {
				color = red
			}
			l.say(color, "finished", b.Title+": "+outcome(b))
		}
	}
}

// outcome tells how a batch went.
func outcome(b queue.Batch) string {
	var out []string
	for _, p := range []struct {
		t    queue.Tally
		what string
	}{{b.Done, "done"}, {b.Skipped, "already there"}, {b.Canceled, "canceled"}, {b.Failed, "failed"}} {
		if p.t.Jobs > 0 {
			out = append(out, strings.TrimSuffix(text.Count(p.t.Jobs, ""), "s")+p.what)
		}
	}
	if b.Done.Size > 0 {
		out = append(out, text.Size(b.Done.Size))
	}
	return strings.Join(out, ", ")
}

// Activity is what is going on, for whoever shows it.
type Activity struct {
	Lines []LineState `json:"lines"`
}

// LineState is how a queue is.
type LineState struct {
	Name    string       `json:"name"`
	Title   string       `json:"title"`
	Paused  bool         `json:"paused"`
	Left    bool         `json:"left"`              // because of what was left the last time
	Waiting string       `json:"waiting,omitempty"` // why nothing is done for now
	Until   int64        `json:"until,omitempty"`   // how many seconds more
	Dead    string       `json:"dead,omitempty"`    // why nothing is done any more
	Rate    int64        `json:"rate"`              // bytes a second
	Batches []BatchState `json:"batches"`
}

// BatchState is how something the user asked for is.
type BatchState struct {
	ID       int64     `json:"id"`
	Title    string    `json:"title"`
	Touches  []place   `json:"touches"`
	Added    time.Time `json:"added"`
	Finished bool      `json:"finished"`
	// How many things it is made of, and how they are.
	Jobs     int64 `json:"jobs"`
	Done     int64 `json:"done"`
	Skipped  int64 `json:"skipped"`
	Failed   int64 `json:"failed"`
	Canceled int64 `json:"canceled"`
	// How much has to be moved, how much already has, and how many seconds more it will
	// take, if it can be told.
	Size    int64      `json:"size"`
	Moved   int64      `json:"moved"`
	Left    int64      `json:"left,omitempty"`
	Running []JobState `json:"running,omitempty"`
}

// JobState is how something that is being done is.
type JobState struct {
	Name  string `json:"name"`
	Moved int64  `json:"moved"`
	Total int64  `json:"total"`
	Note  string `json:"note,omitempty"`
}

// ErrorState is something that failed, and why.
type ErrorState struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

// Activity tells what is going on in every queue.
func (d *Desk) Activity() Activity {
	a := Activity{Lines: []LineState{}}
	for _, l := range d.lines {
		a.Lines = append(a.Lines, l.state())
	}
	return a
}

func (l *line) state() LineState {
	status := l.Status()
	batches := l.Batches()
	l.mu.Lock()
	defer l.mu.Unlock()
	s := LineState{Name: l.name, Title: l.Title, Paused: status.Paused, Left: l.left && status.Paused, Rate: l.rate, Batches: []BatchState{}}
	if status.HeldWhy != nil && !status.Paused {
		s.Waiting, s.Until = status.HeldWhy.Error(), int64(time.Until(status.HeldUntil)/time.Second)+1
	}
	if l.dead != nil {
		s.Dead = l.dead.Error()
	}
	for _, b := range batches {
		out := BatchState{
			ID: b.ID, Title: b.Title, Added: b.Added, Finished: b.Finished(), Touches: []place{},
			Done: b.Done.Jobs, Skipped: b.Skipped.Jobs, Failed: b.Failed.Jobs, Canceled: b.Canceled.Jobs,
			Jobs:  b.Waiting.Jobs + b.Done.Jobs + b.Skipped.Jobs + b.Failed.Jobs + b.Canceled.Jobs,
			Size:  b.Waiting.Size + b.Done.Size,
			Moved: b.Moved + b.Done.Size,
		}
		var more about
		if json.Unmarshal(b.Data, &more) == nil && more.Touches != nil {
			out.Touches = more.Touches
		}
		finding := false
		for _, r := range status.Running {
			if r.Batch != b.ID {
				continue
			}
			finding = finding || finders[r.Kind]
			out.Running = append(out.Running, JobState{Name: jobName(r.Job), Moved: r.Moved, Total: r.Total, Note: l.notes[r.ID]})
		}
		if l.rate > 0 && !finding && len(out.Running) > 0 {
			out.Left = (out.Size-out.Moved)/l.rate + 1
		}
		s.Batches = append(s.Batches, out)
	}
	return s
}

// maxFailures is how many are told: more than anybody is going to read.
const maxFailures = 1000

// Failures are the things of a batch that failed.
func (d *Desk) Failures(ctx context.Context, name string, batch int64) ([]ErrorState, error) {
	out := []ErrorState{}
	for _, l := range d.lines {
		if l.name != name {
			continue
		}
		jobs, err := l.Jobs(ctx, batch, queue.Failed, 0, maxFailures)
		for _, j := range jobs {
			out = append(out, ErrorState{jobName(j), j.Error})
		}
		return out, err
	}
	return nil, badRequest("there is no queue called %q", name)
}

// The things that can be asked of a queue, or of one of its batches.
const (
	Pause  = "pause"
	Resume = "resume"
	Cancel = "cancel"
	Retry  = "retry"
	Forget = "forget"
	Clear  = "clear" // forget all the ones that are finished
)

// Order does something with a queue, or with one of its batches. An empty name is all the
// queues.
func (d *Desk) Order(ctx context.Context, name, what string, batch int64) error {
	found := false
	for _, l := range d.lines {
		if name != "" && l.name != name {
			continue
		}
		found = true
		if err := d.order(ctx, l, what, batch); err != nil {
			return err
		}
	}
	if !found {
		return badRequest("there is no queue called %q", name)
	}
	return nil
}

func (d *Desk) order(ctx context.Context, l *line, what string, batch int64) error {
	switch what {
	case Pause:
		l.Pause()
		l.say(yellow, "paused", "")
	case Resume:
		l.mu.Lock()
		l.left = false
		l.mu.Unlock()
		l.say(yellow, "resumed", "")
		l.Queue.Resume()
	case Cancel:
		return d.cancel(ctx, l, batch)
	case Retry:
		b, err := l.Batch(batch)
		if err != nil {
			return err
		}
		l.say(yellow, "again", b.Title)
		return l.Queue.Retry(ctx, batch, b.Failed.Jobs == 0) // if nothing failed it is for what was canceled
	case Forget:
		return l.Queue.Forget(ctx, batch)
	case Clear:
		for _, b := range l.Batches() {
			if b.Finished() {
				if err := l.Queue.Forget(ctx, b.ID); err != nil {
					return err
				}
			}
		}
	default:
		return badRequest("a queue cannot %q", what)
	}
	return nil
}

// cancel gives up a batch, and what its transfers left half way to go on with them.
func (d *Desk) cancel(ctx context.Context, l *line, batch int64) error {
	b, err := l.Batch(batch)
	if err != nil {
		return err
	}
	l.say(yellow, "canceled", b.Title)
	if err := l.Queue.Cancel(ctx, batch); err != nil {
		return err
	}
	d.spawn(func() {
		for {
			if b, err := l.Batch(batch); err != nil {
				return
			} else if b.Running.Jobs == 0 {
				break
			}
			select {
			case <-d.ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
		if err := d.discard(l, batch); err != nil && d.ctx.Err() == nil {
			l.say(red, "failed", "to clean what was left half way: "+err.Error())
		}
	})
	return nil
}

// discard cleans what the canceled transfers of a batch left half way. Only what is large
// goes in parts, and can have left some.
func (d *Desk) discard(l *line, batch int64) error {
	for after := int64(0); ; {
		jobs, err := l.Jobs(d.ctx, batch, queue.Canceled, after, 500)
		if err != nil || len(jobs) == 0 {
			return err
		}
		for _, j := range jobs {
			after = j.ID
			var t task
			if j.Size < s3client.MinPart || json.Unmarshal(j.Data, &t) != nil {
				continue
			}
			switch j.Kind {
			case kindStore:
				to, err := d.object(*t.To)
				if err == nil {
					err = transfer.DiscardUpload(d.ctx, to)
				}
				if err != nil {
					return err
				}
			case kindRead:
				if err := transfer.DiscardDownload(t.File); err != nil {
					return err
				}
			}
		}
	}
}
