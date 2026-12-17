package desk

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/s3test"
)

/* ---- A page ---- */

// window is a page that has a view open.
type window struct {
	*fixture
	id    string
	state viewState
	err   string
}

func (x *fixture) window(id string) *window { return &window{fixture: x, id: id} }

// tell makes a request that answers with how the view is.
func (w *window) tell(path string, body any) int {
	w.t.Helper()
	w.state = viewState{}
	s := w.ask("POST", "/api/"+path, body, &w.state)
	w.err = w.state.Error
	return s
}

// show opens a place and waits until all of it has been read.
func (w *window) show(o opening) {
	w.t.Helper()
	o.View = w.id
	if s := w.tell("open", o); s != 200 {
		w.t.Fatalf("%+v: %d %s", o, s, w.err)
	}
	w.wait()
}

func (w *window) look() {
	w.t.Helper()
	w.state = viewState{}
	if s := w.get("view", &w.state, "view", w.id); s != 200 {
		w.t.Fatalf("%d", s)
	}
	w.err = w.state.Error
}

func (w *window) wait() {
	w.t.Helper()
	eventually(w.t, "the view is read", func() bool {
		w.look()
		return !w.state.Reading && w.state.Weighing == 0
	})
}

// list is what a table asks for.
type list struct {
	Data   []row
	Result struct {
		Total, Offset int
		Select        *int `json:"select_index"`
	}
	Error string
}

func (w *window) rows(offset, limit int, goTo string) list {
	w.t.Helper()
	form := url.Values{"view": {w.id}, "offset": {fmt.Sprint(offset)}, "limit": {fmt.Sprint(limit)}}
	if goTo != "" {
		form.Set("goto", goTo)
	}
	resp, err := http.PostForm(w.web.URL+"/api/rows", form)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	return decoded[list](w.t, resp.Body)
}

// names are the ones of the rows there are, in order.
func (w *window) names() string {
	w.t.Helper()
	return namesOf(w.rows(0, 10000, "").Data)
}

func namesOf(rows []row) string {
	var all []string
	for _, r := range rows {
		all = append(all, r.Name)
	}
	return strings.Join(all, "|")
}

// marked are the names of the ones that are marked.
func (w *window) marked() string {
	w.t.Helper()
	return namesOf(slices.DeleteFunc(w.rows(0, 10000, "").Data, func(r row) bool { return !r.Marked }))
}

func (w *window) mark(what, name, from string) {
	w.t.Helper()
	if s := w.tell("mark", marking{View: w.id, What: what, Name: name, From: from}); s != 200 {
		w.t.Errorf("%s %s: %d %s", what, name, s, w.err)
	}
}

func (w *window) arrange(a arrangement) {
	w.t.Helper()
	if s := w.tell("arrange", struct {
		View string `json:"view"`
		arrangement
	}{w.id, a}); s != 200 {
		w.t.Errorf("%+v: %d %s", a, s, w.err)
	}
}

/* ---- Tests ---- */

func TestView(t *testing.T) {
	x := fresh(t)
	x.srv.PageSize = 3
	x.put("a.txt", "b.txt", "docs/1.txt", "docs/2.txt", "docs/old/3.txt", "é ñ?.txt", "photo 10", "photo 9", "Photo 1", "z/")
	w := x.window("w")
	for _, c := range []struct {
		o    opening
		want string
	}{
		{opening{At: at("")}, "docs/|z/|a.txt|b.txt|é ñ?.txt|Photo 1|photo 9|photo 10"},
		{opening{At: at("docs/")}, "old/|1.txt|2.txt"},
		{opening{At: at("docs/"), Flat: true}, "1.txt|2.txt|old/3.txt"},
		{opening{At: at("nothing/")}, ""},
		{opening{At: at(""), Flat: true}, "a.txt|b.txt|docs/1.txt|docs/2.txt|docs/old/3.txt|é ñ?.txt|Photo 1|photo 9|photo 10"},
		{opening{At: place{Profile: "main"}}, "b|other"},
		{opening{At: at(""), arrangement: arrangement{By: "name", Down: true}}, "z/|docs/|photo 10|photo 9|Photo 1|é ñ?.txt|b.txt|a.txt"},
		{opening{At: at(""), arrangement: arrangement{Text: "E Ñ"}}, "é ñ?.txt"},
		{opening{At: at(""), arrangement: arrangement{Text: "*o*1?"}}, "photo 10"},
	} {
		w.show(c.o)
		if got := w.names(); got != c.want || w.err != "" {
			t.Errorf("%+v:\n%s %s\n%s", c.o, got, w.err, c.want)
		}
	}

	w.show(opening{At: at("")})
	if s := w.state; s.All != s.Shown || s.All.Folders != 2 || s.All.Objects != 6 || !s.All.Partly || s.Marked != (tally{}) || s.More || s.At != at("") {
		t.Errorf("%+v", s)
	}
	r := w.rows(0, 100, "").Data
	if d := r[0]; !d.Folder || d.Kind != "folder" || d.Size != "" || d.Modified != "" || d.Marked || !d.Unmarked {
		t.Errorf("%+v", d)
	}
	if o := r[2]; o.Folder || o.Class != "" || o.Kind != "text" || o.Size != "16 B" || o.Bytes != 16 || len(o.Modified) != 16 || o.Weight < 1 || o.Weight > weightBars {
		t.Errorf("%+v", o)
	}
	w.show(opening{At: place{Profile: "main"}})
	if b := w.rows(0, 100, "").Data[0]; !b.Bucket || b.Kind != "bucket" || b.Marked || b.Unmarked {
		t.Errorf("%+v", b)
	}

	if s := w.tell("open", opening{At: at("")}); s != 400 || w.err == "" { // it does not say which view
		t.Errorf("%d %s", s, w.err)
	}
	for _, c := range []struct {
		at   place
		want string
	}{{place{Profile: "main", Bucket: "nobucket"}, "NoSuchBucket"}, {place{Profile: "nobody", Bucket: "b"}, "nobody"}, {place{Profile: "nobody"}, "nobody"}} {
		if w.show(opening{At: c.at}); !strings.Contains(w.err, c.want) {
			t.Errorf("%+v: %q", c.at, w.err)
		}
	}
}

// The table asks for the rows it has room for, and for where something is.
func TestViewRows(t *testing.T) {
	x := fresh(t)
	for i := range 95 {
		x.srv.Set("b", fmt.Sprintf("file %d", i), make([]byte, i), nil)
	}
	x.srv.Set("b", "zebra", nil, nil)
	w := x.window("w")
	w.show(opening{At: at("")})
	for _, c := range []struct {
		offset, limit int
		goTo          string
		first         string
		count         int
		from, chosen  int
	}{
		{0, 10, "", "file 0", 10, 0, -1},
		{90, 10, "", "file 90", 6, 90, -1},
		{96, 10, "", "file 90", 6, 90, -1},
		{5000, 10, "", "file 90", 6, 90, -1},
		{0, 10, `{"name":"file 42"}`, "file 40", 10, 40, 2},
		{0, 10, `{"name":"gone","near":57}`, "file 50", 10, 50, 7},
		{0, 10, `{"name":"gone","near":5000}`, "file 90", 6, 90, 5},
		{0, 10, `{"near":-3}`, "file 0", 10, 0, 0},
		{0, 10, `{"begins":"ZE"}`, "file 90", 6, 90, 5},
		{0, 10, `{"begins":"FILE 3","near":31}`, "file 30", 10, 30, 1},
		{0, 10, `{"begins":"file 3","near":40}`, "file 0", 10, 0, 3}, // it goes round
		{0, 10, `{"begins":"x","near":12}`, "file 10", 10, 10, 2},
		{0, 1000, "", "file 0", 96, 0, -1},
	} {
		l := w.rows(c.offset, c.limit, c.goTo)
		chosen := -1
		if l.Result.Select != nil {
			chosen = *l.Result.Select
		}
		if len(l.Data) != c.count || l.Data[0].Name != c.first || l.Result.Offset != c.from || chosen != c.chosen || l.Result.Total != 96 {
			t.Errorf("%+v: %d from %d, %s, %d", c, len(l.Data), l.Result.Offset, l.Data[0].Name, chosen)
		}
	}
	if l := w.rows(0, 10, "{"); l.Error == "" {
		t.Errorf("%+v", l)
	}
	for id, limit := range map[string]int{"nothing": 10, "w": 0} { // the table asks before it knows anything
		if l := x.window(id).rows(0, limit, ""); l.Data == nil || len(l.Data) != 0 || l.Error != "" {
			t.Errorf("%+v", l)
		}
	}

	for _, c := range []struct {
		a    arrangement
		want string
	}{
		{arrangement{By: "size", Down: true}, "file 94|file 93"},
		{arrangement{By: "size"}, "file 0|zebra"},
		{arrangement{By: "name", Down: true}, "zebra|file 94"},
		{arrangement{By: "modified"}, "file 0|file 1"},
		{arrangement{Text: "zeb"}, "zebra"},
		{arrangement{Text: "nothing of that"}, ""},
	} {
		w.arrange(c.a)
		if got := namesOf(w.rows(0, 2, "").Data); got != c.want {
			t.Errorf("%+v: %s", c.a, got)
		}
	}
	if w.state.Shown != (tally{}) || w.state.All.Objects != 96 {
		t.Errorf("%+v", w.state)
	}
}

// What takes long is shown as it comes, and it can be left.
func TestViewReading(t *testing.T) {
	x := fresh(t)
	x.srv.PageSize = 10
	for i := range 100 {
		x.srv.Set("b", fmt.Sprintf("%03d", i), nil, nil)
	}
	step := make(chan bool)
	x.misbehave(func(r *http.Request) *s3test.Fault {
		if r.URL.Query().Get("continuation-token") != "" {
			select {
			case <-step:
			case <-r.Context().Done():
			}
		}
		return nil
	})
	w := x.window("w")
	if s := w.tell("open", opening{View: "w", At: at("")}); s != 200 || !w.state.Reading || w.state.All.Objects != 10 {
		t.Fatalf("%d %+v", s, w.state)
	}
	before := w.state.Changes
	step <- true
	eventually(t, "there are more", func() bool { w.look(); return w.state.All.Objects == 20 })
	if w.state.Changes == before || !w.state.Reading {
		t.Errorf("%+v", w.state)
	}
	// It goes somewhere else, and what was being read does not get in the way.
	if s := w.tell("open", opening{View: "w", At: at("09")}); s != 200 || w.state.Reading || w.state.All.Objects != 10 {
		t.Errorf("%d %+v", s, w.state)
	}
	if got := w.names(); got != "0|1|2|3|4|5|6|7|8|9" {
		t.Error(got)
	}
	close(step)
	w.show(opening{At: at("")})
	if w.state.All.Objects != 100 {
		t.Errorf("%+v", w.state)
	}
	if got := w.rows(90, 10, ""); got.Result.Total != 100 || namesOf(got.Data) != "090|091|092|093|094|095|096|097|098|099" {
		t.Errorf("%+v", got)
	}
}

// Read again, it goes on being what it was until there is something better.
func TestViewAgain(t *testing.T) {
	x := fresh(t)
	x.put("a", "b", "c", "d/1")
	w := x.window("w")
	w.show(opening{At: at(""), arrangement: arrangement{By: "name", Down: true}})
	w.mark("flip", "a", "")
	w.mark("flip", "c", "")
	x.ask("POST", "/api/weigh", map[string]string{"view": "w", "name": "d/"}, nil)
	w.wait()
	before := w.state.Changes
	x.put("e")
	x.srv.Mark("b", "c")
	w.show(opening{At: at(""), Again: true, arrangement: arrangement{Text: "not heard"}})
	if got := w.names(); got != "d/|e|b|a" || w.marked() != "a" || w.state.Changes <= before {
		t.Errorf("%s, marked %s, %+v", got, w.marked(), w.state)
	}
	if d := w.rows(0, 1, "").Data[0]; d.Bytes != 14 || d.Objects != 1 || d.Weighed == "" {
		t.Errorf("it forgot what it weighed: %+v", d)
	}
	x.misbehave(func(*http.Request) *s3test.Fault { return &s3test.Fault{Status: 403, Code: "AccessDenied"} })
	if w.show(opening{At: at(""), Again: true}); w.names() != "d/|e|b|a" || !strings.Contains(w.err, "AccessDenied") || w.state.Hint == "" || w.marked() != "a" {
		t.Errorf("%s, marked %s, %+v", w.names(), w.marked(), w.state)
	}
	if w.show(opening{At: at("")}); w.names() != "" || !strings.Contains(w.err, "AccessDenied") {
		t.Errorf("%s, %+v", w.names(), w.state)
	}
}

func TestViewDeleted(t *testing.T) {
	x := fresh(t)
	x.srv.Versioned = true
	x.put("a", "gone", "gone/1", "stays")
	for range 5 { // more marks than what fits in a page
		x.srv.Mark("b", "gone")
	}
	x.srv.Mark("b", "gone/1")
	x.put("stays")
	w := x.window("w")
	for _, size := range []int{1000, 2} {
		x.srv.PageSize = size
		w.show(opening{At: at(""), Deleted: true})
		var got []string
		for _, r := range w.rows(0, 100, "").Data {
			got = append(got, fmt.Sprint(r.Name, " ", r.Size, " ", r.Kind))
		}
		if want := []string{"gone/  folder", "a 12 B file", "gone 15 B deleted", "stays 16 B file"}; !slices.Equal(got, want) {
			t.Errorf("by %d: %q", size, got)
		}
		if all := w.state.All; all != (tally{Folders: 1, Objects: 3, Deleted: 1, Size: 12 + 15 + 16, Partly: true}) {
			t.Errorf("by %d: %+v", size, all)
		}
	}
	w.show(opening{At: at("")})
	if got := w.names(); got != "a|stays" {
		t.Error(got)
	}
}

func TestMarks(t *testing.T) {
	x := fresh(t)
	x.put("a1", "a2", "b1", "b2", "c/1", "d")
	w := x.window("w")
	w.show(opening{At: at("")})
	for _, c := range []struct{ what, name, from, want string }{
		{"flip", "a1", "", "a1"},
		{"flip", "b1", "", "a1|b1"},
		{"flip", "a1", "", "b1"},
		{"range", "a1", "b1", "a1|a2|b1"},
		{"range", "d", "b2", "a1|a2|b1|b2|d"},
		{"range", "d", "gone", "a1|a2|b1|b2"}, // with no beginning, it is only that one
		{"invert", "", "", "c/|d"},
		{"none", "", "", ""},
		{"all", "", "", "c/|a1|a2|b1|b2|d"},
	} {
		if w.mark(c.what, c.name, c.from); w.marked() != c.want {
			t.Errorf("%+v: %s", c, w.marked())
		}
	}
	if m := w.state.Marked; m != (tally{Folders: 1, Objects: 5, Size: 4*int64(len("content of a1")) + int64(len("content of d")), Partly: true}) {
		t.Errorf("%+v", m)
	}

	// A range that becomes shorter leaves out what it had.
	w.mark("none", "", "")
	for _, c := range []struct{ name, was, want string }{
		{"b1", "", "a1|a2|b1"},
		{"b2", "b1", "a1|a2|b1|b2"},
		{"a2", "b2", "a1|a2"},
	} {
		if s := w.tell("mark", marking{View: w.id, What: "range", From: "a1", Name: c.name, Was: c.was}); s != 200 || w.marked() != c.want {
			t.Errorf("%+v: %d %s", c, s, w.marked())
		}
	}

	// With a filter, only what is seen; and what is not goes on being marked.
	w.mark("none", "", "")
	w.mark("flip", "d", "")
	w.arrange(arrangement{Text: "a"})
	w.mark("all", "", "")
	if w.state.Marked.Objects != 3 || w.state.Shown.Objects != 2 {
		t.Errorf("%+v", w.state)
	}
	w.arrange(arrangement{By: "name", Down: true, Text: "a"})
	v, _ := x.view("w")
	var got []string
	chosen, err := v.chosen("")
	for _, i := range chosen {
		got = append(got, i.Name)
	}
	if strings.Join(got, "|") != "a2|a1|d" || err != nil {
		t.Errorf("%q %v", got, err)
	}
	if one, err := v.chosen("c/"); err != nil || len(one) != 1 || one[0].Name != "c/" {
		t.Errorf("%+v %v", one, err)
	}
	if _, err := v.chosen("nope"); err == nil {
		t.Error("there is no such thing")
	}

	for _, m := range []marking{{View: "w", What: "flip", Name: "nope"}, {View: "w", What: "dance"}, {View: "nope", What: "all"}} {
		if s := w.tell("mark", m); s != 400 || w.err == "" {
			t.Errorf("%+v: %d %s", m, s, w.err)
		}
	}
	w.show(opening{At: place{Profile: "main"}})
	if s := w.tell("mark", marking{View: "w", What: "all"}); s != 400 {
		t.Errorf("buckets are marked: %d", s)
	}
}

func TestPick(t *testing.T) {
	x := fresh(t)
	x.put("a", "b", "to/x")
	w, other := x.window("w"), x.window("other")
	w.show(opening{At: at("")})
	other.show(opening{At: at("to/")})
	kinds := func(w *window) string {
		var all []string
		for _, r := range w.rows(0, 100, "").Data {
			all = append(all, r.Kind)
		}
		return strings.Join(all, " ")
	}
	if s := w.tell("pick", picking{request{View: "w", Name: "a"}, "copy"}); s != 200 || w.state.Held == nil || *w.state.Held != (hold{"a", false}) || kinds(w) != "folder file file" {
		t.Errorf("%d %+v %s", s, w.state, kinds(w))
	}
	w.mark("all", "", "")
	w.mark("flip", "to/", "")
	if s := w.tell("pick", picking{request{View: "w"}, "cut"}); s != 200 || *w.state.Held != (hold{"2 objects", true}) || kinds(w) != "folder cut cut" {
		t.Errorf("%d %+v %s", s, w.state, kinds(w))
	}
	if other.look(); other.state.Held == nil || kinds(other) != "file" {
		t.Errorf("%+v %s", other.state, kinds(other))
	}
	x.did("paste", request{View: "other"})
	x.has(x.srv, "b", "to/a", "to/b", "to/x")
	if other.look(); other.state.Held != nil { // it is not where it was any more
		t.Errorf("%+v", other.state)
	}
	if _, err := x.do("paste", request{View: "other"}); !strings.Contains(err, "nothing to paste") {
		t.Error(err)
	}
	other.show(opening{At: at("to/"), Again: true})
	other.tell("pick", picking{request{View: "other", Name: "x"}, "cut"})
	if s := other.tell("pick", picking{request{View: "other"}, "none"}); s != 200 || other.state.Held != nil || kinds(other) != "file file file" {
		t.Errorf("%d %+v", s, other.state)
	}
	if s := other.tell("pick", picking{request{View: "other"}, "copy"}); s != 400 {
		t.Errorf("there is nothing marked, and it is copied: %d", s)
	}
}

func TestWeigh(t *testing.T) {
	x := fresh(t)
	x.srv.PageSize = 2
	for i := range 23 {
		x.srv.Set("b", fmt.Sprintf("f/%02d", i), make([]byte, 10), nil)
	}
	x.srv.Set("b", "big/", nil, nil) // it only keeps the folder
	x.srv.Set("b", "big/1", make([]byte, 1000), nil)
	x.srv.Set("b", "small/1", make([]byte, 1), nil)
	x.put("g")
	w := x.window("w")
	w.show(opening{At: at("")})
	weighed := func() string {
		var all []string
		for _, r := range w.rows(0, 100, "").Data {
			if r.Folder {
				all = append(all, fmt.Sprint(r.Name, r.Objects, ":", r.Bytes))
			}
		}
		return strings.Join(all, " ")
	}
	order := func(name string, stop bool) {
		t.Helper()
		if s := w.tell("weigh", map[string]any{"view": "w", "name": name, "stop": stop}); s != 200 {
			t.Errorf("%d %s", s, w.err)
		}
	}
	order("f/", false)
	if w.wait(); weighed() != "big/0:0 f/23:230 small/0:0" || w.state.Weighed != 23 {
		t.Errorf("%s, %+v", weighed(), w.state)
	}
	w.mark("flip", "small/", "")
	order("", false)
	if w.wait(); weighed() != "big/0:0 f/23:230 small/1:1" || !w.state.All.Partly || w.state.Marked != (tally{Folders: 1, Size: 1}) {
		t.Errorf("%s, %+v", weighed(), w.state)
	}
	w.mark("none", "", "")
	order("", false)
	if w.wait(); weighed() != "big/1:1000 f/23:230 small/1:1" || w.state.All.Partly || w.state.All.Size != 1231+12 {
		t.Errorf("%s, %+v", weighed(), w.state)
	}
	w.arrange(arrangement{By: "size", Down: true})
	if r := w.rows(0, 3, "").Data; namesOf(r) != "big/|f/|small/" || r[0].Weight != weightBars || r[1].Weight != 9 || r[2].Weight != 1 {
		t.Errorf("%+v", r)
	}

	// It can be stopped, and begun again.
	go_ := make(chan bool)
	x.misbehave(func(r *http.Request) *s3test.Fault {
		select {
		case <-go_:
		case <-r.Context().Done():
		}
		return nil
	})
	order("", false)
	if w.state.Weighing != 3 {
		t.Errorf("%+v", w.state)
	}
	order("", true)
	order("f/", false)
	close(go_)
	if w.wait(); weighed() != "big/1:1000 f/23:230 small/1:1" || w.state.WeighError != "" || w.state.Weighed != 23 {
		t.Errorf("%s %+v", weighed(), w.state)
	}
	x.misbehave(func(*http.Request) *s3test.Fault { return &s3test.Fault{Status: 403, Code: "AccessDenied"} })
	order("f/", false)
	if w.wait(); w.state.WeighError == "" || weighed() != "big/1:1000 f/23:230 small/1:1" {
		t.Errorf("%+v", w.state)
	}
	x.misbehave(nil)
	w.show(opening{At: place{Profile: "main"}})
	order("", false)
	if w.wait(); weighed() != "b26:1243 other0:0" || w.rows(0, 1, "").Data[0].Modified == "" {
		t.Errorf("the buckets: %s %+v", weighed(), w.rows(0, 1, "").Data)
	}
}

// The page asks what is a yes or a no; the rest goes to a dialog of the window.
func TestTalk(t *testing.T) {
	x := fresh(t)
	x.put("a", "b")
	w := x.window("w")
	w.show(opening{At: at("")})
	var out struct {
		result
		Error string
	}
	ask := func(path string, body any) int {
		t.Helper()
		out.result, out.Error = result{}, ""
		return x.ask("POST", "/api/"+path, body, &out)
	}
	if s := ask("do/delete", request{View: "w", Name: "a"}); s != 200 || out.Ask == nil || out.Done {
		t.Fatalf("%d %+v", s, out)
	}
	q := *out.Ask
	if q.Title != "Delete" || q.Accept != "Delete" || len(q.Said) != 2 || !strings.Contains(q.Said[0].Text, "a") || len(q.Choices) != 0 || q.Talk == "" {
		t.Errorf("%+v", q)
	}
	if s := ask("reply", reply{Talk: "another", Yes: true}); s != 400 || out.Error == "" {
		t.Errorf("%d %+v", s, out)
	}
	if s := ask("reply", reply{Talk: q.Talk}); s != 200 || out.Done || out.Ask != nil {
		t.Errorf("%d %+v", s, out)
	}
	if s := ask("reply", reply{Talk: q.Talk, Yes: true}); s != 400 { // it is over
		t.Errorf("%d %+v", s, out)
	}
	x.has(x.srv, "b", "a", "b")

	x.user.will(yes)
	x.did("delete", request{View: "w", Name: "a"})
	x.has(x.srv, "b", "b")
	x.user.will(choose("New name of b", "c"))
	x.did("rename", request{View: "w", Name: "b"})
	if !slices.Equal(x.user.inPage, []string{"Delete"}) || !slices.Equal(x.user.asked, []string{"Delete", "Rename"}) {
		t.Errorf("in the page %q, of %q", x.user.inPage, x.user.asked)
	}

	// Nobody answers, and the program can be closed all the same.
	ask("do/delete", request{At: at(""), Items: items("c")})
	if out.Ask == nil {
		t.Errorf("%+v", out)
	}
	closed := make(chan bool)
	go func() { x.close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(20 * time.Second):
		t.Fatal("it does not close")
	}
}

// The pages that are gone do not stay for ever.
func TestManyViews(t *testing.T) {
	x := fresh(t)
	x.put("a")
	for i := range maxViews + 5 {
		x.window(fmt.Sprint(i)).show(opening{At: at("")})
		x.window("0").look() // this one is used
	}
	if n := len(x.views); n != maxViews {
		t.Errorf("%d", n)
	}
	if got := x.window("0").names(); got != "a" {
		t.Error(got)
	}
	if s := x.get("view", nil, "view", "1"); s != 400 {
		t.Errorf("%d", s)
	}
}

// What a page asks for in one place is not done in another one, whatever the order in which
// its requests come.
func TestTurns(t *testing.T) {
	x := fresh(t)
	x.put("a", "dir/b")
	x.srv.Set("other", "o", []byte("x"), nil)
	one, two, three := x.window("p.1"), x.window("p.2"), x.window("p.3")
	three.show(opening{At: at("")})

	// One that was asked for before comes late: it is not opened, and nothing is closed.
	if s := two.tell("open", opening{View: two.id, At: place{Profile: "main", Bucket: "other"}}); s != 200 || two.state.At != (place{}) {
		t.Errorf("%d %+v", s, two.state)
	}
	if got := three.names(); got != "dir/|a" {
		t.Error(got)
	}
	// What is asked for where it is not open any more is not done.
	if s := two.tell("mark", marking{View: two.id, What: "all"}); s != 400 || !strings.Contains(two.err, "nothing is open there") {
		t.Errorf("%d %s", s, two.err)
	}
	if s := x.get("view", nil, "view", two.id); s != 400 {
		t.Errorf("%d", s)
	}
	if s := x.get("view", nil, "view", "p"); s != 200 { // without a turn, it is what is open
		t.Errorf("%d", s)
	}

	// Going nowhere closes what is open, but not if it was asked for before that.
	if s := one.tell("open", opening{View: one.id}); s != 200 {
		t.Errorf("%d %s", s, one.err)
	}
	if got := three.names(); got != "dir/|a" {
		t.Error(got)
	}
	four := x.window("p.4")
	if s := four.tell("open", opening{View: four.id}); s != 200 {
		t.Errorf("%d %s", s, four.err)
	}
	if s := x.get("view", nil, "view", three.id); s != 400 {
		t.Errorf("%d", s)
	}
}

func TestNames(t *testing.T) {
	inOrder := []string{"", " a", "1", "01b", "2", "9", "10", "10 a", "100", "A", "á b", "a c", "a1b", "a1b1", "a1b2", "a1b10", "a2", "Éa", "eb", "ñ", "o", "Z", "漢", "\xff"}
	for i := range inOrder {
		for j := i + 1; j < len(inOrder); j++ {
			if a, b := sortKey(inOrder[i]), sortKey(inOrder[j]); a > b {
				t.Errorf("%q does not go before %q: %q, %q", inOrder[i], inOrder[j], a, b)
			}
		}
	}
	if sortKey(strings.Repeat("9", 70000)) < sortKey("1"+strings.Repeat("0", 65536)) {
		t.Error("numbers that are too long")
	}
	for s, want := range map[string]string{"ÁÉÍÓÚÑÇ": "aeiounc", "Ångström × ß": "angstrom × s", "e\u0301": "e", "ЖΩ": "жω", "plain": "plain", "\xff\x41": "\uFFFDa"} {
		if got := fold(s); got != want {
			t.Errorf("%q: %q", s, got)
		}
	}
	for _, c := range []struct {
		text, name string
		want       bool
	}{
		{"", "x", true}, {"BC", "abcd", true}, {"bd", "abcd", false}, {"eñe", "ENE.txt", true},
		{"*.txt", "a.txt", true}, {"*.txt", "a.txt.gz", false}, {"a*", "abc/", true}, {"*c", "abc/", true}, {"?", "ñ", true}, {"??", "ñ", false},
		{"*", "", true}, {"a?c", "abc", true}, {"a?c", "ac", false}, {"*a*b*c*", "xxaxxbxxcxx", true}, {"*a*b*c", "abcbc", true}, {"*a*b*c", "abcb", false},
		{"a**b", "ab", true}, {"?*", "", false}, {" b* ", "bb", true},
	} {
		if got := matcher(c.text)(c.name); got != c.want {
			t.Errorf("%q in %q: %v", c.text, c.name, got)
		}
	}
	for name, want := range map[string]string{"a.JPG": "picture", "x.tar.gz": "pack", "movie.mkv": "film", "a.flac": "sound", "main.go": "text", "README": "file", ".zip": "pack", "a.b/c": "file"} {
		if got := kindOf(name); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestPreviewOf(t *testing.T) {
	x := fresh(t)
	for _, c := range []struct{ key, kind, want string }{
		{"a", "text/plain", "text"}, {"a", "application/json; charset=utf-8", "text"}, {"a", "application/geo+json", "text"}, {"a", "image/svg+xml", "picture"},
		{"a.png", "image/png", "picture"}, {"a.psd", "image/vnd.adobe.photoshop", ""}, {"a.pdf", "application/pdf", ""}, {"a.zip", "application/zip", ""},
		{"notes.MD", "binary/octet-stream", "text"}, {"a.exe", "application/octet-stream", ""}, {"a.xhtml", "application/xhtml+xml", "text"},
	} {
		x.srv.Set("b", c.key, []byte("x"), http.Header{"Content-Type": {c.kind}})
		var d details
		if x.get("details", &d, "profile", "main", "bucket", "b", "key", c.key); d.Preview != c.want {
			t.Errorf("%s, %s: %q", c.key, c.kind, d.Preview)
		}
	}
	x.srv.Set("b", "packed", []byte("x"), http.Header{"Content-Type": {"text/plain"}, "Content-Encoding": {"gzip"}})
	var d details
	if x.get("details", &d, "profile", "main", "bucket", "b", "key", "packed"); d.Preview != "" {
		t.Errorf("%q", d.Preview)
	}

	// A letter that is cut at the end of what is shown is left out.
	x.srv.Set("b", "cut", []byte(strings.Repeat("a", maxText-1)+"ñandú"), http.Header{"Content-Type": {"text/plain"}})
	resp, err := http.Get(x.web.URL + "/api/content?profile=main&bucket=b&key=cut")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); len(body) != maxText-1 {
		t.Errorf("%d: %q", len(body), body[len(body)-3:])
	}
}
