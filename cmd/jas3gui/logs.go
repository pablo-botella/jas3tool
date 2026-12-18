package main

import (
	"fmt"
	"io"
	"sync"

	"github.com/pablo-botella/jas3tool/internal/desk"
	qsqlite "github.com/pablo-botella/quevu-sql/sqlite"
	"github.com/pablo-botella/quevu/qkernel"
	"github.com/pablo-botella/quevu/qpanel"
	"github.com/pablo-botella/quevu/qui"
)

// logs are what the queues say of their work, a log each. It is on the screen while the
// program is open, and in SQLite for later: in a file a month, jas3gui-2006-01.db in the
// folder logs of the state, with a table for each queue. Old months can be moved away or
// deleted while the program is closed.
type logs struct {
	rot qsqlite.Rotation

	mu     sync.Mutex
	queues map[string]*queueLog
	order  []string // the queues, in the order the desk has them
	closed bool
}

// queueLog is the log of a queue.
type queueLog struct {
	hub     *qkernel.QHub
	in      *qkernel.Inlet
	source  qkernel.Source // what its tab shows: the screen, and the files behind it
	readers []io.Closer    // what reads the files for the tab
	tab     *qui.SourceTab
}

func openLogs(dir string) *logs {
	return &logs{rot: qsqlite.Rotation{Dir: dir, Base: "jas3gui"}, queues: map[string]*queueLog{}}
}

// writer is where what is said of the work of a queue goes: the Log of [desk.Options].
func (l *logs) writer(name string) io.Writer {
	l.mu.Lock()
	defer l.mu.Unlock()
	if q := l.queues[name]; q != nil {
		return q.in
	}
	q := &queueLog{}
	screen := qpanel.New(name)
	hub, err := l.keep(q, name, screen)
	if err != nil {
		// Without the files: what is said is not lost from the screen.
		hub, _ = qkernel.NewQHub(name, qkernel.WithWriterOptions(screen, qkernel.WriterOptions{Name: "screen"}))
		q.source = qkernel.Join(screen, qkernel.Roles{})
	}
	q.hub, q.in = hub, qkernel.NewInlet(hub)
	if err != nil {
		fmt.Fprintf(q.in, "\x1b[91mThis log is not being kept: %v\x1b[0m\n", err)
	}
	l.queues[name] = q
	l.order = append(l.order, name)
	return q.in
}

// keep starts the hub of a log that goes to the screen and to the files.
func (l *logs) keep(q *queueLog, name string, screen *qpanel.Screen) (*qkernel.QHub, error) {
	store, err := qsqlite.OpenRotating(l.rot, qsqlite.Options{Table: name})
	if err != nil {
		return nil, err
	}
	current, err := qsqlite.NewCurrent(l.rot, name)
	if err != nil {
		store.Close()
		return nil, err
	}
	periods, err := qsqlite.NewPeriods(l.rot, name)
	if err != nil {
		store.Close()
		current.Close()
		return nil, err
	}
	hub, err := qkernel.NewQHub(name,
		qkernel.WithWriterOptions(screen, qkernel.WriterOptions{Name: "screen"}),
		qkernel.WithWriterOptions(store, qkernel.WriterOptions{Name: "file"}))
	if err != nil {
		store.Close()
		current.Close()
		periods.Close()
		return nil, err
	}
	q.readers = []io.Closer{current, periods}
	q.source = qkernel.Join(screen, qkernel.Roles{Immediate: current, Historical: periods})
	return hub, nil
}

// show opens a tab for the log of each queue, named as the queue is.
func (l *logs) show(w *qui.Window, lines []desk.LineState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range lines {
		if q := l.queues[line.Name]; q != nil && q.tab == nil {
			q.tab = w.OpenSource(q.source, qui.Named(line.Title), qui.Weight(10))
			q.tab.ShowTime(true)
		}
	}
}

// choose brings the log of a queue to the front.
func (l *logs) choose(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if q := l.queues[name]; q != nil && q.tab != nil {
		q.tab.Select()
	}
}

// close ends the logs, after everything that was said has been written.
func (l *logs) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	l.closed = true
	for _, name := range l.order {
		l.queues[name].hub.Close()
	}
}

// release lets the files go, which the tabs may have been reading. The window is gone.
func (l *logs) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, name := range l.order {
		for _, r := range l.queues[name].readers {
			r.Close()
		}
	}
}
