package desk

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/internal/browser"
	"github.com/pablo-botella/jas3tool/s3test"
)

var (
	picturesIn = flag.String("pictures", "", "a folder where to leave what the page looks like in the tests")
	patience   = flag.Duration("patience", 8*time.Second, "how long the page has to look like it should")
)

// screen is the page in a browser, with somebody in front of it.
type screen struct {
	*fixture
	b    *browser.Browser
	p    *browser.Page
	fine []string // what the console may say
}

// TestPage tries the page in a browser without a window, if there is one.
func TestPage(t *testing.T) {
	program := browser.Find()
	if program == "" || testing.Short() {
		t.Skip("there is no browser to see the page with")
	}
	b, err := browser.Start(program)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, c := range []struct {
		name string
		try  func(*screen)
	}{
		{"first", pageFirst}, {"browse", pageBrowse}, {"names", pageNames}, {"order", pageOrder}, {"marks", pageMarks},
		{"pages", pagePages}, {"menus", pageMenus}, {"questions", pageQuestions}, {"work", pageWork}, {"failures", pageFailures},
		{"held", pageHeld}, {"details", pageDetails}, {"versions", pageVersions}, {"weigh", pageWeigh}, {"stores", pageStores},
		{"memory", pageMemory}, {"slow", pageSlow}, {"errors", pageErrors}, {"sizes", pageSizes}, {"late", pageLate},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &screen{fixture: fresh(t), b: b}
			defer func() {
				if s.p == nil {
					return
				}
				if t.Failed() || *picturesIn != "" {
					s.picture("end")
				}
				for _, line := range s.p.Said() {
					if !slices.ContainsFunc(s.fine, func(part string) bool { return strings.Contains(line, part) }) {
						t.Errorf("the page says %s", line)
					}
				}
				s.p.Close()
			}()
			c.try(s)
		})
	}
}

func (s *screen) must(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
}

// show opens the page, and waits for it to know the stores.
func (s *screen) show() {
	s.t.Helper()
	p, err := s.b.Open(s.web.URL)
	s.must(err)
	s.p = p
	s.until("typeof stores === 'object' && stores.every((s) => buckets.has(s.name)) && !$('#frame dash-client').matches(':not(:defined) *')")
}

// in opens the page in a folder of the bucket b.
func (s *screen) in(key string) {
	s.t.Helper()
	if s.p == nil {
		s.show()
	}
	raw, _ := json.Marshal(at(key))
	s.js("go({ key: '', ..." + string(raw) + " })")
	s.still()
}

func (s *screen) js(js string) {
	s.t.Helper()
	s.must(s.p.Eval("{"+js+"}", nil))
}

func (s *screen) until(js string) {
	s.t.Helper()
	s.must(s.p.Until(js))
}

// still waits until nothing is on its way to the page.
func (s *screen) still() {
	s.t.Helper()
	s.until("opened && !openHere.busy && !coming.now && !state.reading && !state.weighing")
}

// click waits for what it has to click on, and for it to be still.
func (s *screen) click(selector string, way ...string) {
	s.t.Helper()
	var was browser.Point
	var err error
	for end := time.Now().Add(*patience); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		var at browser.Point
		if at, err = s.p.Find(selector); err == nil && at == was {
			s.must(s.p.ClickAt(at, way...))
			return
		}
		was = at
	}
	s.t.Fatal(err)
}

func (s *screen) press(keys ...string) {
	s.t.Helper()
	s.must(s.p.Press(keys...))
}

func (s *screen) write(text string) {
	s.t.Helper()
	s.must(s.p.Type(text))
}

func (s *screen) picture(name string) {
	dir := *picturesIn
	if dir == "" {
		if !s.t.Failed() {
			return // unasked for, a picture is only worth keeping to see what went wrong
		}
		dir = os.TempDir()
	}
	os.MkdirAll(dir, 0o777)
	file := filepath.Join(dir, strings.ReplaceAll(s.t.Name(), "/", "-")+"-"+name+".png")
	data, err := s.p.Picture()
	if err == nil {
		err = os.WriteFile(file, data, 0o666)
	}
	if err != nil {
		s.t.Log(err)
	} else if s.t.Failed() {
		s.t.Log("there is a picture in " + file)
	}
}

// is waits for an expression to have a value, which is compared as text.
func (s *screen) is(js string, want any) {
	s.t.Helper()
	text, ok := want.(string)
	if !ok {
		raw, _ := json.Marshal(want)
		text = string(raw)
	}
	var got any
	for end := time.Now().Add(*patience); ; time.Sleep(15 * time.Millisecond) {
		var err error
		if got, err = s.value(js); err == nil && got == text {
			return
		}
		if time.Now().After(end) {
			s.t.Errorf("%s\n   is: %v %v\nshould be: %s%s", js, got, err, text, s.trail())
			return
		}
	}
}

func (s *screen) value(js string) (string, error) {
	var v any
	if err := s.p.Eval(js, &v); err != nil {
		return "", err
	}
	if text, ok := v.(string); ok {
		return text, nil
	}
	raw, _ := json.Marshal(v)
	return string(raw), nil
}

const (
	drawn = `$$("#rows tbody tr").map((r) => r.cells[2]?.textContent).join("|")`
	focus = `$("#rows tr.focused")?.cells[2].textContent`
	boxed = `$$("#rows tbody tr").filter((r) => $("[title=Marked]", r)).map((r) => r.cells[2].textContent).join("|")`
	asks  = `$("#ask dialog")?.open ? $("#ask .lb-title").textContent : ""`
	crumb = `$$("#crumbs button").map((b) => b.textContent).join(" > ")`
)

// names waits for the rows that are drawn to be some.
func (s *screen) names(want ...string) {
	s.t.Helper()
	s.is(drawn, strings.Join(want, "|"))
}

// trace keeps in the page what is done with what it opens, for a scene that fails now and
// then: what it keeps comes out with the failure. The functions are the same ones, and
// what they have of their own too.
func (s *screen) trace() {
	s.t.Helper()
	s.js(`window.trail = [];
		const note = (what, args) => trail.push([Math.round(performance.now()), what, JSON.stringify(args)?.slice(0, 100),
			"seeking:" + (seeking?.name ?? "-"), "cursor:" + (cursor.row?.name ?? "-"), "changes:" + state.changes,
			"reading:" + state.reading, "calls:" + openHere.calls + "/" + openHere.applied].join(" "));
		for (const name of ["openHere", "take", "redraw", "sought", "came"]) {
			window[name] = new Proxy(window[name], {
				apply(f, self, args) {
					note(name, name === "take" ? [args[0]?.changes, args[0]?.reading, args[1]] : args);
					return Reflect.apply(f, self, args);
				},
			});
		}
		rows.addEventListener("row-select", (e) => note("row-select", [e.detail.row?.name, e.detail.index]));`)
}

// trail is what trace has kept, the last of it.
func (s *screen) trail() string {
	var lines []string
	if err := s.p.Eval(`window.trail ? trail.slice(-80) : []`, &lines); err != nil || len(lines) == 0 {
		return ""
	}
	return "\nwhat the page did:\n  " + strings.Join(lines, "\n  ")
}

// on waits for the cursor to be on a row.
func (s *screen) on(want string) {
	s.t.Helper()
	s.is(focus, want)
}

// marks waits for the rows that are drawn as marked to be some, and the program to agree.
func (s *screen) marks(want ...string) {
	s.t.Helper()
	s.is(boxed, strings.Join(want, "|"))
	s.is("amount(state.marked)", len(want))
}

// answers waits for the page to ask something, and presses a button.
func (s *screen) answers(title, button string) {
	s.t.Helper()
	s.is(asks, title)
	s.click(fmt.Sprintf(`$$("#ask .lb-footer button").find((b) => b.textContent === %q)`, button))
	s.is(asks, "")
}

// chooses opens a menu item by its name.
func (s *screen) chooses(label string) {
	s.t.Helper()
	s.until(`$("#menu")`)
	s.click(fmt.Sprintf(`$$("#menu closure-btn-item").find((b) => b.firstChild.textContent === %q)`, label))
}

func row3(name string) string {
	return fmt.Sprintf(`$$("#rows tbody tr").find((r) => r.cells[2].textContent === %q)`, name)
}

/* ---- What somebody does ---- */

// Without stores it says what they are, and the first one is added from there.
func pageFirst(s *screen) {
	s.close()
	os.Remove(s.opt.Credentials)
	s.open()
	s.show()
	s.is(`$("#rows h2").textContent`, "Add your first store")
	s.picture("empty")
	s.user.will(func(f form) bool {
		f.set("Name", "first")
		f.set("Endpoint", s.far.URL)
		f.set("Region", s.far.Region)
		f.set("Access key, or variable", s.far.AccessKey)
		f.set("Secret key, or variable", s.far.SecretKey)
		return true
	})
	s.click("#rows button.main")
	s.is(crumb, "first")
	s.names("away")
	s.is(`$("#stores dash-nav-item").textContent`, signs("bucket")+"away")
	s.press("Enter")
	s.is(crumb, "first > away")
	s.is(`$("#rows h2").textContent`, "This bucket is empty")
}

// signs is an icon of the page, which is a character.
func signs(name string) string {
	raw, _ := files.ReadFile("page/icons.js")
	_, rest, _ := strings.Cut(string(raw), "\""+name+"\": \"\\u")
	if rest == "" {
		_, rest, _ = strings.Cut(string(raw), name+": \"\\u")
	}
	var n rune
	fmt.Sscanf(rest[:4], "%x", &n)
	return string(n)
}

func pageBrowse(s *screen) {
	s.put("a.txt", "docs/deep/x.txt", "docs/one.txt", "docs/two.txt", "other docs/y.txt", "z.txt")
	s.show()
	s.is(`$("#rows h2").textContent`, "Choose a bucket")
	s.click(`$$("#stores dash-nav-item span").find((e) => e.textContent === "b")`)
	s.names("docs/", "other docs/", "a.txt", "z.txt")
	s.on("docs/")
	s.is(`$("#total").textContent`, "2 folders, 2 objects, 32 B plus folders")
	s.is(`$$("#stores dash-nav-item[selected]").map((e) => e.title).join()`, "b")

	s.press("Enter")
	s.names("deep/", "one.txt", "two.txt")
	s.is(crumb, "main > b > docs")
	s.press("ArrowDown", "ArrowDown")
	s.on("two.txt")
	s.press("Backspace")
	s.names("docs/", "other docs/", "a.txt", "z.txt")
	s.on("docs/")
	s.press("alt+ArrowLeft") // where it was before, and on what
	s.on("two.txt")
	s.press("alt+ArrowLeft", "alt+ArrowLeft")
	s.is(crumb, "main > b")
	s.press("alt+ArrowRight")
	s.is(crumb, "main > b > docs")
	s.press("alt+ArrowUp")
	s.is(crumb, "main > b")
	s.click(row3("other docs/"), "double")
	s.names("y.txt")
	s.is("future.length", 0)
	s.click(`$$("#crumbs button")[1]`)
	s.on("other docs/")
	s.click(`$$("#crumbs button")[0]`)
	s.names("b", "other")
	s.on("b")
	s.is(`$("#total").textContent`, "2 buckets")

	// An address that is written.
	s.press("F6")
	s.is(`document.activeElement.id + " " + document.activeElement.value`, "typed s3://main@")
	s.write("s3://main@b/docs/two.txt")
	s.press("Enter")
	s.is(crumb, "main > b > docs")
	s.on("two.txt")
	s.press("F6")
	s.write("b/docs/deep") // a folder without its slash
	s.press("Enter")
	s.is(crumb, "main > b > docs > deep")
	s.names("x.txt")
	s.press("ctrl+l")
	s.write("s3://main@b/docs/nothing")
	s.press("Enter")
	s.is(`$("#said status-msg").textContent`, "There is no nothing here.")
	s.names("deep/", "one.txt", "two.txt")
	s.press("ctrl+l")
	s.write("s3://nobody@b/")
	s.press("Enter")
	s.is(`$("#said status-msg").textContent`, "There is no store called nobody.")
	s.is(`$("#said").getAttribute("type")`, "danger")
	s.click("#said closure-btn")
	s.is(`$("#said").hidden`, true)
	s.press("F6", "Escape")
	s.is(`document.activeElement.id`, "rows")

	s.click("#flat")
	s.still()
	s.names("deep/x.txt", "one.txt", "two.txt")
	s.click(`$$("#stores dash-nav-group")[1].querySelector("span")`) // away, which is of the other store
	s.is(crumb, "far > away")
	s.is(`$("#flat").checked`, false)
	s.is(`$("#rows h2").textContent`, "This bucket is empty")
}

// Nothing in a name can do anything in the page, and what cannot be seen is told.
func pageNames(s *screen) {
	names := []string{`"><script>bad()</script>`, "&lt;b&gt; &amp;", "<img src=x onerror=bad()>.txt", "a\u202egnp.exe", "bell\x07", "ñandú €.txt", "two\nlines"}
	for i, name := range names {
		if i%2 == 0 {
			name += "/in"
		}
		s.put(name)
	}
	s.srv.Set("b", "file.txt", []byte("<script>bad()</script>"), http.Header{"Content-Type": {"text/html"}, "X-Amz-Meta-Note": {"<img src=x onerror=bad()>"}})
	s.show()
	s.js("window.bad = () => (window.wrong = true)")
	s.in("")
	s.press("ctrl+shift+ArrowDown") // it does nothing, and it does not break anything
	s.is(`$$("#rows tbody tr").map((r) => r.cells[2].textContent).sort().join("|")`,
		`"><script>bad()</|&lt;b&gt; &amp;|<img src=x onerror=bad()>.txt/|a\u202egnp.exe|bell\x07/|file.txt|two\nlines/|ñandú €.txt`)
	s.picture("odd")
	for range names {
		s.press("ArrowDown")
		time.Sleep(50 * time.Millisecond)
	}
	s.press("f")
	s.on("file.txt")
	s.is(`$("#preview pre")?.textContent`, "<script>bad()</script>")
	s.is(`$("#details [bind-rows=metadata] dd")?.textContent`, "<img src=x onerror=bad()>")
	s.js(`go({ ...here, key: "<img src=x onerror=bad()>/" })`)
	s.still()
	s.is(`$("#crumbs").textContent`, "mainb/<img src=x onerror=bad()>")
	s.js(`said("<img src=x onerror=bad()>", true)`)
	s.in("")
	s.press("ctrl+a", "Delete")
	s.answers("Delete", "Cancel")
	s.is("[document.images.length, document.scripts.length, !!window.wrong].join()", "0,8,false")
}

func pageOrder(s *screen) {
	for i, name := range []string{"b10.txt", "b9.txt", "a.txt", "C.txt", "dir/x"} {
		s.srv.Now = func() time.Time { return time.Date(2026, 5, 10-i, 12, 0, 0, 0, time.UTC) }
		s.srv.Set("b", name, make([]byte, 100*(i+1)), nil)
	}
	s.in("")
	s.names("dir/", "a.txt", "b9.txt", "b10.txt", "C.txt")
	s.is(`$$("#rows th").map((h) => h.getAttribute("aria-sort")).join()`, ",,ascending,,,,")
	head := func(n int) { s.click(fmt.Sprintf(`$$("#rows th")[%d]`, n)) }
	s.press("ArrowDown")
	s.on("a.txt")
	head(2)
	s.names("dir/", "C.txt", "b10.txt", "b9.txt", "a.txt")
	s.on("a.txt") // it goes wherever what it was on goes
	head(3)
	s.names("dir/", "C.txt", "a.txt", "b9.txt", "b10.txt")
	s.is(`$$("#rows th").map((h) => h.getAttribute("aria-sort")).join()`, ",,,descending,,,")
	head(5)
	s.names("dir/", "b10.txt", "b9.txt", "a.txt", "C.txt")
	head(5)
	s.names("dir/", "C.txt", "a.txt", "b9.txt", "b10.txt")

	s.press("ctrl+f")
	s.write("b")
	s.names("b9.txt", "b10.txt")
	s.is(`$("#total").textContent`, "2 objects, 300 B, out of 5")
	s.press("ArrowDown") // to the table
	s.is("document.activeElement.id", "rows")
	s.press("ctrl+f")
	s.write("?.t*")
	s.names("C.txt", "a.txt")
	s.press("ctrl+a")
	s.write("nothing like it")
	s.is(`$("#rows h2").textContent`, "Nothing has that in its name")
	s.click("#rows button.main")
	s.names("dir/", "C.txt", "a.txt", "b9.txt", "b10.txt")
	s.press("ctrl+f")
	s.write("b9")
	s.names("b9.txt")
	s.press("Escape")
	s.names("dir/", "C.txt", "a.txt", "b9.txt", "b10.txt")
	s.on("b9.txt")
	s.is(`$("#filter").value`, "")
}

func pageMarks(s *screen) {
	s.put("a", "b", "c", "d", "e", "f/x")
	s.in("")
	s.names("f/", "a", "b", "c", "d", "e")
	s.press("Space") // it marks it and goes down
	s.on("a")
	s.marks("f/")
	s.press("ArrowDown", "Insert")
	s.on("c")
	s.marks("f/", "b")
	s.is(`$("#marked").textContent`, "2 marked, 12 B plus folders")
	s.press("ArrowUp", "Space") // and it takes the mark off
	s.marks("f/")
	s.press("Escape")
	s.marks()

	// With shift, from where it was to where it goes; and back, it is less.
	s.press("Home")
	s.on("f/")
	s.press("ArrowDown", "shift+ArrowDown", "shift+ArrowDown", "shift+ArrowDown")
	s.on("d")
	s.marks("a", "b", "c", "d")
	s.press("shift+ArrowUp", "shift+ArrowUp")
	s.on("b")
	s.marks("a", "b")
	s.press("shift+ArrowUp", "shift+ArrowUp")
	s.on("f/")
	s.marks("f/", "a")
	s.press("shift+End")
	s.on("e")
	s.marks("a", "b", "c", "d", "e")
	s.press("ArrowUp", "Escape")
	s.marks()

	// With the mouse.
	s.click(row3("b") + ".cells[0].querySelector('button')")
	s.on("b")
	s.marks("b")
	s.click(row3("d")+".cells[2]", "ctrl")
	s.marks("b", "d")
	s.click(row3("d")+".cells[2]", "ctrl")
	s.marks("b")
	s.click(row3("a") + ".cells[2]")
	s.marks("b")
	s.click(row3("c")+".cells[2]", "shift")
	s.marks("a", "b", "c")
	s.click(row3("e")+".cells[0].querySelector('button')", "shift")
	s.marks("a", "b", "c", "d", "e")
	s.click(`$$("#rows th")[0]`) // all, and none
	s.marks("f/", "a", "b", "c", "d", "e")
	s.is(`$("#marked").textContent`, "6 marked, 60 B plus folders")
	s.click(`$$("#rows th")[0]`)
	s.marks()
	s.press("ctrl+a")
	s.marks("f/", "a", "b", "c", "d", "e")

	// What is marked goes on being so while it is filtered or put in another order.
	s.press("Escape", "ctrl+f")
	s.write("a")
	s.names("a")
	s.press("Enter", "Space", "Escape")
	s.marks()
	s.press("Space", "ctrl+f", "Escape")
	s.names("f/", "a", "b", "c", "d", "e")
	s.marks("a")
	s.press("F5")
	s.still()
	s.marks("a")

	// As fast as it goes.
	s.press("Escape", "Home")
	s.on("f/")
	s.press("Space", "Space", "Space", "Space")
	s.on("d")
	s.marks("f/", "a", "b", "c")
	s.is("state.marked.objects", 3)
}

// many puts a lot of objects, with three digits.
func (s *screen) many(n int) {
	for i := range n {
		s.put(fmt.Sprintf("%03d", i))
	}
}

func pagePages(s *screen) {
	s.many(100)
	s.put("last one")
	s.in("")
	s.on("000")
	s.is(`rows.getAttribute("page-size") > 15 && rows.getAttribute("page-size") < 25 && !$("#rows .dg-pagination").hidden`, true)
	s.is(`(() => { const b = $("#rows .dg-table-wrap"); return b.scrollHeight - b.clientHeight })()`, 0)
	s.press("End")
	s.on("last one")
	s.press("Home")
	s.on("000")
	s.press("PageDown", "PageDown", "PageDown")
	var n int
	s.must(s.p.Eval(`+rows.getAttribute("page-size")`, &n))
	s.until("cursor.at > " + fmt.Sprint(n))
	s.press("End", "Home")
	s.on("000")
	for range 30 { // through the end of the page, as fast as they come
		s.press("ArrowDown")
	}
	s.on("030")
	for range 25 {
		s.press("ArrowUp")
	}
	s.on("005")

	// What is written takes the cursor there, whatever page it is in.
	s.press("0", "4", "2")
	s.on("042")
	s.press("ArrowDown")
	s.on("043")
	time.Sleep(1100 * time.Millisecond)
	s.press("l", "a", "s", "t", "Space", "o")
	s.on("last one")
	time.Sleep(1100 * time.Millisecond)
	s.press("0")
	s.on("000")
	s.press("0") // the same one again is the next
	s.on("001")

	// A range through several pages.
	s.press("Home", "shift+End")
	s.is("amount(state.marked)", 101)
	s.press("shift+Home")
	s.marks("000")
	s.press("Escape")
	s.marks()

	// What a wheel is turned at once is a page.
	s.must(s.p.Wheel("#rows", 100))
	s.is("rows._offset ?? Math.floor(cursor.at / "+fmt.Sprint(n)+") * "+fmt.Sprint(n), n)
	time.Sleep(400 * time.Millisecond)
	s.must(s.p.Wheel("#rows", -100))
	s.until("cursor.at < " + fmt.Sprint(n))
	for range 9 { // and a trackpad says it little by little
		s.must(s.p.Wheel("#rows", 9))
	}
	time.Sleep(200 * time.Millisecond)
	s.until("cursor.at < " + fmt.Sprint(n))

	// With another size there are more, and the cursor stays where it was.
	s.press("0", "5", "0")
	s.on("050")
	s.must(s.p.Size(1200, 1000, 1, false))
	s.until(`+rows.getAttribute("page-size") > ` + fmt.Sprint(n))
	s.still()
	s.on("050")
	s.must(s.p.Size(1200, 500, 1, false))
	s.until(`+rows.getAttribute("page-size") < ` + fmt.Sprint(n))
	s.still()
	s.on("050")
	s.is(`(() => { const b = $("#rows .dg-table-wrap"); return b.scrollHeight - b.clientHeight })()`, 0)
}

func pageMenus(s *screen) {
	s.put("a.txt", "b.txt", "dir/x")
	s.in("")
	s.click(row3("a.txt") + ".cells[6].querySelector('button')")
	s.on("a.txt")
	s.until(`$("#menu")`)
	s.picture("menu")
	s.press("Escape")
	s.is(`!!$("#menu")`, false)
	s.is("rows.contains(document.activeElement)", true)
	s.press("ArrowDown") // the keyboard is still of the table
	s.on("b.txt")

	s.click(row3("a.txt")+".cells[2]", "right")
	s.on("a.txt")
	s.chooses("Copy address")
	s.is(`$("#said status-msg").textContent`, "The address is copied.")
	s.is(`!!$("#menu")`, false)

	// With the keyboard, and only what can be done can be chosen.
	s.press("Home")
	s.on("dir/")
	s.press("shift+F10", "o", "Enter")
	s.is(crumb, "main > b > dir")
	s.press("Backspace")
	s.on("dir/")
	s.press("ContextMenu")
	s.is(`$$("#menu closure-btn-item[disabled]").map((e) => e.firstChild.textContent).join()`, "Paste,Mark none")
	s.press("ArrowUp")
	s.is(`document.activeElement.firstChild.textContent`, "Unfinished uploads…")
	s.press("ArrowDown", "ArrowDown")
	s.is(`document.activeElement.firstChild.textContent`, "Download…")
	s.press("Escape")

	// What is marked, or only the row it is for if that one is not.
	s.press("Space")
	s.marks("dir/")
	s.click(row3("a.txt")+".cells[2]", "right")
	s.chooses("Delete…")
	s.is(`$("#ask .lb-body p").textContent`, "Delete this of s3://main@b/?\n\na.txt")
	s.press("Escape")
	s.is(asks, "")
	s.click(row3("a.txt")+".cells[2]", "ctrl")
	s.marks("dir/", "a.txt")
	s.click(row3("a.txt")+".cells[2]", "right")
	s.chooses("Delete…")
	s.is(`$("#ask .lb-body p").textContent`, "Delete this of s3://main@b/?\n\ndir/\na.txt")
	s.answers("Delete", "Cancel")

	// Where there is no row, it is for the place.
	s.must(s.p.ClickAt(browser.Point{X: 500, Y: 500}, "right"))
	s.until(`$("#menu")`)
	s.chooses("Mark the others")
	s.marks("b.txt")
	s.click("#tools [data-do=menu]")
	s.chooses("Include subfolders")
	s.still()
	s.names("a.txt", "b.txt", "dir/x")
	s.is(`$("#flat").checked`, true)

	// The ones of the stores.
	s.click("#stores dash-nav-item", "right")
	s.is(`$$("#menu closure-btn-item").map((e) => e.firstChild.textContent).join()`, "Open,Copy address,Unfinished uploads…")
	s.must(s.p.ClickAt(browser.Point{X: 600, Y: 600}))
	s.is(`!!$("#menu")`, false)
	s.click("#stores dash-nav-group > closure-btn")
	s.chooses("Open")
	s.is(crumb, "main")
	s.names("b", "other")
	s.click(row3("other")+".cells[2]", "right")
	s.chooses("Open")
	s.is(crumb, "main > other")
}

func pageQuestions(s *screen) {
	s.put("a", "b", "c", "d/1", "d/2")
	s.in("")
	s.press("ArrowDown", "Delete")
	s.is(asks, "Delete")
	s.is(`document.activeElement.textContent`, "Delete")
	s.picture("question")
	s.press("Escape")
	s.is(asks, "")
	s.is("document.activeElement.id", "rows") // and the keyboard goes back to the table
	s.press("ArrowUp")
	s.on("d/")
	s.press("ArrowDown", "Delete")
	s.is(asks, "Delete")
	s.press("Enter")
	s.is(asks, "")
	s.names("d/", "b", "c")
	s.on("b") // the one that comes after it
	s.press("Home", "Space", "Space")
	s.marks("d/", "b")
	s.click("#tools [data-do=delete]")
	s.is(`$("#ask .lb-body p").textContent`, "Delete this of s3://main@b/?\n\nd/\nb")
	s.answers("Delete", "Delete")
	s.names("c")
	s.marks()
	s.has(s.srv, "b", "c")
	s.press("Delete")
	s.answers("Delete", "Delete")
	s.is(`$("#rows h2").textContent`, "This bucket is empty")
	s.is(`$("#tools [data-do=delete]").hasAttribute("disabled")`, true)
	s.press("Delete", "F2", "ctrl+c") // there is nothing to do it with, and it says nothing
	s.is(asks, "")
	s.is(`$("#said").hidden`, true)
}

// What is uploaded appears where it goes, and what is going on is seen.
func pageWork(s *screen) {
	dir := s.t.TempDir()
	s.in("in/")
	s.trace()
	s.press("alt+Enter") // the details show the beginning of a text, and that is one of the parts that are slow
	s.is(`$("#details").hidden`, true)
	small := write(s.t, filepath.Join(dir, "small.txt"), "x")
	s.user.files = [][]string{{small}}
	s.click("#rows button.main")
	s.names("small.txt")
	s.is(`$$("#work .job").length`, 0)

	big := large(s.t, filepath.Join(dir, "big.bin"), 40)
	goOn, begun := s.slowly()
	s.user.files = append(s.user.files, []string{big})
	s.press("ctrl+u")
	eventually(s.t, "it has begun", begun)
	s.is(`$("#work .title span")?.textContent`, "Upload big.bin to s3://main@b/in/")
	s.until(`$("#work .bar").getAttribute("aria-valuenow") >= 60`)
	s.picture("going")
	s.click(`#work closure-btn[label="Pause"]`)
	s.is(`$("#work .numbers > span").textContent`, "paused")
	s.is(`$("#work .job").classList.contains("waiting")`, true)
	s.is(`$$("#work closure-btn").filter((b) => !b.hidden).map((b) => b.getAttribute("label")).join()`, "Go on,Give it up")
	goOn()
	s.click(`#work closure-btn[label="Go on"]`)
	s.names("big.bin", "small.txt")
	s.is(`$$("#work .job").length`, 0)
	s.has(s.srv, "b", "in/big.bin", "in/small.txt")

	// A folder, which is made with a dialog of the window, and the cursor goes to it.
	s.user.will(choose("Name", "pictures"))
	s.press("ctrl+shift+N")
	s.names("pictures/", "big.bin", "small.txt")
	s.on("pictures/")
	s.press("End")
	s.on("small.txt")
	s.user.will(choose("New name of small.txt", "tiny.txt"))
	s.press("F2")
	s.names("pictures/", "big.bin", "tiny.txt")
	s.user.folders = []string{filepath.Join(dir, "to")}
	s.press("End")
	s.on("tiny.txt")
	s.click("#tools [data-do=download]")
	eventually(s.t, "it is here", func() bool { _, err := os.Stat(filepath.Join(dir, "to", "tiny.txt")); return err == nil })
	s.settle()

	// Given up.
	s.slowly()
	s.user.files = append(s.user.files, []string{large(s.t, filepath.Join(dir, "more.bin"), 40)})
	s.press("ctrl+u")
	s.until(`$("#work .title span")`)
	s.click(`#work closure-btn[label="Give it up"]`)
	s.is(`$$("#work .job").length`, 0)
	s.names("pictures/", "big.bin", "tiny.txt")
}

func pageFailures(s *screen) {
	var refuse atomic.Bool
	refuse.Store(true)
	s.misbehave(func(r *http.Request) *s3test.Fault {
		if refuse.Load() && r.Method == "PUT" {
			return &s3test.Fault{Status: 403, Code: "AccessDenied", Message: "Access Denied."}
		}
		return nil
	})
	dir := s.t.TempDir()
	s.in("")
	s.user.files = [][]string{{write(s.t, filepath.Join(dir, "a.txt"), "a"), write(s.t, filepath.Join(dir, "b.txt"), "b")}}
	s.click("#tools [data-do=upload-files]")
	s.is(`$("#work .numbers button")?.textContent`, "2 failed: see why")
	s.is(`$("#work .title span").textContent`, "Upload 2 files to s3://main@b/")
	s.picture("failed")
	s.click("#work .numbers button")
	s.is(asks, "Upload 2 files to s3://main@b/")
	s.is(`$$("#ask li").length`, 2)
	s.is(`$("#ask li").firstChild.textContent`, "a.txt")
	s.is(`$("#ask li span").textContent.includes("AccessDenied")`, true)
	s.picture("why")
	s.press("Escape")
	s.is(asks, "")
	refuse.Store(false)
	s.click("#work .numbers button")
	s.answers("Upload 2 files to s3://main@b/", "Try again")
	s.names("a.txt", "b.txt")
	s.is(`$$("#work .job").length`, 0)

	refuse.Store(true)
	s.user.files = [][]string{{write(s.t, filepath.Join(dir, "c.txt"), "c")}}
	s.press("ctrl+u")
	s.until(`$("#work .numbers button") && !$("#work .numbers button").hidden`)
	s.click(`#work closure-btn[label="Take it off this list"]`)
	s.is(`$$("#work .job").length`, 0)
}

func pageHeld(s *screen) {
	s.put("a", "b", "c", "to/z")
	s.in("")
	s.press("ArrowDown", "ctrl+x")
	s.is(`$("#held span").textContent`, "a to move")
	s.is(row3("a")+`.cells[1].firstElementChild?.title`, "To be moved")
	s.press("Home", "Enter")
	s.is(crumb, "main > b > to")
	s.press("ctrl+v")
	s.names("a", "z")
	s.is(`$("#held").hidden`, true)
	s.press("Backspace")
	s.names("to/", "b", "c")
	s.press("ArrowDown", "Space", "Space", "ctrl+c")
	s.is(`$("#held span").textContent`, "2 objects to copy")
	s.press("Home", "Enter")
	s.names("a", "z")
	s.click("#held [data-do=paste]")
	s.names("a", "b", "c", "z")
	s.is(`$("#held span").textContent`, "2 objects to copy") // they can be pasted again
	s.press("ctrl+v")
	s.is(asks, "Already there")
	s.is(`$$("#ask input").map((i) => i.checked).join()`, "false,true,false")
	s.is(`document.activeElement.type`, "radio")
	s.picture("there")
	s.press("ArrowDown", "Enter")
	s.is(asks, "")
	s.settle()
	s.click("#held [data-do=forget-held]")
	s.is(`$("#held").hidden`, true)
	s.is(`$("#status [data-do=paste]").hasAttribute("disabled")`, true)
	s.has(s.srv, "b", "b", "c", "to/a", "to/b", "to/c", "to/z")
}

func pageDetails(s *screen) {
	s.srv.Set("b", "note.md", []byte("# Title\n"), http.Header{"Content-Type": {"text/markdown"}, "Cache-Control": {"max-age=60"}, "X-Amz-Meta-Who": {"somebody"}})
	s.srv.Set("b", "photo.svg", []byte("<svg xmlns='http://www.w3.org/2000/svg' width='10' height='10'/>"), http.Header{"Content-Type": {"image/svg+xml"}})
	s.put("dir/x")
	s.in("")
	s.is(`$("#details").hidden`, false)
	s.is(`$("#details h2").textContent`, "dir/")
	s.is(`$$("#details closure-btn").filter((b) => b.checkVisibility()).map((b) => b.textContent.trim()).join()`, "Add it up")
	s.press("ArrowDown")
	s.on("note.md")
	s.is(`$("#details [bind=exact]").textContent`, "8 bytes")
	s.is(`$("#details [bind=type]").textContent`, "text/markdown")
	s.is(`$("#details [bind-rows=headers]").textContent`, "Cache-Controlmax-age=60")
	s.is(`$("#details [bind-rows=metadata]").textContent`, "whosomebody")
	s.is(`$("#preview pre")?.textContent`, "# Title\n")
	s.is(`$("#details [bind=address]").textContent`, "s3://main@b/note.md")
	s.is(`$("#details [data-do=copy-url]").hasAttribute("disabled")`, false)
	s.click("#details [data-do=copy-link]")
	s.is(`$("#said status-msg").textContent`, "The link is copied. It works for an hour for whoever has it.")
	s.picture("object")

	// What is known of it is not asked again.
	n := len(s.srv.Requests())
	s.press("ArrowUp", "ArrowDown")
	s.is(`$("#details [bind=exact]").textContent`, "8 bytes")
	time.Sleep(300 * time.Millisecond)
	if more := len(s.srv.Requests()) - n; more > 0 {
		s.t.Errorf("%d requests for what was known", more)
	}

	s.press("ArrowDown") // an image that is also a document that could do things
	s.on("photo.svg")
	s.is(`$("#details [bind=type]").textContent`, "image/svg+xml")
	s.is("!!window.wrong", false)

	s.press("alt+Enter")
	s.is(`$("#details").hidden`, true)
	s.is(`$("#tools [data-do=details]").getAttribute("aria-pressed")`, "false")
	s.press("Enter") // an object is opened with its details
	s.is(`$("#details").hidden`, false)
	s.press("Escape", "ctrl+a")
	s.marks("dir/", "note.md", "photo.svg")
	s.is(`$("#details [data-do=copy-link]").hasAttribute("disabled")`, false)
}

func pageVersions(s *screen) {
	s.srv.Versioned = true
	s.put("a", "a", "gone", "dir/x", "z")
	s.srv.Mark("b", "gone")
	s.in("")
	s.names("dir/", "a", "z")
	s.is(`$("#deleted-label").hidden`, false)
	s.press("ArrowDown")
	s.is(`$$("#versions tbody tr").length`, 2)
	s.is(`$$("#versions tbody tr").map((r) => $$("button", r).length).join()`, "2,3")
	s.picture("two")
	s.click(`$$("#versions tbody tr")[1].querySelector("[title='Make it the last one again']")`)
	s.is(`$$("#versions tbody tr").length`, 3)
	s.click(`$$("#versions tbody tr")[2].querySelector("[title='Delete this version']")`)
	s.answers("Delete a version", "Delete")
	s.is(`$$("#versions tbody tr").length`, 2)

	s.click("#deleted")
	s.still()
	s.names("dir/", "a", "gone", "z")
	s.press("g")
	s.on("gone")
	s.is(`$("#undelete").hidden`, false)
	s.is(`$("#details [bind-show=deleted] closure-btn").checkVisibility()`, true)
	s.picture("deleted")
	s.click("#details [bind-show=deleted] closure-btn")
	s.is(row3("gone")+`.cells[1].firstElementChild?.title`, "Object")
	s.is(`$("#undelete").hidden`, true)
	s.on("gone")

	s.press("Delete")
	s.is(asks, "Delete")
	s.is(`$$("#ask label").map((l) => l.textContent).join("|")`, "Only what there is now: it can be brought back|All the versions there are: it cannot be brought back")
	s.press("ArrowDown", "Enter") // all of them
	s.is(asks, "")
	s.names("dir/", "a", "z")
}

func pageWeigh(s *screen) {
	s.put("a/1", "a/2", "b/3", "c")
	s.in("")
	s.is(`$$("#rows tbody tr").map((r) => r.cells[3].textContent).join("|")`, "||12 B")
	s.click("#details [data-do=weigh]")
	s.is(`$$("#rows tbody tr").map((r) => r.cells[3].textContent).join("|")`, "28 B||12 B")
	s.is(`$("#details [bind=objects]").textContent`, "2")
	s.press("ctrl+a", "ContextMenu")
	s.chooses("Add up what is in it")
	s.is(`$$("#rows tbody tr").map((r) => r.cells[3].textContent).join("|")`, "28 B|14 B|12 B")
	s.is(`$("#marked").textContent`, "3 marked, 54 B")
	s.is(`$$("#rows tbody tr").map((r) => r.cells[4].firstElementChild.title).join("|")`,
		"100% of what the heaviest one weighs|50% of what the heaviest one weighs|43% of what the heaviest one weighs")
	s.picture("weighed")
}

func pageStores(s *screen) {
	s.in("")
	s.is(`$$("#stores dash-nav-group").map((g) => g.getAttribute("label") + ":" + $$("dash-nav-item", g).map((e) => e.title)).join("|")`, "main:b,other|far:away")
	fold := func(n int) browser.Point {
		at, err := s.p.Find(fmt.Sprintf(`$$("#stores dash-nav-group")[%d]`, n))
		s.must(err)
		var top float64
		s.must(s.p.Eval(fmt.Sprintf(`$$("#stores dash-nav-group")[%d].getBoundingClientRect().top`, n), &top))
		return browser.Point{X: 16, Y: top + 12 + 0*at.X}
	}
	s.must(s.p.ClickAt(fold(0)))
	s.is(`$$("#stores dash-nav-item").filter((e) => e.checkVisibility()).map((e) => e.title).join()`, "away")
	s.is(crumb, "main > b")
	s.must(s.p.ClickAt(fold(0)))
	s.is(`$$("#stores dash-nav-item").filter((e) => e.checkVisibility()).map((e) => e.title).join()`, "b,other,away")
	at := fold(1)
	at.X = 60
	s.must(s.p.ClickAt(at)) // on its name, it goes there
	s.is(crumb, "far")

	s.user.will(choose("Name", "Not a name"))
	s.user.will(no)
	s.js(`setUp("add-bucket", { profile: "far" })`)
	eventually(s.t, "it asks again", func() bool { s.user.mu.Lock(); defer s.user.mu.Unlock(); return len(s.user.forms) == 0 })

	s.click("#stores dash-nav-group:nth-child(2) > closure-btn")
	s.chooses("Remove…")
	s.answers("Remove far", "Remove")
	s.is(`$$("#stores dash-nav-group").length`, 1)
	s.is("JSON.stringify(here)", `{"profile":"","bucket":"","key":""}`)
	s.is(`$("#rows h2").textContent`, "Choose a bucket")
}

// The next time, the page is where it was.
func pageMemory(s *screen) {
	s.put("dir/1", "dir/22")
	s.in("dir/")
	s.click(`$$("#rows th")[3]`)
	s.names("22", "1")
	s.press("alt+Enter")
	s.is(`$("#details").hidden`, true)
	time.Sleep(600 * time.Millisecond)
	s.p.Close()
	s.close()
	s.open()
	s.show()
	s.is(crumb, "main > b > dir")
	s.names("22", "1")
	s.is(`$("#details").hidden`, true)
}

// What is asked for while something is on its way is not lost, nor goes somewhere else.
func pageSlow(s *screen) {
	s.many(60)
	s.put("dir/x")
	s.srv.PageSize = 10
	s.misbehave(func(*http.Request) *s3test.Fault { return &s3test.Fault{Delay: 60 * time.Millisecond} })
	s.show()
	s.js(`go({ profile: "main", bucket: "b", key: "" })`)
	s.until("state.reading && amount(state.all) > 20")
	s.is(`$("#reading").hidden`, false)
	s.press("ArrowDown", "ArrowDown", "ArrowDown")
	s.still()
	var name string
	s.must(s.p.Eval(focus, &name))
	if name != "002" && name != "003" { // the folder comes the last one, and goes the first
		s.t.Errorf("the cursor is on %s", name)
	}
	s.press("Home")
	s.on("dir/")

	// One place after the other, only the last one counts.
	s.js(`go({ ...here, key: "dir/" }); go({ ...here, key: "nothing/" }); go({ ...here, key: "dir/" })`)
	s.names("x")
	s.is(`$("#details h2").textContent`, "x")
	s.js(`go({ ...here, key: "" }); go({ profile: "far", bucket: "away", key: "" })`)
	s.is(`$("#rows h2").textContent`, "This bucket is empty")
	s.is("rows.selectedRow", nil)
}

func pageErrors(s *screen) {
	s.fine = []string{"Failed to load resource"}
	s.put("a", "dir/b")
	s.in("")
	s.misbehave(func(*http.Request) *s3test.Fault {
		return &s3test.Fault{Status: 403, Code: "AccessDenied", Message: "Access Denied."}
	})
	s.press("Enter")
	s.is(`$("#rows h2")?.textContent`, "This cannot be listed")
	s.is(`$("#rows small")?.textContent.includes("AccessDenied")`, true)
	s.picture("denied")
	s.misbehave(nil)
	s.click("#rows button.main")
	s.names("b")

	// The program forgets what is open, and the page opens it again.
	s.Desk.mu.Lock()
	clear(s.Desk.views)
	s.Desk.mu.Unlock()
	s.press("F5")
	s.still()
	s.names("b")
	s.press("Space")
	s.marks("b")

	s.user.files = [][]string{{filepath.Join(s.t.TempDir(), "nothing")}}
	s.press("ctrl+u")
	s.until(`$("#said").getAttribute("type") === "danger" && !$("#said").hidden`)
}

func pageSizes(s *screen) {
	s.put("a long name, as the ones that there are in the stores of everybody, or even longer than that.txt", "b", "dir/x")
	s.srv.Set("b", "big", make([]byte, 10_000_000), nil)
	s.in("")
	for _, dark := range []bool{false, true} {
		for _, width := range []int{1600, 1200, 1000, 800, 640, 480, 360} {
			s.must(s.p.Size(width, 600, 1, dark))
			time.Sleep(250 * time.Millisecond)
			s.still()
			s.is(`[document.documentElement.scrollWidth - innerWidth, $("#list").scrollWidth - $("#list").clientWidth, $(".dg-table", rows).offsetWidth - $("#list").clientWidth].map((n) => Math.max(0, n)).join()`, "0,0,0")
			// The heads are over what they are of.
			s.is(`$$("#rows th").every((h, i) => Math.abs(h.getBoundingClientRect().left - $("#rows tbody tr").cells[i].getBoundingClientRect().left) < 1.5)`, true)
			if dark != (width == 1000) {
				s.picture(fmt.Sprint(width))
			}
		}
	}
	// Where it is narrow the stores are over the list, and go when one is chosen.
	s.is(`$("#stores").checkVisibility()`, false)
	s.click("#frame .dsh-burger")
	s.until(`$("#stores").checkVisibility()`)
	time.Sleep(300 * time.Millisecond)
	s.picture("stores")
	s.click(`$$("#stores dash-nav-item span").find((e) => e.textContent === "other")`)
	s.is(crumb, "main > other")
	s.is(`$("#stores").checkVisibility()`, false)
}

// pageLate is for a reading of the folder that was asked for before another one, and whose
// answer comes after it: what it says is older, and the cursor stays where the other one
// took it.
func pageLate(s *screen) {
	s.put("in/big.bin", "in/small.txt")
	s.in("in/")
	s.trace()
	s.names("big.bin", "small.txt")
	s.press("End")
	s.on("small.txt")
	s.js(`const real = window.fetch;
		let first = true;
		window.fetch = async (url, o) => {
			const late = first && String(url).endsWith("/api/open");
			if (late) first = false;
			const res = await real(url, o);
			if (late) {
				await new Promise((r) => setTimeout(r, 1000));
				window.lateDone = true;
			}
			return res;
		};
		openHere({ again: true });`)
	s.user.will(choose("Name", "pictures"))
	s.press("ctrl+shift+N")
	s.names("pictures/", "big.bin", "small.txt")
	s.on("pictures/")
	s.until("window.lateDone")
	s.still()
	s.names("pictures/", "big.bin", "small.txt")
	s.on("pictures/")
	if trail := s.trail(); !strings.Contains(trail, "openHere [{") || !strings.Contains(trail, "row-select") {
		s.t.Errorf("what is kept of what the page did is not all:%s", trail)
	}
}
