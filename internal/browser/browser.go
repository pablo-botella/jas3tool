// Package browser drives a browser without a window, for the tests of what is shown in one.
// It speaks the protocol of the developer tools of Edge and Chrome, and needs nothing that
// is not in the standard library.
//
// The keys and the clicks are the ones of the browser itself: what they do is what they do
// to somebody who is in front of it.
package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Find gives the program of a browser that can be driven, or nothing if there is none. The
// environment variable JAS3TOOL_TEST_BROWSER says which one to use.
func Find() string {
	if program, ok := os.LookupEnv("JAS3TOOL_TEST_BROWSER"); ok {
		return program
	}
	switch runtime.GOOS {
	case "windows":
		for _, root := range []string{os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramFiles"), os.Getenv("LocalAppData")} {
			for _, name := range []string{`Microsoft\Edge\Application\msedge.exe`, `Google\Chrome\Application\chrome.exe`} {
				if program := filepath.Join(root, name); root != "" && isFile(program) {
					return program
				}
			}
		}
	case "darwin":
		for _, program := range []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge"} {
			if isFile(program) {
				return program
			}
		}
	default:
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"} {
			if program, err := exec.LookPath(name); err == nil {
				return program
			}
		}
	}
	return ""
}

func isFile(name string) bool {
	info, err := os.Stat(name)
	return err == nil && !info.IsDir()
}

// Browser is one that is running.
type Browser struct {
	cmd    *exec.Cmd
	dir    string
	addr   string
	exited chan struct{}
}

// Start starts one, with nothing in it and nothing of the user's.
func Start(program string) (_ *Browser, err error) {
	dir, err := os.MkdirTemp("", "browser")
	if err != nil {
		return nil, err
	}
	b := &Browser{dir: dir, exited: make(chan struct{})}
	args := []string{
		"--headless=new", "--remote-debugging-port=0", "--user-data-dir=" + dir,
		"--no-first-run", "--no-default-browser-check", "--disable-extensions", "--disable-sync",
		"--disable-background-networking", "--disable-component-update", "--disable-gpu", "--mute-audio",
	}
	if runtime.GOOS == "linux" {
		args = append(args, "--no-sandbox") // in a container there is nothing to make one with
	}
	b.cmd = exec.Command(program, append(args, "about:blank")...)
	// What it writes in the folder of temporary files goes in one of its own, and with it.
	tmp := filepath.Join(dir, "tmp")
	if err := os.Mkdir(tmp, 0o700); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	b.cmd.Env = append(os.Environ(), "TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp)
	if err := b.cmd.Start(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	go func() { b.cmd.Wait(); close(b.exited) }()
	defer func() {
		if err != nil {
			b.Close()
		}
	}()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		// It writes there the port that it has found.
		data, err := os.ReadFile(filepath.Join(dir, "DevToolsActivePort"))
		if port, _, ok := strings.Cut(string(data), "\n"); err == nil && ok {
			b.addr = "127.0.0.1:" + strings.TrimSpace(port)
			return b, nil
		}
		select {
		case <-b.exited:
			return nil, fmt.Errorf("%s has ended: %v", program, b.cmd.ProcessState)
		default:
		}
	}
	return nil, fmt.Errorf("%s does not say where it listens", program)
}

// Close ends it, and leaves nothing of it.
func (b *Browser) Close() error {
	if b.addr != "" {
		if p, err := b.attach("/json/version", nil); err == nil {
			p.call("Browser.close", nil, nil)
			p.conn.close()
		}
		select {
		case <-b.exited:
		case <-time.After(5 * time.Second):
		}
	}
	b.cmd.Process.Kill()
	<-b.exited
	var err error
	for range 100 { // the rest of its processes take a little longer to leave the files
		if err = os.RemoveAll(b.dir); err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return err
}

// target is something that the browser lets be driven.
type target struct {
	ID     string `json:"id"`
	Type   string `json:"type"`
	URL    string `json:"url"`
	Socket string `json:"webSocketDebuggerUrl"`
}

func (b *Browser) attach(path string, into *target) (*Page, error) {
	method := "GET"
	if strings.HasPrefix(path, "/json/new") {
		method = "PUT"
	}
	req, err := http.NewRequest(method, "http://"+b.addr+path, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if into == nil {
		into = new(target)
	}
	if err := json.NewDecoder(res.Body).Decode(into); err != nil {
		return nil, err
	}
	return dialPage(into.Socket)
}

// Open opens a page of its own.
func (b *Browser) Open(url string) (*Page, error) {
	var t target
	p, err := b.attach("/json/new?about:blank", &t)
	if err != nil {
		return nil, err
	}
	p.end = func() {
		if res, err := http.Get("http://" + b.addr + "/json/close/" + t.ID); err == nil {
			res.Body.Close()
		}
	}
	if err := p.Size(1200, 760, 1, false); err != nil {
		return nil, err
	}
	return p, p.Go(url)
}

// Attach drives the first page of a browser that somebody else has started, if the address
// of the page has something in it.
func Attach(addr, has string) (*Page, error) {
	err := errors.New("nobody listens at " + addr)
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		var all []target
		res, e := http.Get("http://" + addr + "/json/list")
		if e != nil {
			continue
		}
		err = json.NewDecoder(res.Body).Decode(&all)
		res.Body.Close()
		for _, t := range all {
			if t.Type == "page" && strings.Contains(t.URL, has) {
				return dialPage(t.Socket)
			}
		}
		if err == nil {
			err = fmt.Errorf("there is no page like %q at %s", has, addr)
		}
	}
	return nil, err
}

// Page is one that is open.
type Page struct {
	conn *socket
	end  func()

	mu      sync.Mutex
	last    int
	waiting map[int]chan message
	said    []string
	gone    error
}

type message struct {
	ID     int             `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func dialPage(address string) (*Page, error) {
	conn, err := dial(address)
	if err != nil {
		return nil, err
	}
	p := &Page{conn: conn, waiting: map[int]chan message{}}
	go p.listen()
	for _, domain := range []string{"Page", "Runtime", "Log"} {
		if err := p.call(domain+".enable", nil, nil); err != nil && domain != "Page" {
			break // the browser itself is not a page
		}
	}
	return p, nil
}

func (p *Page) listen() {
	for {
		data, err := p.conn.read()
		var m message
		if err == nil {
			err = json.Unmarshal(data, &m)
		}
		p.mu.Lock()
		if err != nil {
			p.gone = err
			for _, c := range p.waiting {
				close(c)
			}
			p.waiting = nil
			p.mu.Unlock()
			return
		}
		if c := p.waiting[m.ID]; c != nil {
			delete(p.waiting, m.ID)
			c <- m
		} else if m.Method != "" {
			p.hear(m)
		}
		p.mu.Unlock()
	}
}

// hear takes note of what the page says by itself. What it says in its console and what
// goes wrong in it is kept.
func (p *Page) hear(m message) {
	type thing struct {
		Value       any    `json:"value"`
		Description string `json:"description"`
	}
	switch m.Method {
	case "Runtime.consoleAPICalled":
		var v struct {
			Type string  `json:"type"`
			Args []thing `json:"args"`
		}
		json.Unmarshal(m.Params, &v)
		var line strings.Builder
		line.WriteString(v.Type + ":")
		for _, a := range v.Args {
			if a.Description == "" {
				a.Description = fmt.Sprint(a.Value)
			}
			line.WriteString(" " + a.Description)
		}
		p.said = append(p.said, line.String())
	case "Runtime.exceptionThrown":
		var v struct {
			Details struct {
				Text      string `json:"text"`
				Exception thing  `json:"exception"`
			} `json:"exceptionDetails"`
		}
		json.Unmarshal(m.Params, &v)
		p.said = append(p.said, strings.TrimSpace("exception: "+v.Details.Text+" "+v.Details.Exception.Description))
	case "Log.entryAdded":
		var v struct {
			Entry struct{ Level, Text, URL string } `json:"entry"`
		}
		json.Unmarshal(m.Params, &v)
		p.said = append(p.said, strings.TrimSpace(v.Entry.Level+": "+v.Entry.Text+" "+v.Entry.URL))
	}
}

func (p *Page) call(method string, params, into any) error {
	if params == nil {
		params = struct{}{}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	answer := make(chan message, 1)
	p.mu.Lock()
	if p.gone != nil {
		p.mu.Unlock()
		return p.gone
	}
	p.last++
	id := p.last
	p.waiting[id] = answer
	p.mu.Unlock()
	data, err := json.Marshal(message{ID: id, Method: method, Params: raw})
	if err != nil {
		return err
	}
	if err := p.conn.write(data); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	select {
	case m, ok := <-answer:
		if !ok {
			return errors.New("the page is gone")
		}
		if m.Error != nil {
			return fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		if into != nil {
			return json.Unmarshal(m.Result, into)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s: there is no answer", method)
	}
}

// Go takes the page to an address.
func (p *Page) Go(url string) error {
	var v struct {
		Error string `json:"errorText"`
	}
	err := p.call("Page.navigate", map[string]any{"url": url}, &v)
	if err == nil && v.Error != "" {
		err = fmt.Errorf("%s: %s", url, v.Error)
	}
	return err
}

// Size changes the size of the page, in pixels of its own, how many real ones there are in
// each, and whether it is dark.
func (p *Page) Size(width, height int, scale float64, dark bool) error {
	err := p.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": height, "deviceScaleFactor": scale, "mobile": false}, nil)
	if err != nil {
		return err
	}
	scheme := "light"
	if dark {
		scheme = "dark"
	}
	return p.call("Emulation.setEmulatedMedia", map[string]any{"features": []any{map[string]any{"name": "prefers-color-scheme", "value": scheme}}}, nil)
}

// Eval runs a piece of JavaScript, waits for it if it is a promise, and leaves its value.
func (p *Page) Eval(js string, into any) error {
	var v struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Wrong *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	err := p.call("Runtime.evaluate", map[string]any{"expression": js, "awaitPromise": true, "returnByValue": true, "userGesture": true}, &v)
	if err != nil {
		return err
	}
	if v.Wrong != nil {
		return fmt.Errorf("%s %s", v.Wrong.Text, v.Wrong.Exception.Description)
	}
	if into == nil || v.Result.Value == nil {
		return nil
	}
	return json.Unmarshal(v.Result.Value, into)
}

// Until waits for something to be true.
func (p *Page) Until(js string) error {
	var last error
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(15 * time.Millisecond) {
		var is bool
		if last = p.Eval("!!("+js+")", &is); last == nil && is {
			return nil
		}
	}
	return fmt.Errorf("it never came to be: %s %w", js, last)
}

// Point is a place in the page.
type Point struct{ X, Y float64 }

// Find tells where the middle of an element is. The selector is one of CSS or, if it
// begins with $, an expression that gives the element.
func (p *Page) Find(selector string) (at Point, err error) {
	which := selector
	if !strings.HasPrefix(selector, "$") {
		name, _ := json.Marshal(selector)
		which = "document.querySelector(" + string(name) + ")"
	}
	var got *Point
	if err := p.Eval(`(() => { const r = (`+which+`)?.getBoundingClientRect();
		return r?.width && r.height ? { X: r.x + r.width / 2, Y: r.y + r.height / 2 } : null })()`, &got); err != nil {
		return at, err
	}
	if got == nil {
		return at, fmt.Errorf("%s cannot be seen", selector)
	}
	return *got, nil
}

// Click clicks in the middle of an element. The way can be any of "double", "right",
// "ctrl", "shift" and "alt", together.
func (p *Page) Click(selector string, way ...string) error {
	at, err := p.Find(selector)
	if err != nil {
		return err
	}
	return p.ClickAt(at, way...)
}

// ClickAt clicks in a place.
func (p *Page) ClickAt(at Point, way ...string) error {
	button, times, held := "left", 1, 0
	for _, w := range way {
		switch w {
		case "double":
			times = 2
		case "right":
			button = "right"
		default:
			held |= modifiers[w]
		}
	}
	event := func(kind string, n int) error {
		return p.call("Input.dispatchMouseEvent", map[string]any{"type": kind, "x": at.X, "y": at.Y, "button": button, "clickCount": n, "modifiers": held}, nil)
	}
	err := event("mouseMoved", 0)
	for n := 1; n <= times && err == nil; n++ {
		if err = event("mousePressed", n); err == nil {
			err = event("mouseReleased", n)
		}
	}
	return err
}

// Wheel turns the wheel over an element.
func (p *Page) Wheel(selector string, down float64) error {
	at, err := p.Find(selector)
	if err != nil {
		return err
	}
	return p.call("Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": at.X, "y": at.Y, "deltaX": 0, "deltaY": down}, nil)
}

var modifiers = map[string]int{"alt": 1, "ctrl": 2, "meta": 4, "shift": 8}

var keyCodes = map[string]int{
	"Backspace": 8, "Tab": 9, "Enter": 13, "Escape": 27, "Space": 32, "PageUp": 33, "PageDown": 34, "End": 35, "Home": 36,
	"ArrowLeft": 37, "ArrowUp": 38, "ArrowRight": 39, "ArrowDown": 40, "Insert": 45, "Delete": 46, "ContextMenu": 93,
	"F2": 113, "F5": 116, "F6": 117, "F10": 121,
}

// Press presses some keys, one after the other: "ArrowDown", "ctrl+a", "x".
func (p *Page) Press(keys ...string) error {
	for _, k := range keys {
		held, name := 0, k
		for {
			m, rest, ok := strings.Cut(name, "+")
			if !ok || rest == "" || modifiers[m] == 0 {
				break
			}
			held |= modifiers[m]
			name = rest
		}
		key, code, text := name, keyCodes[name], ""
		switch {
		case name == "Space":
			key, text = " ", " "
		case name == "Enter":
			text = "\r"
		case code == 0 && len([]rune(name)) == 1:
			text = name
			code = int(unicode.ToUpper([]rune(name)[0]))
		case code == 0:
			return fmt.Errorf("there is no key called %s", name)
		}
		down := map[string]any{"type": "rawKeyDown", "key": key, "code": name, "windowsVirtualKeyCode": code, "modifiers": held}
		if text != "" && held&^modifiers["shift"] == 0 {
			down["type"], down["text"] = "keyDown", text
		}
		if err := p.call("Input.dispatchKeyEvent", down, nil); err != nil {
			return err
		}
		if err := p.call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": key, "code": name, "windowsVirtualKeyCode": code, "modifiers": held}, nil); err != nil {
			return err
		}
	}
	return nil
}

// Type writes a text where the cursor is.
func (p *Page) Type(text string) error {
	return p.call("Input.insertText", map[string]any{"text": text}, nil)
}

// Picture is what the page looks like, as a PNG.
func (p *Page) Picture() ([]byte, error) {
	var v struct {
		Data string `json:"data"`
	}
	if err := p.call("Page.captureScreenshot", map[string]any{"format": "png"}, &v); err != nil {
		return nil, err
	}
	return io.ReadAll(base64.NewDecoder(base64.StdEncoding, strings.NewReader(v.Data)))
}

// Said is what the page has written in its console since the last time, and what has gone
// wrong in it.
func (p *Page) Said() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	said := p.said
	p.said = nil
	return said
}

// Close closes it.
func (p *Page) Close() {
	if p.end != nil {
		p.end()
	}
	p.conn.close()
}
