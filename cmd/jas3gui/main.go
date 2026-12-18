// Command jas3gui is the desktop program of jas3tool: what there is in S3-compatible
// stores, in a window, and the work that moves it, in queues that outlive the program.
//
// The window is made with quevu. The objects are a page that the web engine of the
// system draws and the program itself serves, with no server and no port; the questions
// are forms and the pickers of the system; and each queue has a log, kept in SQLite,
// besides a tab where its work can be followed and changed.
//
// It takes the same credentials file as jas3tool, and keeps its work, its settings and
// its logs in a folder of its own: see [stateFolder].
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/pablo-botella/jas3tool/internal/desk"
	"github.com/pablo-botella/jas3tool/profiles"
	qwebview "github.com/pablo-botella/quevu-webview"
	"github.com/pablo-botella/quevu/qui"
)

func main() {
	// The commands that write the documentation this program carries, if it is one of
	// them that was asked for.
	if err, done := MkskillSpec.CheckParams(); done {
		return
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "jas3gui:", err)
		os.Exit(exitFailed)
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// What run ends with.
const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
)

// The variables of the environment it reads, besides the ones of the stores that the
// credentials file names.
const (
	envCredentials = "JAS3TOOL_CREDENTIALS" // the same as jas3tool's
	envState       = "JAS3TOOL_STATE"
)

// options are what the command line says.
type options struct {
	credentials string // the file with the stores
	state       string // the folder of what outlives the program
	devTools    bool   // the developer tools of the page can be opened
	version     bool
}

func parse(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("jas3gui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.credentials, "credentials", "", "the credentials `file`, which can also be said with "+envCredentials)
	fs.StringVar(&o.state, "state", "", "the `folder` where the work, the settings and the logs are kept, which can also be said with "+envState)
	fs.BoolVar(&o.devTools, "devtools", false, "let the developer tools of the page be opened, with F12")
	fs.BoolVar(&o.version, "version", false, "say which version this is, and end")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "jas3gui shows what there is in S3-compatible stores, in a window.\n\nUsage: jas3gui [options]\n\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return o, fmt.Errorf("jas3gui takes no arguments, and it was given %q", fs.Arg(0))
	}
	var err error
	if o.credentials = cmp.Or(o.credentials, os.Getenv(envCredentials)); o.credentials == "" {
		if o.credentials, err = profiles.DefaultPath(); err != nil {
			return o, fmt.Errorf("there is no folder for the credentials file: %w", err)
		}
	}
	if o.state = cmp.Or(o.state, os.Getenv(envState)); o.state == "" {
		if o.state, err = stateFolder(); err != nil {
			return o, fmt.Errorf("there is no folder for what outlives the program: %w", err)
		}
	}
	return o, nil
}

// stateFolder is where the program keeps what outlives it when nobody says otherwise: the
// work of its queues, its settings and its logs. It is not a cache: what is there is not
// to be lost, and the next time it goes on from it.
//
//   - Windows: jas3tool in the local application data, %LocalAppData%\jas3tool.
//   - macOS: ~/Library/Application Support/jas3tool.
//   - Elsewhere: jas3tool in $XDG_STATE_HOME, which is ~/.local/state when it is not set.
func stateFolder() (string, error) {
	switch runtime.GOOS {
	case "windows":
		if dir := os.Getenv("LocalAppData"); dir != "" {
			return filepath.Join(dir, "jas3tool"), nil
		}
		dir, err := os.UserConfigDir()
		return filepath.Join(dir, "jas3tool"), err
	case "darwin", "ios":
		dir, err := os.UserConfigDir()
		return filepath.Join(dir, "jas3tool"), err
	}
	if dir := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "jas3tool"), nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "jas3tool"), err
}

// version is the version of the program, as its documentation says it.
func version() string { return MkskillSpec.Version }

func run(args []string, stdout, stderr io.Writer) int {
	o, err := parse(args, stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case err != nil:
		fmt.Fprintln(stderr, "jas3gui:", err)
		return exitUsage
	case o.version:
		fmt.Fprintln(stdout, "jas3gui", version())
		return exitOK
	}
	w := qui.NewWindow("jas3gui")
	if !qui.Available() {
		fmt.Fprintln(stderr, "jas3gui: there is no window here. It needs a build with cgo and a desktop to open it on: on Linux, GTK 3 and a display. jas3tool does the same from a terminal.")
		return exitFailed
	}
	p := &program{opt: o, w: w}
	if err := p.open(); err != nil {
		p.fail(err)
	}
	if err := w.Run(); err != nil {
		fmt.Fprintln(stderr, "jas3gui:", err)
		p.exit = exitFailed
	}
	p.end()
	p.logs.release()
	return p.exit
}

// program is the window and what it shows.
type program struct {
	opt  options
	w    *qui.Window
	desk *desk.Desk
	page *qwebview.Tab
	work *work
	logs *logs
	ask  *dialogs
	exit int

	mu      sync.Mutex
	closing bool // the user said to close it, and it is closing
	ended   bool // the desk and the logs are closed
}

// open puts together what the window has.
func (p *program) open() error {
	p.ask = &dialogs{p: p}
	p.logs = openLogs(filepath.Join(p.opt.state, "logs"))
	p.work = &work{p: p, rows: map[string]*row{}}
	d, err := desk.Open(desk.Options{
		Credentials: p.opt.credentials,
		Folder:      p.opt.state,
		Ask:         p.ask,
		Log:         p.logs.writer,
		Show:        p.work.show,
		UserAgent:   "jas3gui/" + strings.TrimPrefix(version(), "v"),
	})
	if errors.Is(err, desk.ErrOpen) {
		return fmt.Errorf("jas3gui is already open with the work kept in %s, and only one at a time can use that folder: go to the one that is open", p.opt.state)
	}
	if err != nil {
		return err
	}
	p.desk = d

	if err := qwebview.Scheme("jas3gui"); err != nil {
		return err
	}
	options := []qwebview.Option{qwebview.DataDir(filepath.Join(p.opt.state, "web")), qwebview.Place(qui.Weight(100))}
	if p.opt.devTools {
		options = append(options, qwebview.DevTools())
	}
	p.page = qwebview.Open(p.w, "Objects", qwebview.Handler(d.Handler()), options...)
	p.work.open()
	p.logs.show(p.w, d.Activity().Lines)
	p.menus()
	p.w.SetStats(0, nil) // what the logs hold back is of no interest to the user
	p.w.OnReady(p.ready)
	p.w.OnClose(p.close)
	go p.watchPage()
	return nil
}

// fail tells why the program cannot go on, and ends it when that has been read.
func (p *program) fail(err error) {
	p.exit = exitFailed
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.w.OnClose(p.w.Quit)
	go func() {
		p.ask.tell("jas3gui cannot start", sentence(err))
		p.w.Quit()
	}()
}

// ready is when the window is on the screen.
func (p *program) ready() {
	go p.work.follow()
	p.offerLeftWork()
}

// offerLeftWork asks whether to go on with the work that was left the last time. Until the
// user says so the queues that have it are paused: it may be a long time later.
func (p *program) offerLeftWork() {
	var left []desk.LineState
	var said strings.Builder
	for _, l := range p.desk.Activity().Lines {
		if !l.Left {
			continue
		}
		left = append(left, l)
		fmt.Fprintf(&said, "\n%s:", l.Title)
		n := 0
		for _, b := range l.Batches {
			if b.Finished {
				continue
			}
			if n++; n <= 5 {
				fmt.Fprintf(&said, "\n    %s", b.Title)
			}
		}
		if n > 5 {
			fmt.Fprintf(&said, "\n    and %d more", n-5)
		}
	}
	if len(left) == 0 {
		return
	}
	if !p.ask.form("Work left", "Go on with it", p.page.Select,
		note("This was left to be done the last time jas3gui was open:\n"+said.String()+"\n\nIt can also be done later: it waits, paused, in Transfers.")) {
		return
	}
	for _, l := range left {
		if err := p.desk.Order(context.Background(), l.Name, desk.Resume, 0); err != nil {
			p.ask.tell("Work left", sentence(err))
		}
	}
}

// close is what happens when the user asks to close the window.
func (p *program) close() {
	p.mu.Lock()
	if p.closing {
		p.mu.Unlock()
		return
	}
	p.closing = true
	p.mu.Unlock()
	if moving := p.moving(); moving != "" {
		if !p.ask.form("Close jas3gui", "Close", nil, note(moving+"\n\nIt stops now, and goes on the next time jas3gui opens.")) {
			p.mu.Lock()
			p.closing = false
			p.mu.Unlock()
			return
		}
	}
	p.end()
	p.w.Quit()
}

// moving tells what is being moved, if anything is.
func (p *program) moving() string {
	var out []string
	for _, l := range p.desk.Activity().Lines {
		if l.Paused || l.Dead != "" {
			continue
		}
		n := 0
		for _, b := range l.Batches {
			if !b.Finished {
				n++
			}
		}
		if n > 0 {
			out = append(out, fmt.Sprintf("%s: %s to do.", l.Title, count(int64(n), "thing")))
		}
	}
	return strings.Join(out, "\n")
}

// end closes what is open, once: the desk first, which is what writes to the logs.
func (p *program) end() {
	p.mu.Lock()
	ended := p.ended
	p.ended = true
	p.mu.Unlock()
	if ended {
		return
	}
	if p.work != nil {
		p.work.stop()
	}
	if p.desk != nil {
		if err := p.desk.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "jas3gui:", err)
		}
	}
	if p.logs != nil {
		p.logs.close()
	}
}

// watchPage tells why the page is gone, if it goes while the program is open: that is
// because there is no web engine to show it with.
func (p *program) watchPage() {
	<-p.page.Done()
	p.mu.Lock()
	closing := p.closing
	p.mu.Unlock()
	if closing {
		return
	}
	err := p.page.Err()
	if errors.Is(err, qwebview.ErrNoEngine) {
		p.ask.tell("There is no page", "There is no web engine on this computer to show the objects with. On Windows it is WebView2, which comes with Windows 11 and can be installed on Windows 10; on Linux it is WebKitGTK, libwebkit2gtk-4.1.\n\nThe transfers and their logs are here all the same.")
		return
	}
	if err != nil {
		p.ask.tell("There is no page", "The page of the objects ended: "+sentence(err))
	}
}

// sentence writes an error as a sentence: with a capital letter and a full stop.
func sentence(err error) string {
	s := err.Error()
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// count writes how many there are of something: "1 file", "1,234 files".
func count(n int64, what string) string {
	if n != 1 {
		what += "s"
	}
	return thousands(n) + " " + what
}

// thousands writes a number with commas between its thousands.
func thousands(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
