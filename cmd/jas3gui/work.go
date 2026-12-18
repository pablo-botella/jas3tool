package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pablo-botella/jas3tool/internal/desk"
	"github.com/pablo-botella/jas3tool/internal/text"
	dlg "github.com/pablo-botella/quevu-dlg"
	"github.com/pablo-botella/quevu/qui"
)

// work is the tab of the transfers: a row for each queue, and one for each thing the user
// asked for, from the oldest, with what can be done with it. The page shows the same in
// short.
type work struct {
	p   *program
	tab *qui.ControlTab

	mu      sync.Mutex
	rows    map[string]*row // by what they are: "queue uploads", "batch uploads 12"
	verbs   string          // what the verbs of the tab are now
	note    string          // and its status strip
	said    string          // what an order that failed said, until the next one
	stopped bool
	done    chan struct{} // closed when it stops following the queues
}

// row is a row of the tab.
type row struct {
	c     *qui.Control
	shown string // what it shows, to change it only when that changes
	keep  bool   // it is still there
}

// batch is something the user asked for, with the queue it is in.
type batch struct {
	line desk.LineState
	desk.BatchState
}

// every is how often the tab is brought up to date.
const every = 500 * time.Millisecond

func (w *work) open() {
	w.tab = w.p.w.OpenControls("Transfers", qui.Weight(50))
	w.done = make(chan struct{})
	w.refresh()
}

// show brings the tab to the front: the Show of [desk.Options].
func (w *work) show() {
	if w.tab != nil {
		w.tab.Select()
	}
}

// follow keeps the tab up to date until it stops.
func (w *work) follow() {
	defer close(w.done)
	t := time.NewTicker(every)
	defer t.Stop()
	for range t.C {
		w.mu.Lock()
		stopped := w.stopped
		w.mu.Unlock()
		if stopped {
			return
		}
		w.refresh()
	}
}

// stop ends following the queues, and waits for it, if it had begun.
func (w *work) stop() {
	w.mu.Lock()
	began := w.done != nil && !w.stopped
	w.stopped = true
	w.mu.Unlock()
	if began {
		select {
		case <-w.done:
		case <-time.After(5 * every): // it never began to follow them
		}
	}
}

// refresh shows how the queues are now.
func (w *work) refresh() {
	a := w.p.desk.Activity()
	var batches []batch
	for _, l := range a.Lines {
		for _, b := range l.Batches {
			batches = append(batches, batch{l, b})
		}
	}
	slices.SortStableFunc(batches, func(a, b batch) int {
		return cmp.Or(a.Added.Compare(b.Added), cmp.Compare(a.ID, b.ID))
	})

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	for _, r := range w.rows {
		r.keep = false
	}
	for _, l := range a.Lines {
		w.put("queue "+l.Name, l.Title, w.queueState(l))
	}
	for _, b := range batches {
		w.put(fmt.Sprintf("batch %s %d", b.line.Name, b.ID), b.Title, w.batchState(b.line, b.BatchState))
	}
	for key, r := range w.rows {
		if !r.keep {
			r.c.Remove()
			delete(w.rows, key)
		}
	}

	finished, paused := 0, 0
	for _, b := range batches {
		if b.Finished {
			finished++
		}
	}
	for _, l := range a.Lines {
		if l.Paused {
			paused++
		}
	}
	verbs := []qui.Verb{
		{Label: "Pause all", Do: w.order("", desk.Pause, 0), Disabled: paused == len(a.Lines)},
		{Label: "Go on with all", Do: w.order("", desk.Resume, 0), Disabled: paused == 0},
		{Label: "Clear the finished", Do: w.order("", desk.Clear, 0), Disabled: finished == 0},
	}
	if shown := describe(qui.State{Verbs: verbs}); shown != w.verbs {
		w.verbs = shown
		w.tab.SetVerbs(verbs...)
	}
	note := w.said
	if note == "" {
		note = w.summary(a, batches)
	}
	if note != w.note {
		w.note = note
		w.tab.SetNote(note)
	}
}

// put shows a row as it is now, and makes it if it is new.
func (w *work) put(key, name string, s qui.State) {
	r := w.rows[key]
	if r == nil {
		r = &row{c: w.tab.Add(text.Visible(name))}
		w.rows[key] = r
	}
	r.keep = true
	if shown := describe(s); shown != r.shown {
		r.shown = shown
		r.c.Set(s)
	}
}

// describe writes what a row shows, to tell when it changes.
func describe(s qui.State) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%x %t %t %q", s.Color, s.Blink, s.Hollow, s.Text)
	for _, v := range s.Verbs {
		fmt.Fprintf(&b, " %q %t %t %t", v.Label, v.Disabled, v.Checkable, v.Checked)
	}
	return b.String()
}

// summary is what the status strip says when nothing went wrong.
func (w *work) summary(a desk.Activity, batches []batch) string {
	going, waiting, finished := 0, 0, 0
	var rate int64
	for _, b := range batches {
		switch {
		case b.Finished:
			finished++
		case len(b.Running) > 0:
			going++
		default:
			waiting++
		}
	}
	for _, l := range a.Lines {
		rate += l.Rate
	}
	if going+waiting+finished == 0 {
		return "Nothing has been asked for. What is uploaded, downloaded or changed is followed here."
	}
	out := []string{fmt.Sprintf("%d going", going), fmt.Sprintf("%d waiting", waiting), fmt.Sprintf("%d finished", finished)}
	if rate > 0 {
		out = append(out, text.Size(rate)+"/s")
	}
	return strings.Join(out, ", ")
}

// queueState is how a queue is shown.
func (w *work) queueState(l desk.LineState) qui.State {
	going, running := 0, false
	for _, b := range l.Batches {
		if !b.Finished {
			going++
		}
		running = running || len(b.Running) > 0
	}
	resume := qui.Verb{Label: "Go on", Do: w.order(l.Name, desk.Resume, 0)}
	pause := qui.Verb{Label: "Pause", Do: w.order(l.Name, desk.Pause, 0)}
	var s qui.State
	switch {
	case l.Dead != "":
		s = qui.State{Color: qui.Red, Text: "stopped: " + l.Dead}
	case l.Left:
		s = qui.State{Color: qui.Amber, Text: "paused, with work left from the last time", Verbs: []qui.Verb{resume}}
	case l.Paused:
		s = qui.State{Color: qui.Amber, Text: "paused", Verbs: []qui.Verb{resume}}
	case l.Waiting != "":
		resume.Label = "Try now"
		s = qui.State{Color: qui.Amber, Blink: true, Text: fmt.Sprintf("waiting %d s: %s", l.Until, l.Waiting), Verbs: []qui.Verb{resume, pause}}
	case running:
		s = qui.State{Color: qui.Blue, Blink: true, Text: "at work", Verbs: []qui.Verb{pause}}
		if l.Rate > 0 {
			s.Text += ", " + text.Size(l.Rate) + "/s"
		}
	case going > 0:
		s = qui.State{Color: qui.Blue, Text: "about to begin", Verbs: []qui.Verb{pause}}
	default:
		s = qui.State{Color: qui.Gray, Hollow: true, Text: "nothing to do", Verbs: []qui.Verb{pause}}
	}
	s.Verbs = append(s.Verbs, qui.Verb{Label: "Log", Do: func() { w.p.logs.choose(l.Name) }})
	return s
}

// batchState is how something the user asked for is shown.
func (w *work) batchState(l desk.LineState, b desk.BatchState) qui.State {
	why := qui.Verb{Label: "See why", Do: func() { w.failures(l, b) }}
	again := qui.Verb{Label: "Try again", Do: w.order(l.Name, desk.Retry, b.ID)}
	forget := qui.Verb{Label: "Remove", Do: w.order(l.Name, desk.Forget, b.ID)}
	cancel := qui.Verb{Label: "Cancel", Do: w.order(l.Name, desk.Cancel, b.ID)}
	switch {
	case b.Finished && b.Failed > 0:
		return qui.State{Color: qui.Red, Text: outcome(b), Verbs: []qui.Verb{why, again, forget}}
	case b.Finished && b.Canceled > 0:
		return qui.State{Color: qui.Gray, Text: outcome(b), Verbs: []qui.Verb{again, forget}}
	case b.Finished:
		return qui.State{Color: qui.Green, Text: outcome(b), Verbs: []qui.Verb{forget}}
	}
	s := qui.State{Color: qui.Gray, Hollow: true, Text: progress(b), Verbs: []qui.Verb{cancel}}
	switch {
	case l.Paused:
		s.Text = "paused: " + s.Text
	case len(b.Running) > 0:
		s.Color, s.Hollow, s.Blink = qui.Blue, false, true
	default:
		s.Text = "waiting its turn: " + s.Text
	}
	if b.Failed > 0 {
		s.Color, s.Hollow = qui.Red, false
		s.Verbs = append([]qui.Verb{why}, s.Verbs...)
	}
	return s
}

// progress tells how far something that is being done has gone.
func progress(b desk.BatchState) string {
	var out []string
	if done := b.Done + b.Skipped + b.Failed + b.Canceled; b.Jobs > 1 {
		out = append(out, fmt.Sprintf("%s of %s", thousands(done), thousands(b.Jobs)))
	}
	if b.Size > 0 {
		out = append(out, fmt.Sprintf("%s of %s", text.Size(b.Moved), text.Size(b.Size)))
	}
	if b.Left > 0 {
		out = append(out, timeLeft(b.Left))
	}
	if b.Failed > 0 {
		out = append(out, fmt.Sprintf("%s failed", thousands(b.Failed)))
	}
	if len(b.Running) > 0 {
		now := b.Running[0]
		what := text.Visible(now.Name)
		if now.Note != "" {
			what += " (" + now.Note + ")"
		}
		out = append(out, "now "+what)
	}
	if len(out) == 0 {
		return "nothing done yet"
	}
	return strings.Join(out, ", ")
}

// outcome tells how something that was asked for went.
func outcome(b desk.BatchState) string {
	var out []string
	for _, p := range []struct {
		n    int64
		what string
	}{{b.Done, "done"}, {b.Skipped, "already there"}, {b.Canceled, "canceled"}, {b.Failed, "failed"}} {
		if p.n > 0 {
			out = append(out, thousands(p.n)+" "+p.what)
		}
	}
	if b.Moved > 0 {
		out = append(out, text.Size(b.Moved))
	}
	if len(out) == 0 {
		return "finished"
	}
	return "finished: " + strings.Join(out, ", ")
}

// timeLeft writes how many seconds are left, as the page does.
func timeLeft(s int64) string {
	if s < 60 {
		return fmt.Sprintf("%d s left", s)
	}
	m := (s + 30) / 60 // rounded before it is split, or 7,199 s are 1 h 60 min
	if m < 60 {
		return fmt.Sprintf("%d min left", m)
	}
	return fmt.Sprintf("%d h %d min left", m/60, m%60)
}

// order does something with a queue, or with one of its batches, and says so if it fails.
func (w *work) order(name, what string, batch int64) func() {
	return func() {
		err := w.p.desk.Order(context.Background(), name, what, batch)
		w.mu.Lock()
		w.said = ""
		if err != nil {
			w.said = sentence(err)
		}
		w.mu.Unlock()
		w.refresh()
	}
}

// failures tells what failed of a batch and why, and offers to try again.
func (w *work) failures(l desk.LineState, b desk.BatchState) {
	all, err := w.p.desk.Failures(context.Background(), l.Name, b.ID)
	if err != nil {
		w.p.ask.tell("What failed", sentence(err))
		return
	}
	var said strings.Builder
	for _, f := range all {
		fmt.Fprintf(&said, "%s\n    %s\n", text.Visible(f.Name), f.Error)
	}
	if int64(len(all)) < b.Failed {
		fmt.Fprintf(&said, "and %s more\n", thousands(b.Failed-int64(len(all))))
	}
	if w.p.ask.form("What failed", "Try again", w.show,
		note(text.Visible(b.Title)), dlg.View("Failed", strings.TrimSuffix(said.String(), "\n"), 12)) {
		w.order(l.Name, desk.Retry, b.ID)()
	}
}
