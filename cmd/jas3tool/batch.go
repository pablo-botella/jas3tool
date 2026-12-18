package main

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/transfer"
)

// job is one thing to do with one object.
type job struct {
	from, to string
	version  string // of the original
	size     int64  // -1 if it is not known yet
	err      error  // why it cannot even be tried
	// there tells whether what it would do is already done; nil is no.
	there func(context.Context) (bool, error)
	do    func(ctx context.Context, progress func(done, total int64)) (transfer.Result, error)
}

// result is how a job went, as programs read it.
type result struct {
	Type    string `json:"type"` // always "result"
	Op      string `json:"op"`   // the command
	State   string `json:"state"`
	Address string `json:"address,omitempty"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Version string `json:"version_id,omitempty"`
	Size    *int64 `json:"size,omitempty"`
	ETag    string `json:"etag,omitempty"`
	Reused  int64  `json:"reused,omitempty"`
	InStore bool   `json:"in_store,omitempty"`
	Checked bool   `json:"checked,omitempty"`
	Error   string `json:"error,omitempty"`
}

// The states of a result.
const (
	stateDone    = "done"
	stateSkipped = "skipped" // it was already there
	stateFailed  = "failed"
	statePlanned = "planned" // it would be done, without -dry-run
)

// report says how something went.
func (a *app) report(r result) error {
	r.Type = "result"
	if a.opt.json {
		return a.out.record(r)
	}
	what := r.Address
	if what == "" {
		what = r.From
	}
	switch r.State {
	case stateFailed:
		a.out.note("jas3tool: %s %s%s: %s", r.Op, what, versionName(r.Version), r.Error)
		return nil
	case stateDone:
		if a.opt.quiet {
			return nil
		}
	}
	line := text.Visible(what) + versionName(r.Version)
	if r.To != "" {
		line += " -> " + text.Visible(r.To)
	}
	switch {
	case r.State == stateSkipped:
		line += "  (already there)"
	case r.State == statePlanned:
		line += "  (not done: dry run)"
	case r.Op == opRm:
		line += "  (deleted)"
	case r.Op == opUndelete:
		line += "  (back)"
	}
	if a.opt.quiet && r.State != statePlanned {
		return nil
	}
	return a.out.text("%s\n", line)
}

// tally is how many things there are to do, and how they go.
type tally struct {
	start                        time.Time
	found, done, failed, skipped atomic.Int64
	size, moved                  atomic.Int64 // in bytes
	all                          atomic.Bool  // there are no more to find
}

// batch does many jobs, several at once, as they are found.
func (a *app) batch(op string, jobs func(context.Context) iter.Seq[job]) error {
	ctx, cancel := context.WithCancelCause(a.ctx)
	defer cancel(nil)
	t := &tally{start: time.Now()}
	queue := make(chan job, 10_000) // enough to know soon how much there is to do
	go func() {
		defer close(queue)
		for j := range jobs(ctx) {
			t.found.Add(1)
			t.size.Add(max(j.size, 0))
			select {
			case queue <- j:
			case <-ctx.Done():
				return
			}
		}
		t.all.Store(true)
	}()
	var wg sync.WaitGroup
	for range a.mover.Streams() {
		wg.Go(func() {
			for j := range queue {
				if ctx.Err() != nil {
					continue
				}
				if err := a.work(ctx, op, j, t); err != nil {
					cancel(err)
				}
			}
		})
	}
	watching := t.watch(a.out)
	wg.Wait()
	watching()

	if err := a.summary(op, t); err != nil {
		return err
	}
	switch {
	case a.ctx.Err() != nil:
		return context.Cause(a.ctx)
	case t.failed.Load() > 0:
		return errReported
	}
	return context.Cause(ctx)
}

// work does one job. An error is a reason not to go on with the others.
func (a *app) work(ctx context.Context, op string, j job, t *tally) error {
	r := result{Op: op, From: j.from, To: j.to, Version: j.version}
	var last int64
	fail := func(err error) error {
		if ctx.Err() != nil { // it did not fail: it was interrupted
			return nil
		}
		t.failed.Add(1)
		t.size.Add(-max(j.size, 0))
		t.moved.Add(-last)
		r.State, r.Error = stateFailed, err.Error()
		if serr := a.report(r); serr != nil {
			return serr
		}
		if hopeless(err) {
			return errReported
		}
		return nil
	}
	if j.err != nil {
		return fail(j.err)
	}
	if j.there != nil {
		there, err := j.there(ctx)
		if err != nil {
			return fail(err)
		}
		if there {
			t.skipped.Add(1)
			t.size.Add(-max(j.size, 0))
			r.State = stateSkipped
			return a.report(r)
		}
	}
	if j.size >= 0 {
		r.Size = &j.size
	}
	if a.opt.dryRun {
		t.done.Add(1)
		r.State = statePlanned
		return a.report(r)
	}
	res, err := j.do(ctx, func(done, _ int64) {
		t.moved.Add(done - last)
		last = done
	})
	if err != nil {
		return fail(err)
	}
	t.done.Add(1)
	t.size.Add(res.Size - max(j.size, 0))
	t.moved.Add(res.Size - last)
	r.State, r.Size, r.ETag, r.Reused, r.InStore, r.Checked = stateDone, &res.Size, res.ETag, res.Reused, res.InStore, res.Checked
	return a.report(r)
}

// hopeless tells an error that all the others would have too.
func hopeless(err error) bool {
	var e *s3client.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code {
	case "InvalidAccessKeyId", "SignatureDoesNotMatch", "NoSuchBucket", "RequestTimeTooSkewed", "AuthorizationHeaderMalformed":
		return true
	}
	return false
}

// summary says how it all went, if there was more than one thing to do.
func (a *app) summary(op string, t *tally) error {
	took := time.Since(t.start)
	done, failed, skipped, moved := t.done.Load(), t.failed.Load(), t.skipped.Load(), t.moved.Load()
	if a.opt.json {
		return a.out.record(struct {
			Type    string  `json:"type"`
			Op      string  `json:"op"`
			Done    int64   `json:"done"`
			Skipped int64   `json:"skipped"`
			Failed  int64   `json:"failed"`
			Size    int64   `json:"size"`
			Seconds float64 `json:"seconds"`
			DryRun  bool    `json:"dry_run,omitempty"`
		}{"total", op, done, skipped, failed, moved, float64(took.Milliseconds()) / 1000, a.opt.dryRun})
	}
	if a.opt.quiet || done+failed+skipped <= 1 {
		return nil
	}
	parts := []string{fmt.Sprintf("%d done", done)}
	if a.opt.dryRun {
		parts[0] = fmt.Sprintf("%d to do, %s", done, text.Size(t.size.Load()))
	} else if moved > 0 {
		parts[0] += ", " + text.Size(moved)
		if secs := took.Seconds(); secs > 0 {
			parts[0] += " at " + text.Size(int64(float64(moved)/secs)) + "/s"
		}
	}
	if skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d already there", skipped))
	}
	if failed > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failed))
	}
	a.out.note("%s, in %v", strings.Join(parts, ", "), brief(took))
	return nil
}

// brief writes a duration with what matters of it.
func brief(d time.Duration) time.Duration {
	if d < 10*time.Second {
		return d.Round(100 * time.Millisecond)
	}
	return d.Round(time.Second)
}

// watch keeps the line that says how things go, until the function it returns is called.
// That can be more than once: by a defer, and before it to write what comes after.
func (t *tally) watch(out *printer) (stop func()) {
	if !out.live || out.quiet || out.json {
		return func() {}
	}
	done, ended := make(chan bool), make(chan bool)
	go func() {
		defer close(ended)
		type sample struct {
			at    time.Time
			moved int64
		}
		var samples []sample
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				out.show("")
				return
			case now := <-tick.C:
				samples = append(samples, sample{now, t.moved.Load()})
				if len(samples) > 20 { // five seconds
					samples = samples[1:]
				}
				first, last := samples[0], samples[len(samples)-1]
				rate := 0.0
				if d := last.at.Sub(first.at).Seconds(); d > 0 {
					rate = float64(last.moved-first.moved) / d
				}
				out.show(t.line(rate))
			}
		}
	}()
	return sync.OnceFunc(func() { close(done); <-ended })
}

func (t *tally) line(rate float64) string {
	found, size, moved := t.found.Load(), t.size.Load(), t.moved.Load()
	more := "+"
	if t.all.Load() {
		more = ""
	}
	line := fmt.Sprintf("%d of %d%s", t.done.Load()+t.failed.Load()+t.skipped.Load(), found, more)
	if size > 0 || moved > 0 {
		line += fmt.Sprintf("  %s of %s%s", text.Size(moved), text.Size(max(size, moved)), more)
	}
	if rate > 0 {
		line += fmt.Sprintf("  %s/s", text.Size(int64(rate)))
		if left := float64(size-moved) / rate; more == "" && left > 0 && left < 1e6 {
			line += fmt.Sprintf("  %v left", time.Duration(left*float64(time.Second)).Round(time.Second))
		}
	}
	return line
}
