package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/pablo-botella/jas3tool/internal/text"
)

// errOutput is why everything stops when nobody reads what is written.
var errOutput = errors.New("what is written goes nowhere")

// printer is what the program says. The results go to the standard output, and the rest
// to the other one, where there may also be a line that changes as things advance.
type printer struct {
	json, quiet bool
	live        bool // that line can be there
	stop        context.CancelCauseFunc

	mu     sync.Mutex
	out    *bufio.Writer
	err    io.Writer
	status string // the line that is on the screen
}

func newPrinter(out, err io.Writer, stop context.CancelCauseFunc) *printer {
	p := &printer{out: bufio.NewWriterSize(out, 32<<10), err: err, stop: stop}
	if f, ok := err.(*os.File); ok {
		fi, serr := f.Stat()
		p.live = serr == nil && fi.Mode()&os.ModeCharDevice != 0
	}
	return p
}

func (p *printer) check(err error) error {
	if err != nil {
		p.stop(errOutput)
	}
	return err
}

// text writes a result for people.
func (p *printer) text(format string, args ...any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clear()
	_, err := fmt.Fprintf(p.out, format, args...)
	return p.check(err)
}

// record writes a result for programs.
func (p *printer) record(v any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clear()
	enc := json.NewEncoder(p.out)
	enc.SetEscapeHTML(false)
	return p.check(enc.Encode(v))
}

// note says something that is not a result.
func (p *printer) note(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clear()
	p.out.Flush()
	fmt.Fprintln(p.err, text.Visible(fmt.Sprintf(format, args...)))
}

// flush makes what has been written so far be seen.
func (p *printer) flush() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.check(p.out.Flush())
}

// show changes the line that tells how things go.
func (p *printer) show(status string) {
	if !p.live || p.quiet || p.json {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(status) > 79 {
		status = status[:79]
	}
	p.clear()
	p.out.Flush()
	fmt.Fprint(p.err, status)
	p.status = status
}

// clear takes that line away.
func (p *printer) clear() {
	if p.status != "" {
		fmt.Fprint(p.err, "\r"+strings.Repeat(" ", utf8.RuneCountInString(p.status))+"\r")
		p.status = ""
	}
}

func (p *printer) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clear()
	p.out.Flush()
}
