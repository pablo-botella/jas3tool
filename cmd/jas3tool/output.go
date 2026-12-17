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
	"unicode"
	"unicode/utf8"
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
	fmt.Fprintln(p.err, visible(fmt.Sprintf(format, args...)))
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

// visible writes a name so that it stays on its line and does nothing to the terminal:
// a key can have any character.
func visible(s string) string {
	odd := func(r rune) bool {
		return unicode.IsControl(r) || r == utf8.RuneError || r == '\u2028' || r == '\u2029' || isBidi(r)
	}
	if !strings.ContainsFunc(s, odd) {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&sb, `\x%02x`, s[i])
		case r == '\n':
			sb.WriteString(`\n`)
		case r == '\r':
			sb.WriteString(`\r`)
		case r == '\t':
			sb.WriteString(`\t`)
		case odd(r) && r < 0x100:
			fmt.Fprintf(&sb, `\x%02x`, r)
		case odd(r):
			fmt.Fprintf(&sb, `\u%04x`, r)
		default:
			sb.WriteRune(r)
		}
		i += n
	}
	return sb.String()
}

// isBidi tells the characters that change the order the others are shown in.
func isBidi(r rune) bool { return r >= '\u202a' && r <= '\u202e' || r >= '\u2066' && r <= '\u2069' }
