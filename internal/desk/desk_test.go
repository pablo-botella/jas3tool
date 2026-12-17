package desk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/profiles"
	"github.com/pablo-botella/jas3tool/queue"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/s3test"
)

/* ---- A user that answers ---- */

// form is what a user sees of one.
type form struct {
	t      *testing.T
	title  string
	accept string
	fields []Field
}

// says tells whether something is written in the form.
func (f form) says(what string) bool {
	for _, field := range f.fields {
		if strings.Contains(field.Label, what) || strings.Contains(field.Text, what) {
			return true
		}
	}
	return false
}

func (f form) field(label string) Field {
	for _, field := range f.fields {
		if field.Label == label && field.Value != nil {
			return field
		}
	}
	f.t.Errorf("%q does not ask for %q", f.title, label)
	return Field{Value: new(string)}
}

func (f form) get(label string) string { return *f.field(label).Value.(*string) }

func (f form) set(label, value string) {
	field := f.field(label)
	if len(field.Choices) > 0 && !slices.Contains(field.Choices, value) {
		f.t.Errorf("%q is not one of the choices of %q: %q", value, label, field.Choices)
	}
	*field.Value.(*string) = value
}

// user answers what is asked, in order.
type user struct {
	t       *testing.T
	mu      sync.Mutex
	files   [][]string
	folders []string
	forms   []func(form) bool
	asked   []string // the titles of all
	inPage  []string // and of the ones that the page asks itself
}

func next[T any](u *user, title string, from *[]T) (out T) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.asked = append(u.asked, title)
	if len(*from) == 0 {
		u.t.Errorf("nobody expected %q", title)
		return out
	}
	out, *from = (*from)[0], (*from)[1:]
	return out
}

func (u *user) Files(title string) []string { return next(u, title, &u.files) }
func (u *user) Folder(title string) string  { return next(u, title, &u.folders) }
func (u *user) Form(title, accept string, fields ...Field) bool {
	do := next(u, title, &u.forms)
	return do != nil && do(form{u.t, title, accept, fields})
}

// will says what the user is going to do with the next form.
func (u *user) will(do func(form) bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.forms = append(u.forms, do)
}

func yes(form) bool { return true }
func no(form) bool  { return false }

// choose answers a form that asks for one thing.
func choose(label, value string) func(form) bool {
	return func(f form) bool { f.set(label, value); return true }
}

/* ---- The desk ---- */

type fixture struct {
	*Desk
	t    *testing.T
	user *user
	srv  *s3test.Server // the store "main", with the bucket "b"
	far  *s3test.Server // the store "far", with the bucket "away"
	web  *httptest.Server
	log  *safeBuffer
	opt  Options
	down atomic.Bool // the store main does not answer
	// fault is how the store main misbehaves besides: see misbehave.
	fault atomic.Pointer[func(*http.Request) *s3test.Fault]
}

// misbehave changes how the store main misbehaves, nil for not at all. The store can be
// answering at that moment.
func (x *fixture) misbehave(f func(*http.Request) *s3test.Fault) {
	if f == nil {
		x.fault.Store(nil)
	} else {
		x.fault.Store(&f)
	}
}

// decoded reads a value in JSON.
func decoded[T any](t *testing.T, r io.Reader) (v T) {
	t.Helper()
	if err := json.NewDecoder(r).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *safeBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

func profileOf(srv *s3test.Server) profiles.Profile {
	return profiles.Profile{Endpoint: srv.URL, Region: srv.Region, PathStyle: true, AccessKey: srv.AccessKey, SecretKey: srv.SecretKey}
}

func fresh(t *testing.T) *fixture {
	t.Helper()
	x := &fixture{t: t, user: &user{t: t}, srv: s3test.New("b", "other"), far: s3test.New("away"), log: &safeBuffer{}}
	t.Cleanup(x.srv.Close)
	t.Cleanup(x.far.Close)
	x.srv.Misbehave(func(r *http.Request) *s3test.Fault {
		if x.down.Load() {
			return &s3test.Fault{Hang: true}
		}
		if f := x.fault.Load(); f != nil {
			return (*f)(r)
		}
		return nil
	})
	dir := t.TempDir()
	f := profiles.New(filepath.Join(dir, "credentials.json"))
	f.Set("main", profileOf(x.srv))
	f.Set("far", profileOf(x.far))
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	x.opt = Options{Credentials: f.Path(), Folder: filepath.Join(dir, "state"), Ask: x.user, Log: func(string) io.Writer { return x.log }}
	x.open()
	t.Cleanup(x.close)
	return x
}

func (x *fixture) open() {
	x.t.Helper()
	d, err := Open(x.opt)
	if err != nil {
		x.t.Fatal(err)
	}
	x.Desk = d
	x.web = httptest.NewServer(d.Handler())
}

func (x *fixture) close() {
	if x.web != nil {
		x.web.Close()
		x.web = nil
		if err := x.Desk.Close(); err != nil {
			x.t.Error(err)
		}
	}
	if len(x.user.forms)+len(x.user.files)+len(x.user.folders) > 0 && !x.t.Failed() {
		x.t.Errorf("there were questions left to be asked; the ones asked were %q", x.user.asked)
	}
}

// ask makes a request and returns its status.
func (x *fixture) ask(method, path string, body, into any) int {
	x.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, x.web.URL+path, bytes.NewReader(raw))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if into != nil {
		if err := json.Unmarshal(data, into); err != nil {
			x.t.Fatalf("%s: %v in %s", path, err, data)
		}
	}
	return resp.StatusCode
}

func (x *fixture) get(path string, into any, q ...string) int {
	x.t.Helper()
	v := url.Values{}
	for i := 0; i < len(q); i += 2 {
		v.Set(q[i], q[i+1])
	}
	return x.ask("GET", "/api/"+path+"?"+v.Encode(), nil, into)
}

// do asks for something to be done in a folder of the bucket b. It returns the error.
func (x *fixture) do(what string, r request) (result, string) {
	x.t.Helper()
	if r.At == (place{}) {
		r.At = at("")
	}
	var out struct {
		result
		Error string
	}
	status := x.ask("POST", "/api/do/"+what, r, &out)
	for out.Ask != nil { // the page asks, and goes on with the answer
		q := *out.Ask
		out.result = result{}
		status = x.ask("POST", "/api/reply", x.answer(q), &out)
	}
	if (status == 200) != (out.Error == "") {
		x.t.Errorf("%s: %d, %q", what, status, out.Error)
	}
	return out.result, out.Error
}

// answer is what the user says to what the page asks, as if it were one more form.
func (x *fixture) answer(q question) reply {
	var fields []Field
	for _, s := range q.Said {
		if s.Name == "" {
			fields = append(fields, note(s.Text))
		} else {
			fields = append(fields, toRead(s.Name, s.Text, 1))
		}
	}
	choice := q.Choice
	if len(q.Choices) > 0 {
		fields = append(fields, input(q.About, &choice, q.Choices...))
	}
	x.user.mu.Lock()
	x.user.inPage = append(x.user.inPage, q.Title)
	x.user.mu.Unlock()
	yes := x.user.Form(q.Title, q.Accept, fields...)
	return reply{Talk: q.Talk, Yes: yes, Choice: choice}
}

// did is do for what has to go well, and then waits for it to be finished.
func (x *fixture) did(what string, r request) {
	x.t.Helper()
	if res, err := x.do(what, r); err != "" || !res.Done {
		x.t.Fatalf("%s: %+v, %s", what, res, err)
	}
	x.settle()
}

func at(key string) place { return place{Profile: "main", Bucket: "b", Key: key} }

func items(names ...string) []item {
	out := make([]item, len(names))
	for i, name := range names {
		out[i].Name = name
	}
	return out
}

func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for range 2000 {
		if is() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("it never came to be that %s", what)
}

// settle waits until there is nothing left to do.
func (x *fixture) settle() {
	x.t.Helper()
	eventually(x.t, "it ends", func() bool {
		for _, l := range x.lines {
			for _, b := range l.Batches() {
				if !b.Finished() {
					return false
				}
			}
		}
		return true
	})
}

// last is how the last batch of a queue went.
func (x *fixture) last(l *line) string {
	b := l.Batches()
	return outcome(b[len(b)-1])
}

func (x *fixture) has(srv *s3test.Server, bucket string, want ...string) {
	x.t.Helper()
	if got := srv.Keys(bucket); !slices.Equal(got, want) {
		x.t.Errorf("in %s there is %q\nand there should be %q\n%s", bucket, got, want, x.log)
	}
}

func (x *fixture) put(keys ...string) {
	for _, key := range keys {
		x.srv.Set("b", key, []byte("content of "+key), http.Header{"Content-Type": {"text/plain"}})
	}
}

func write(t *testing.T, path, data string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o666); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	return string(raw)
}

/* ---- Tests ---- */

func TestOpenTwice(t *testing.T) {
	x := fresh(t)
	if _, err := Open(x.opt); !errors.Is(err, ErrOpen) && runtime.GOOS != "plan9" {
		t.Errorf("%v", err)
	}
	x.close()
	x.open()
	x.close()
	odd := x.opt
	odd.Folder = filepath.Join(t.TempDir(), "100% ñ#1 & más;_pragma=x")
	if runtime.GOOS != "windows" {
		odd.Folder += "?mode=ro"
	}
	for range 2 {
		d, err := Open(odd)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.remember("x", 5); err != nil {
			t.Error(err)
		}
		d.Close()
	}
	if _, err := os.Stat(filepath.Join(odd.Folder, "work.db")); err != nil {
		t.Error(err)
	}
}

func TestStores(t *testing.T) {
	x := fresh(t)
	var out struct {
		File   string
		Stores []store
		Error  string
	}
	if s := x.get("stores", &out); s != 200 || len(out.Stores) != 2 || out.Stores[0].Name != "main" || out.Stores[0].Endpoint != x.srv.URL || out.Stores[0].Public || out.File != x.opt.Credentials {
		t.Errorf("%d %+v", s, out)
	}

	// Somebody writes in the file.
	f, err := profiles.Load(x.opt.Credentials)
	if err != nil {
		t.Fatal(err)
	}
	f.Set("env", profiles.Profile{Endpoint: "https://s3.example.com", Region: "r", AccessKeyEnv: "JAS3TOOL_NOT_THERE", SecretKeyEnv: "JAS3TOOL_NOT_THERE"})
	f.Set("open", profiles.Profile{Endpoint: "https://s3.example.com"})
	f.Remove("far")
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	x.get("stores", &out)
	if len(out.Stores) != 3 || !strings.Contains(out.Stores[1].Error, "JAS3TOOL_NOT_THERE") || !out.Stores[2].Public {
		t.Errorf("%+v", out)
	}
	if s := x.get("details", &out, "profile", "far", "bucket", "away", "key", "x"); s == 200 || !strings.Contains(out.Error, "far") {
		t.Errorf("%d %+v", s, out)
	}

	write(t, x.opt.Credentials, `{"main": {"endpoin": "x"}}`)
	if s := x.get("stores", &out); s == 200 || !strings.Contains(out.Error, "endpoin") {
		t.Errorf("%d %+v", s, out)
	}
	os.Remove(x.opt.Credentials)
	out.Stores = nil
	if s := x.get("stores", &out); s != 200 || len(out.Stores) != 0 {
		t.Errorf("%d %+v", s, out)
	}
}

func TestBuckets(t *testing.T) {
	x := fresh(t)
	var out struct {
		Buckets []bucket
		Error   string
	}
	names := func(profile string) string {
		out.Buckets = nil
		x.get("buckets", &out, "profile", profile)
		var all []string
		for _, b := range out.Buckets {
			all = append(all, fmt.Sprint(b.Name, " ", b.Added))
		}
		return strings.Join(all, ", ")
	}
	if got := names("main"); got != "b false, other false" || out.Error != "" {
		t.Errorf("%s, %s", got, out.Error)
	}
	// One that the store does not tell, after a name that cannot be.
	x.user.will(choose("Name", "Not A Bucket"))
	x.user.will(func(f form) bool {
		if !f.says("not the name of a bucket") {
			t.Error("it does not say what is wrong")
		}
		f.set("Name", " added ")
		return true
	})
	if res, err := x.do("add-bucket", request{At: place{Profile: "main"}}); err != "" || res.Name != "added" {
		t.Errorf("%+v %s", res, err)
	}
	if got := names("main"); got != "added true, b false, other false" {
		t.Error(got)
	}
	x.close() // it is remembered
	x.open()
	x.down.Store(true)
	if got := names("main"); got != "added true" || out.Error == "" {
		t.Errorf("without the store: %s, %q", got, out.Error)
	}
	x.down.Store(false)
	x.do("remove-bucket", request{At: place{Profile: "main", Bucket: "added"}})
	if got := names("main"); got != "b false, other false" {
		t.Error(got)
	}
	out.Error = ""
	if names("nobody"); !strings.Contains(out.Error, "nobody") {
		t.Errorf("%+v", out)
	}
}

func TestDetails(t *testing.T) {
	x := fresh(t)
	x.srv.Versioned = true
	x.srv.Set("b", "docs/a.txt", []byte("first"), nil)
	x.srv.Set("b", "docs/a.txt", []byte("hello world"), http.Header{"Content-Type": {"text/plain"}, "Cache-Control": {"max-age=5"}, "X-Amz-Meta-Who": {"me"}})
	q := []string{"profile", "main", "bucket", "b", "key", "docs/a.txt"}
	var d details
	if s := x.get("details", &d, q...); s != 200 || d.Address != "s3://main@b/docs/a.txt" || d.Exact != "11 bytes" || d.MD5 != "5eb63bbbe01eeed093cb22bb8f5acdc3" ||
		d.Type != "text/plain" || !slices.Equal(d.Headers, []pair{{"Cache-Control", "max-age=5"}}) || !slices.Equal(d.Metadata, []pair{{"who", "me"}}) ||
		d.URL != x.srv.URL+"/b/docs/a.txt" || d.Version == "" || d.Preview != "text" || d.Part || len(d.Changed) != len(toSeconds) {
		t.Errorf("%d %+v", s, d)
	}
	var keeps struct{ Keeps string }
	if x.get("keeps", &keeps, q...); keeps.Keeps != "Enabled" {
		t.Errorf("%+v", keeps)
	}
	var v struct {
		Versions []version
		Several  bool
		More     bool `json:"moreVersions"`
	}
	if x.get("versions", &v, q...); !v.Several || v.More || len(v.Versions) != 2 || v.Versions[0].Old || !v.Versions[1].Old || !v.Versions[1].Has || v.Versions[1].Bytes != 5 || v.Versions[1].Size != "5 B" || v.Versions[0].ID != d.Version {
		t.Errorf("%+v", v)
	}
	var none details
	if s := x.get("details", &none, "profile", "main", "bucket", "b", "key", "docs/none"); s != 200 || !none.Gone || none.Address != "s3://main@b/docs/none" {
		t.Errorf("%d %+v", s, none)
	}
	if s := x.get("details", &d, append(q, "version", v.Versions[1].ID)...); s != 200 || d.Exact != "5 bytes" {
		t.Errorf("the old one: %d %+v", s, d)
	}
	var out struct{ Error, URL string }
	if s := x.get("details", &out, "profile", "main", "bucket", "nobucket", "key", "a"); s != 200 { // it is not there either
		t.Errorf("%d %+v", s, out)
	}
	if s := x.get("details", &out, "profile", "nobody", "bucket", "b", "key", "a"); s == 200 || !strings.Contains(out.Error, "nobody") { // that is not an answer
		t.Errorf("%d %+v", s, out)
	}

	// A link works with no keys.
	for _, save := range []string{"", "1"} {
		x.get("link", &out, append(q, "seconds", "60", "save", save)...)
		resp, err := http.Get(out.URL)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "hello world" || strings.Contains(resp.Header.Get("Content-Disposition"), `a.txt`) != (save != "") {
			t.Errorf("%s: %s, %v", out.URL, body, resp.Header)
		}
	}
	if s := x.get("link", &out, append(q, "seconds", "x")...); s != 400 {
		t.Errorf("%d", s)
	}
}

// What an object has is shown, but it is never a part of the program.
func TestContent(t *testing.T) {
	x := fresh(t)
	set := func(key, kind string, data []byte) {
		x.srv.Set("b", key, data, http.Header{"Content-Type": {kind}})
	}
	set("page.html", "text/html", []byte("<script>alert(1)</script>"))
	set("pic.png", "image/png; x=y", []byte("\x89PNG"))
	set("long.txt", "text/plain", bytes.Repeat([]byte("x"), maxText+100))
	set("empty", "text/plain", nil)
	get := func(key, as string) (int, http.Header, string) {
		resp, err := http.Get(x.web.URL + "/api/content?profile=main&bucket=b&key=" + key + "&as=" + as)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(body)
	}
	for _, c := range []struct {
		key, as string
		status  int
		kind    string
		size    int
	}{
		{"page.html", "", 200, "text/plain; charset=utf-8", 25},
		{"page.html", "picture", 400, "application/json; charset=utf-8", -1},
		{"pic.png", "picture", 200, "image/png", 4},
		{"pic.png", "", 200, "text/plain; charset=utf-8", 4},
		{"long.txt", "", 200, "text/plain; charset=utf-8", maxText},
		{"nope", "", 404, "application/json; charset=utf-8", -1},
	} {
		status, h, body := get(c.key, c.as)
		if status != c.status || h.Get("Content-Type") != c.kind || c.size >= 0 && len(body) != c.size {
			t.Errorf("%+v: %d %v, %d bytes", c, status, h, len(body))
		}
		if status == 200 && (h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox")) {
			t.Errorf("%+v: %v", c, h)
		}
	}
	if status, _, _ := get("empty", ""); status != 200 {
		t.Errorf("%d", status)
	}
}

func TestPageFiles(t *testing.T) {
	x := fresh(t)
	for path, kind := range map[string]string{"/": "text/html; charset=utf-8", "/index.html": "text/html; charset=utf-8", "/app.js": "text/javascript; charset=utf-8", "/style.css": "text/css; charset=utf-8",
		"/icons.ttf": "font/ttf", "/closure-ui/closure-ui.min.js": "text/javascript; charset=utf-8", "/closure-ui/LICENSE": "text/plain; charset=utf-8"} {
		resp, err := http.Get(x.web.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != kind || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
			t.Errorf("%s: %d %v", path, resp.StatusCode, resp.Header)
		}
	}
	for _, path := range []string{"/nope", "/../desk.go", "/page/index.html"} {
		if s := x.ask("GET", path, nil, nil); s != 404 {
			t.Errorf("%s: %d", path, s)
		}
	}
}

func TestUpload(t *testing.T) {
	x := fresh(t)
	dir := t.TempDir()
	one, two := write(t, filepath.Join(dir, "one.txt"), "one"), write(t, filepath.Join(dir, "two.html"), "<p>two")
	x.user.files = [][]string{{one, two}, {}, {one}, {one, filepath.Join(dir, "sub", "one.txt")}}
	x.did("upload-files", request{At: at("in/")})
	x.has(x.srv, "b", "in/one.txt", "in/two.html")
	if o := x.srv.Get("b", "in/two.html"); string(o.Data) != "<p>two" || !strings.HasPrefix(o.Header.Get("Content-Type"), "text/html") {
		t.Errorf("%+v", o)
	}
	if got := x.last(x.uploads); got != "2 done, 9 B" {
		t.Error(got)
	}
	// The user thinks better of it.
	if res, err := x.do("upload-files", request{At: at("in/")}); res.Done || err != "" {
		t.Errorf("%+v %s", res, err)
	}
	// It is there, and the user says no.
	x.user.will(func(f form) bool {
		if f.accept != "Upload" || !f.says("one.txt") || !f.says("s3://main@b/in/") {
			t.Errorf("%+v", f)
		}
		return false
	})
	if res, err := x.do("upload-files", request{At: at("in/")}); res.Done || err != "" {
		t.Errorf("%+v %s", res, err)
	}
	// Two of the same name.
	write(t, filepath.Join(dir, "sub", "one.txt"), "other")
	if _, err := x.do("upload-files", request{At: at("in/")}); !strings.Contains(err, "one.txt") {
		t.Error(err)
	}

	// A folder, the second time with some of it there.
	pics := filepath.Join(dir, "pics")
	write(t, filepath.Join(pics, "a.jpg"), "aaa")
	write(t, filepath.Join(pics, "deep", "er", "b ñ.jpg"), "b")
	x.user.folders = []string{pics, pics, pics, pics}
	x.did("upload-folder", request{})
	x.has(x.srv, "b", "in/one.txt", "in/two.html", "pics/a.jpg", "pics/deep/er/b ñ.jpg")
	for _, c := range []struct{ choice, want, data string }{
		{"Leave it if it has the same size, and replace it if not", "2 done, 1 already there, 4 B", "AAAA"},
		{"Leave it as it is", "1 done, 2 already there", "AAAA"},
		{"Replace it", "3 done, 2 B", "5"},
	} {
		write(t, filepath.Join(pics, "a.jpg"), map[bool]string{true: "AAAA", false: "5"}[c.data == "AAAA"])
		x.user.will(choose("What is already there", c.choice))
		x.did("upload-folder", request{})
		if got := x.last(x.uploads); got != c.want {
			t.Errorf("%s: %s", c.choice, got)
		}
		if got := string(x.srv.Get("b", "pics/a.jpg").Data); got != c.data {
			t.Errorf("%s: %s", c.choice, got)
		}
	}
	if got := x.log.String(); !strings.Contains(got, "s3://main@b/in/one.txt") || !strings.Contains(got, "skipped") {
		t.Error(got)
	}
}

func TestDownload(t *testing.T) {
	x := fresh(t)
	x.put("in/a.txt", "in/sub/b.txt", "in/sub/deep/c.txt", "in/sub/empty/", "in/d.txt")
	x.srv.Set("b", "in/sub/empty/", nil, nil)
	dir := t.TempDir()
	x.user.folders = []string{dir, "", dir, dir}
	sel := items("a.txt", "sub/")
	sel[0].Size = 19
	x.did("download", request{At: at("in/"), Items: sel})
	for path, want := range map[string]string{"a.txt": "content of in/a.txt", "sub/b.txt": "content of in/sub/b.txt", "sub/deep/c.txt": "content of in/sub/deep/c.txt"} {
		if got := read(t, filepath.Join(dir, path)); got != want {
			t.Errorf("%s: %s", path, got)
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "sub", "empty")); err != nil || !fi.IsDir() {
		t.Errorf("%v", err)
	}
	if got := x.last(x.downloads); got != "5 done, 70 B" {
		t.Error(got)
	}
	if res, err := x.do("download", request{At: at("in/"), Items: sel}); res.Done || err != "" {
		t.Errorf("%+v %s", res, err)
	}
	// Some of it is there.
	write(t, filepath.Join(dir, "sub", "b.txt"), "mine")
	x.user.will(func(f form) bool {
		if !f.says("a.txt\nsub") {
			t.Errorf("%+v", f)
		}
		f.set("What is already there", "Leave it if it has the same size, and replace it if not")
		return true
	})
	x.did("download", request{At: at("in/"), Items: sel})
	if got := read(t, filepath.Join(dir, "sub", "b.txt")); got != "content of in/sub/b.txt" {
		t.Error(got)
	}
	if got := x.last(x.downloads); got != "3 done, 2 already there, 23 B" {
		t.Error(got)
	}

	// From a listing of all there is under a folder, they keep the folders they were in.
	x.did("download", request{At: at(""), Items: items("in/d.txt")})
	if got := read(t, filepath.Join(dir, "in", "d.txt")); got != "content of in/d.txt" {
		t.Error(got)
	}
	if _, err := x.do("download", request{At: at("in/")}); !strings.Contains(err, "nothing selected") {
		t.Error(err)
	}
}

// Names that cannot be those of a file do not get out of the folder, nor stop the others.
func TestDownloadOddNames(t *testing.T) {
	x := fresh(t)
	x.put("f/../../evil.txt", "f/ok.txt", "f//x")
	dir := t.TempDir()
	x.user.folders = []string{filepath.Join(dir, "to")}
	x.did("download", request{Items: items("f/")})
	b := x.downloads.Batches()[0]
	if b.Failed.Jobs == 0 || read(t, filepath.Join(dir, "to", "f", "ok.txt")) == "" {
		t.Errorf("%s\n%s", outcome(b), x.log)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil.txt")); err == nil {
		t.Error("it got out of the folder")
	}
	var why []ErrorState
	if x.get("failures", &why, "queue", "downloads", "batch", fmt.Sprint(b.ID)); len(why) != int(b.Failed.Jobs) || why[0].Error == "" || !strings.HasPrefix(why[0].Name, "f/") {
		t.Errorf("%+v", why)
	}
}

func TestPaste(t *testing.T) {
	x := fresh(t)
	x.put("a.txt", "dir/1.txt", "dir/sub/2.txt", "to/a.txt")
	far := place{Profile: "far", Bucket: "away", Key: "got/"}
	x.pasted("copy", request{Items: items("a.txt", "dir/")}, far)
	x.has(x.far, "away", "got/a.txt", "got/dir/1.txt", "got/dir/sub/2.txt")
	x.has(x.srv, "b", "a.txt", "dir/1.txt", "dir/sub/2.txt", "to/a.txt")

	// What is there is asked about.
	x.user.will(func(f form) bool {
		if f.accept != "Move" || !f.says("a.txt") || f.says("dir") {
			t.Errorf("%+v", f)
		}
		f.set("What is already there", "Replace it")
		return true
	})
	x.pasted("cut", request{Items: items("a.txt", "dir/")}, at("to/"))
	x.has(x.srv, "b", "to/a.txt", "to/dir/1.txt", "to/dir/sub/2.txt")
	if got := string(x.srv.Get("b", "to/a.txt").Data); got != "content of a.txt" {
		t.Error(got)
	}

	// In the same folder it takes another name.
	x.pasted("copy", request{At: at("to/"), Items: items("a.txt")}, at("to/"))
	x.pasted("copy", request{At: at("to/"), Items: items("a.txt", "dir/")}, at("to/"))
	x.has(x.srv, "b", "to/a (copy 2).txt", "to/a (copy).txt", "to/a.txt", "to/dir (copy)/1.txt", "to/dir (copy)/sub/2.txt", "to/dir/1.txt", "to/dir/sub/2.txt")

	for _, c := range []struct {
		how   string
		items []item
		to    place
		want  string
	}{
		{"cut", items("a.txt"), at("to/"), "already there"},
		{"copy", items("dir/"), at("to/dir/"), "inside"},
		{"cut", items("dir/"), at("to/dir/sub/"), "inside"},
		{"copy", items("a.txt"), at("to"), "not a folder"},
		{"copy", items("a.txt"), place{Profile: "main"}, "which store"},
		{"copy", items("dir/1.txt", "dir (copy)/1.txt"), at("x/"), "two that would be called"},
		{"copy", items(""), at("x/"), "no name"},
		{"copy", []item{{Name: "x", Deleted: true}}, at("x/"), "brought back first"},
		{"steal", items("a.txt"), at("x/"), "no such way"},
	} {
		if _, err := x.paste(c.how, request{At: at("to/"), Items: c.items}, c.to); !strings.Contains(err, c.want) {
			t.Errorf("%s %+v: %q", c.how, c.items, err)
		}
	}
}

// paste holds some things of a folder and leaves them in another.
func (x *fixture) paste(how string, from request, to place) (result, string) {
	x.t.Helper()
	if from.At == (place{}) {
		from.At = at("")
	}
	x.ask("POST", "/api/open", opening{View: "from", At: from.At}, nil)
	var out struct{ Error string }
	from.View, from.At = "from", place{}
	if s := x.ask("POST", "/api/pick", picking{from, how}, &out); s != 200 {
		return result{}, out.Error
	}
	return x.do("paste", request{At: to})
}

func (x *fixture) pasted(how string, from request, to place) {
	x.t.Helper()
	if res, err := x.paste(how, from, to); err != "" || !res.Done {
		x.t.Fatalf("%+v %s", res, err)
	}
	x.settle()
}

func TestCopyName(t *testing.T) {
	for in, want := range map[string]string{"a.txt": "a (copy).txt", "a": "a (copy)", ".env": ".env (copy)", "a.tar.gz": "a.tar (copy).gz", "dir/": "dir (copy)/", "v1.2/": "v1.2 (copy)/"} {
		if got := copyName(in, 1); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
	if got := copyName("a.txt", 3); got != "a (copy 3).txt" {
		t.Error(got)
	}
}

func TestRename(t *testing.T) {
	x := fresh(t)
	x.put("in/a.txt", "in/dir/1.txt", "in/dir/sub/2.txt", "in/other.txt")
	x.user.will(func(f form) bool {
		if f.get("New name of a.txt") != "a.txt" {
			t.Errorf("%+v", f)
		}
		f.set("New name of a.txt", " / ")
		return true
	})
	x.user.will(func(f form) bool {
		if !f.says("has to have a name") {
			t.Errorf("%+v", f)
		}
		f.set("New name of a.txt", "b.txt")
		return true
	})
	x.did("rename", request{At: at("in/"), Items: items("a.txt")})
	x.user.will(choose("New name of dir", "folder"))
	x.did("rename", request{At: at("in/"), Items: items("dir/")})
	x.has(x.srv, "b", "in/b.txt", "in/folder/1.txt", "in/folder/sub/2.txt", "in/other.txt")

	// To the name it has, to one that is taken, to one that is inside of it.
	x.user.will(yes)
	x.user.will(choose("New name of b.txt", "other.txt"))
	x.user.will(no)
	for range 2 {
		if res, err := x.do("rename", request{At: at("in/"), Items: items("b.txt")}); res.Done || err != "" {
			t.Errorf("%+v %s", res, err)
		}
	}
	x.user.will(choose("New name of folder", "folder/inside"))
	if _, err := x.do("rename", request{At: at("in/"), Items: items("folder/")}); !strings.Contains(err, "inside") {
		t.Error(err)
	}
	if _, err := x.do("rename", request{At: at("in/"), Items: items("b.txt", "other.txt")}); !strings.Contains(err, "one at a time") {
		t.Error(err)
	}
	x.has(x.srv, "b", "in/b.txt", "in/folder/1.txt", "in/folder/sub/2.txt", "in/other.txt")
}

func TestDelete(t *testing.T) {
	x := fresh(t)
	x.put("in/a", "in/b", "in/dir/1", "in/dir/2", "in/stays", "out")
	x.user.will(no)
	if res, err := x.do("delete", request{At: at("in/"), Items: items("a")}); res.Done || err != "" {
		t.Errorf("%+v %s", res, err)
	}
	x.user.will(func(f form) bool {
		if !f.says("a\nb\ndir/") || !f.says("cannot be brought back") || len(f.fields) != 2 {
			t.Errorf("%+v", f)
		}
		return true
	})
	x.did("delete", request{At: at("in/"), Items: items("a", "b", "dir/")})
	x.has(x.srv, "b", "in/stays", "out")

	// Many, and some that the store does not let go.
	var many []item
	for i := range 2100 {
		name := fmt.Sprintf("many%04d", i)
		x.srv.Set("b", "in/"+name, nil, nil)
		many = append(many, item{Name: name})
	}
	x.user.will(func(f form) bool {
		if !f.says("and 2092 more") {
			t.Errorf("%+v", f)
		}
		return true
	})
	x.did("delete", request{At: at("in/"), Items: many})
	x.has(x.srv, "b", "in/stays", "out")
	if got := x.last(x.changes); got != "3 done" {
		t.Error(got)
	}
	if _, err := x.do("delete", request{At: place{Profile: "main"}, Items: items("b/")}); !strings.Contains(err, "bucket") {
		t.Error(err)
	}
}

func TestVersions(t *testing.T) {
	x := fresh(t)
	x.srv.Versioned = true
	x.put("a", "dir/1", "dir/2", "keep")
	x.put("a")
	del := func(choice string, sel []item) {
		t.Helper()
		x.user.will(func(f form) bool {
			if choice == "" {
				if len(f.fields) != 2 || !f.says("already deleted") {
					t.Errorf("%+v", f)
				}
			} else {
				f.set("Delete", choice)
			}
			return true
		})
		x.did("delete", request{Items: sel})
	}
	const now, all = "Only what there is now: it can be brought back", "All the versions there are: it cannot be brought back"
	del(now, items("a", "dir/"))
	x.has(x.srv, "b", "keep")
	if n := x.srv.Versions("b"); n != 8 {
		t.Errorf("%d versions", n)
	}

	// And back.
	x.did("undelete", request{Items: []item{{Name: "a", Deleted: true}, {Name: "dir/"}}})
	x.has(x.srv, "b", "a", "dir/1", "dir/2", "keep")
	if n := x.srv.Versions("b"); n != 5 {
		t.Errorf("%d versions", n)
	}
	if _, err := x.do("undelete", request{Items: items("keep")}); !strings.Contains(err, "nothing of that is deleted") {
		t.Error(err)
	}

	// For good.
	del(all, items("dir/"))
	del(now, items("a"))
	del("", []item{{Name: "a", Deleted: true}})
	x.has(x.srv, "b", "keep")
	if n := x.srv.Versions("b"); n != 1 {
		t.Errorf("%d versions", n)
	}

	// One by one.
	x.srv.Set("b", "keep", []byte("new"), nil)
	var v struct{ Versions []version }
	versions := func() []version {
		v.Versions = nil
		x.get("versions", &v, "profile", "main", "bucket", "b", "key", "keep")
		return v.Versions
	}
	old := versions()[1]
	x.did("restore-version", request{Items: []item{{Name: "keep", Version: old.ID}}})
	if got := string(x.srv.Get("b", "keep").Data); got != "content of keep" || len(versions()) != 3 {
		t.Errorf("%s, %+v", got, v)
	}
	x.user.will(func(f form) bool { return f.says(old.ID) })
	x.did("delete-version", request{Items: []item{{Name: "keep", Version: old.ID}}})
	if len(versions()) != 2 {
		t.Errorf("%+v", v)
	}
	for _, what := range []string{"restore-version", "delete-version"} {
		if _, err := x.do(what, request{Items: items("keep")}); !strings.Contains(err, "which version") {
			t.Errorf("%s: %s", what, err)
		}
	}

	// An old one can be read.
	dir := t.TempDir()
	x.user.folders = []string{dir}
	x.did("download", request{Items: []item{{Name: "keep", Version: v.Versions[1].ID, Size: 3}}})
	if got := read(t, filepath.Join(dir, "keep")); got != "new" {
		t.Error(got)
	}
}

func TestHeaders(t *testing.T) {
	x := fresh(t)
	x.srv.Set("b", "a.css", []byte("a"), http.Header{"Content-Type": {"text/css"}, "X-Amz-Meta-Who": {"me"}, "X-Amz-Meta-Old": {"1"}})
	x.put("dir/1", "dir/sub/2")
	x.user.will(func(f form) bool {
		if f.get("Content-Type") != "text/css" || f.get("Metadata, name: value") != "old: 1\nwho: me" {
			t.Errorf("%+v", f)
		}
		f.set("Cache-Control", "max-age=60")
		f.set("Metadata, name: value", "bad name: x")
		return true
	})
	x.user.will(func(f form) bool {
		if !f.says(`"bad name" cannot be the name`) {
			t.Errorf("%+v", f)
		}
		f.set("Metadata, name: value", "\nWho: you\r\n")
		return true
	})
	x.did("headers", request{Items: items("a.css")})
	h := x.srv.Get("b", "a.css").Header
	if h.Get("Content-Type") != "text/css" || h.Get("Cache-Control") != "max-age=60" || h.Get("X-Amz-Meta-Who") != "you" || h.Get("X-Amz-Meta-Old") != "" {
		t.Errorf("%v", h)
	}

	// Many at once change only what is written.
	x.user.will(func(f form) bool {
		f.set("Cache-Control", "no-cache")
		f.set("Metadata, name: value", "who:")
		return true
	})
	x.did("headers", request{Items: items("a.css", "dir/")})
	for _, key := range []string{"a.css", "dir/1", "dir/sub/2"} {
		if h := x.srv.Get("b", key).Header; h.Get("Cache-Control") != "no-cache" || h.Get("Content-Type") == "" || h.Get("X-Amz-Meta-Who") != "" {
			t.Errorf("%s: %v", key, h)
		}
	}
	x.user.will(yes) // with nothing written
	if res, err := x.do("headers", request{Items: items("a.css", "dir/")}); res.Done || err != "" {
		t.Errorf("%+v %s", res, err)
	}
}

func TestNewFolder(t *testing.T) {
	x := fresh(t)
	x.user.will(yes)
	x.user.will(func(f form) bool {
		if !f.says("has to have a name") {
			t.Errorf("%+v", f)
		}
		f.set("Name", "/one/two/")
		return true
	})
	if res, err := x.do("new-folder", request{At: at("in/")}); err != "" || res.Name != "one/" {
		t.Errorf("%+v %s", res, err)
	}
	x.has(x.srv, "b", "in/one/two/")
}

func TestUnfinished(t *testing.T) {
	x := fresh(t)
	x.user.will(func(f form) bool { return f.says("none") })
	if res, err := x.do("unfinished", request{}); res.Done || err != "" {
		t.Errorf("%+v %s", res, err)
	}
	c, err := x.client("main")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "in/b", "in/c"} {
		if _, err := c.Create(t.Context(), "b", key, s3client.Headers{}); err != nil {
			t.Fatal(err)
		}
	}
	x.user.will(func(f form) bool { return !f.says("in/b") || !f.says("in/c") || f.says("  a\n") }) // which would be wrong
	if res, _ := x.do("unfinished", request{At: at("in/")}); res.Done || x.srv.Uploads("b") != 3 {
		t.Errorf("%+v", res)
	}
	x.user.will(yes)
	if res, err := x.do("unfinished", request{At: at("in/")}); !res.Done || err != "" || x.srv.Uploads("b") != 1 {
		t.Errorf("%+v %s", res, err)
	}
}

func TestStoreForms(t *testing.T) {
	x := fresh(t)
	fill := func(name, endpoint, access, hidden string) func(form) bool {
		return func(f form) bool {
			f.set("Name", name)
			f.set("Endpoint", endpoint)
			f.set("Region", x.far.Region)
			f.set("Access key, or variable", access)
			f.set("Secret key, or variable", hidden)
			return true
		}
	}
	and := func(want string, do func(form) bool) func(form) bool {
		return func(f form) bool {
			if !f.says(want) {
				t.Errorf("it does not say %q: %+v", want, f.fields[0].Label)
			}
			return do(f)
		}
	}
	x.user.will(fill("", x.far.URL, "", ""))
	x.user.will(and("It has to have a name.", fill("a/b", x.far.URL, "", "")))
	x.user.will(and("cannot have /", fill("main", x.far.URL, x.far.AccessKey, x.far.SecretKey)))
	x.user.will(and("already a store called main", fill("new", x.far.URL, x.far.AccessKey, "wrong")))
	x.user.will(and("does not answer well", fill("new", x.far.URL, x.far.AccessKey, "")))
	x.user.will(and("ecret", fill(" new ", x.far.URL, x.far.AccessKey, x.far.SecretKey)))
	if res, err := x.do("add-store", request{At: place{Profile: "x"}}); err != "" || res.Name != "new" {
		t.Fatalf("%+v %s", res, err)
	}
	f, err := profiles.Load(x.opt.Credentials)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := f.Get("new"); p != profileOf(x.far) || !slices.Equal(f.Names(), []string{"main", "far", "new"}) {
		t.Errorf("%+v, %q", p, f.Names())
	}

	// Edited, with keys in the environment, and another name.
	t.Setenv("DESK_ACCESS", x.far.AccessKey)
	t.Setenv("DESK_SECRET", x.far.SecretKey)
	x.user.will(func(f form) bool {
		if f.get("Name") != "new" || f.get("Secret key, or variable") != x.far.SecretKey || f.get("Access key is") != keyHere || f.get("Buckets go") != bucketInPath {
			t.Errorf("%+v", f)
		}
		f.set("Access key is", keyEnv)
		f.set("Access key, or variable", "DESK_ACCESS")
		f.set("Secret key is", keyEnv)
		f.set("Secret key, or variable", "DESK_SECRET")
		f.set("Name", "renamed")
		return true
	})
	if res, err := x.do("edit-store", request{At: place{Profile: "new"}}); err != "" || res.Name != "renamed" {
		t.Fatalf("%+v %s", res, err)
	}
	f, _ = profiles.Load(x.opt.Credentials)
	if p, _ := f.Get("renamed"); p.AccessKeyEnv != "DESK_ACCESS" || p.SecretKeyEnv != "DESK_SECRET" || p.AccessKey != "" || p.SecretKey != "" || slices.Contains(f.Names(), "new") {
		t.Errorf("%+v, %q", p, f.Names())
	}

	x.user.will(no)
	x.user.will(func(f form) bool { return f.says("Remove the store renamed") })
	for _, want := range []int{3, 2} {
		if _, err := x.do("remove-store", request{At: place{Profile: "renamed"}}); err != "" {
			t.Error(err)
		}
		if f, _ = profiles.Load(x.opt.Credentials); len(f.Names()) != want {
			t.Errorf("%q", f.Names())
		}
	}
	if _, err := x.do("edit-store", request{At: place{Profile: "nobody"}}); !strings.Contains(err, "nobody") {
		t.Error(err)
	}

	// The first one of all, in a file that is not there.
	os.Remove(x.opt.Credentials)
	x.user.will(func(f form) bool { fill("first", x.far.URL, "", "")(f); return true })
	if res, err := x.do("add-store", request{}); err != "" || res.Name != "first" {
		t.Errorf("%+v %s", res, err)
	}
}

func TestSettings(t *testing.T) {
	x := fresh(t)
	set := func(files, streams, part int, limit float64) func(form) bool {
		return func(f form) bool {
			*f.field("Files at once, in each queue").Value.(*int) = files
			*f.field("Requests at once, among all").Value.(*int) = streams
			*f.field("Size of the parts, in MiB").Value.(*int) = part
			*f.field("Limit, in MiB a second").Value.(*float64) = limit
			return true
		}
	}
	x.user.will(set(0, 8, 16, 0))
	x.user.will(func(f form) bool {
		if !f.says("between 1 and 64") {
			t.Errorf("%+v", f)
		}
		return set(2, 3, 8, 1.5)(f)
	})
	if res, err := x.do("settings", request{}); !res.Done || err != "" {
		t.Errorf("%+v %s", res, err)
	}
	if n := x.mover.Load().Streams(); n != 3 {
		t.Errorf("%d streams", n)
	}
	x.close()
	x.open()
	if x.settings != (Settings{2, 3, 8, 1.5}) || x.mover.Load().Streams() != 3 {
		t.Errorf("%+v", x.settings)
	}
}

func (x *fixture) activity(name string) LineState {
	var a Activity
	x.get("activity", &a)
	for _, l := range a.Lines {
		if l.Name == name {
			return l
		}
	}
	x.t.Fatalf("there is no %s in %+v", name, a)
	return LineState{}
}

func (x *fixture) order(what, name string, batch int64) {
	x.t.Helper()
	if s := x.ask("POST", fmt.Sprintf("/api/queue/%s?queue=%s&batch=%d", what, name, batch), nil, nil); s != 200 {
		x.t.Errorf("%s: %d", what, s)
	}
}

// A store that is down is not the fault of the files: they wait, and go when it is back.
func TestStoreDown(t *testing.T) {
	x := fresh(t)
	dir := t.TempDir()
	for i := range 30 {
		write(t, filepath.Join(dir, "f", fmt.Sprint(i)), "x")
	}
	x.user.folders = []string{filepath.Join(dir, "f")}
	x.user.will(func(f form) bool { // it could not be known whether it was there
		if !f.says("may already be") {
			t.Errorf("%+v", f)
		}
		return true
	})
	c, err := s3client.New(s3client.Config{Endpoint: x.srv.URL, Region: x.srv.Region, PathStyle: true, AccessKey: x.srv.AccessKey, SecretKey: x.srv.SecretKey, Attempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	cached, _ := x.client("main")
	x.Desk.mu.Lock()
	x.clients["main"] = client{cached.Config(), c} // one that does not insist so much
	cfg := x.clients["main"].cfg
	x.Desk.mu.Unlock()
	x.down.Store(true)
	if res, err := x.do("upload-folder", request{}); !res.Done || err != "" {
		t.Fatalf("%+v %s", res, err)
	}
	_ = cfg
	eventually(t, "it waits", func() bool { return x.activity("uploads").Waiting != "" })
	s := x.activity("uploads")
	if b := s.Batches[0]; b.Failed != 0 || s.Until <= 0 || s.Until > 6 || b.Finished {
		t.Errorf("%+v", s)
	}
	if !strings.Contains(x.log.String(), "waiting") {
		t.Error(x.log)
	}
	x.down.Store(false)
	x.order("resume", "uploads", 0)
	x.settle()
	if got := len(x.srv.Keys("b")); got != 30 {
		t.Errorf("%d are there", got)
	}
}

func TestEverywhere(t *testing.T) {
	refused := func(status int, code string) error {
		return fmt.Errorf("x: %w", &s3client.Error{Status: status, Code: code})
	}
	_, missing := os.Open(filepath.Join(t.TempDir(), "nope"))
	_, dial := http.Get("http://127.0.0.1:1/")
	for _, c := range []struct {
		err  error
		want bool
	}{
		{refused(403, "SignatureDoesNotMatch"), true}, {refused(403, "AccessDenied"), false}, {refused(404, "NoSuchKey"), false},
		{refused(503, "SlowDown"), true}, {refused(429, ""), true}, {refused(501, "NotImplemented"), false}, {refused(400, "EntityTooLarge"), false},
		{missing, false}, {dial, true}, {s3client.ErrStalled, true}, {io.ErrUnexpectedEOF, true}, {errors.New("x"), false},
	} {
		if got := everywhere(c.err); got != c.want {
			t.Errorf("%v: %t", c.err, got)
		}
	}
}

// slowly makes the parts of what is large take a while, until it is told to go on.
func (x *fixture) slowly() (goOn func(), begun func() bool) {
	var fast atomic.Bool
	x.t.Cleanup(func() { fast.Store(true) }) // the store does not end while somebody waits in it
	var n atomic.Int32
	x.misbehave(func(r *http.Request) *s3test.Fault {
		if (r.URL.Query().Has("partNumber") || r.Header.Get("Range") != "") && !fast.Load() && n.Add(1) > 2 {
			for range 1000 {
				if fast.Load() || r.Context().Err() != nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		return nil
	})
	return func() { fast.Store(true) }, func() bool { return n.Load() > 2 }
}

func large(t *testing.T, path string, mib int) string {
	t.Helper()
	return write(t, path, strings.Repeat("0123456789abcdef", mib<<16))
}

func TestQueues(t *testing.T) {
	x := fresh(t)
	dir := t.TempDir()
	big := large(t, filepath.Join(dir, "big.bin"), 40)
	goOn, begun := x.slowly()
	x.user.files = [][]string{{big}}
	if res, err := x.do("upload-files", request{At: at("in/")}); !res.Done || err != "" {
		t.Fatalf("%+v %s", res, err)
	}
	eventually(t, "it has begun", begun)
	// Two of 16 MiB and one of 8, and any of them can be the one that waits.
	eventually(t, "two of the three parts are there", func() bool { return x.srv.Parts("b") == 2 })
	time.Sleep(200 * time.Millisecond)
	s := x.activity("uploads")
	if b := s.Batches[0]; len(b.Running) != 1 || b.Running[0].Name != "big.bin" || b.Running[0].Total != 40<<20 || b.Size != 40<<20 || b.Jobs != 1 ||
		len(b.Touches) != 1 || b.Touches[0] != at("in/") || b.Title != "Upload big.bin to s3://main@b/in/" {
		t.Errorf("%+v", s)
	}
	x.order("pause", "", 0)
	for _, name := range []string{"uploads", "downloads", "changes"} {
		if !x.activity(name).Paused {
			t.Errorf("%s goes on", name)
		}
	}
	eventually(t, "it stops", func() bool { return len(x.activity("uploads").Batches[0].Running) == 0 })
	if n := x.srv.Uploads("b"); n != 1 {
		t.Errorf("%d uploads were left to go on with them", n)
	}

	// The next time it is there, and waits for the user.
	x.close()
	x.open()
	s = x.activity("uploads")
	if !s.Paused || !s.Left || len(s.Batches) != 1 || s.Batches[0].Finished {
		t.Errorf("%+v", s)
	}
	if s := x.activity("downloads"); s.Paused {
		t.Errorf("%+v", s)
	}
	goOn()
	x.srv.Requests()
	x.order("resume", "uploads", 0)
	x.settle()
	if o := x.srv.Get("b", "in/big.bin"); o == nil || len(o.Data) != 40<<20 {
		t.Error("it is not there")
	}
	sent, all := 0, x.srv.Requests()
	for _, r := range all {
		if strings.Contains(r, "partNumber") {
			sent++
		}
	}
	if sent > 1 { // the one that was missing, if the one on its way before did not get there in the end
		t.Errorf("%d parts were sent: %q", sent, all)
	}
	eventually(t, "it is said", func() bool { return strings.Contains(x.log.String(), "finished") })
	if s := x.activity("uploads"); s.Left || s.Paused || !s.Batches[0].Finished {
		t.Errorf("%+v", s)
	}
	x.order("clear", "uploads", 0)
	if s := x.activity("uploads"); len(s.Batches) != 0 {
		t.Errorf("%+v", s)
	}
	for path, want := range map[string]int{"queue/pause?queue=nope": 400, "queue/dance?queue=uploads": 400, "queue/forget?queue=uploads&batch=99": 502} {
		if s := x.ask("POST", "/api/"+path, nil, nil); s != want {
			t.Errorf("%s: %d", path, s)
		}
	}
}

// What is canceled leaves nothing behind, neither in the store nor in the disk.
func TestCancelCleans(t *testing.T) {
	x := fresh(t)
	dir := t.TempDir()
	big := large(t, filepath.Join(dir, "big.bin"), 40)
	_, begun := x.slowly()
	x.user.files = [][]string{{big}}
	if res, err := x.do("upload-files", request{}); !res.Done || err != "" {
		t.Fatalf("%+v %s", res, err)
	}
	eventually(t, "it has begun", begun)
	x.order("cancel", "uploads", x.uploads.Batches()[0].ID)
	x.settle()
	eventually(t, "nothing is left in the store", func() bool { return x.srv.Uploads("b") == 0 })
	x.has(x.srv, "b")

	_, begun = x.slowly()
	x.srv.Set("b", "big", bytes.Repeat([]byte("x"), 50<<20), nil)
	into := filepath.Join(dir, "into")
	x.user.folders = []string{into}
	if res, err := x.do("download", request{Items: []item{{Name: "big", Size: 50 << 20}}}); !res.Done || err != "" {
		t.Fatalf("%+v %s", res, err)
	}
	eventually(t, "it has begun", begun)
	if left, _ := filepath.Glob(filepath.Join(into, "*")); len(left) == 0 {
		t.Error("there is nothing half way")
	}
	x.order("cancel", "downloads", x.downloads.Batches()[0].ID)
	x.settle()
	eventually(t, "nothing is left in the disk", func() bool { left, _ := filepath.Glob(filepath.Join(into, "*")); return len(left) == 0 })
	if got := x.last(x.downloads); got != "1 canceled" {
		t.Error(got)
	}
}

func TestRetry(t *testing.T) {
	x := fresh(t)
	dir := t.TempDir()
	path := write(t, filepath.Join(dir, "a.txt"), "a")
	x.uploads.Pause()
	x.user.files = [][]string{{path}}
	if res, err := x.do("upload-files", request{}); !res.Done || err != "" {
		t.Fatalf("%+v %s", res, err)
	}
	os.Remove(path)
	x.order("resume", "uploads", 0)
	x.settle()
	if got := x.last(x.uploads); got != "1 failed" {
		t.Error(got)
	}
	write(t, path, "again")
	id := x.uploads.Batches()[0].ID
	x.order("retry", "uploads", id)
	x.settle()
	x.has(x.srv, "b", "a.txt")
	if got := x.last(x.uploads); got != "1 done, 5 B" {
		t.Error(got)
	}
	if s := x.ask("POST", "/api/queue/retry?queue=uploads&batch=99", nil, nil); s == 200 {
		t.Error("there is no such batch")
	}
}

// What was asked for before this version, or after it, does not break anything.
func TestUnknownJob(t *testing.T) {
	x := fresh(t)
	if err := x.changes.ask(t.Context(), "from the future", nil, []queue.Job{{Kind: "fly", Data: []byte("{}")}, {Kind: kindCopy, Data: []byte("not json")}}); err != nil {
		t.Fatal(err)
	}
	x.settle()
	if got := x.last(x.changes); got != "2 failed" {
		t.Error(got)
	}
}

func TestBadRequests(t *testing.T) {
	x := fresh(t)
	for path, want := range map[string]string{"/api/do/dance": "no such thing"} {
		var out struct{ Error string }
		if s := x.ask("POST", path, request{}, &out); s != 400 || !strings.Contains(out.Error, want) {
			t.Errorf("%s: %d %+v", path, s, out)
		}
	}
	req, _ := http.NewRequestWithContext(context.Background(), "POST", x.web.URL+"/api/do/delete", strings.NewReader("{"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 400 {
		t.Errorf("%v %v", resp, err)
	}
	if err == nil {
		resp.Body.Close()
	}
	for name := range actions { // nothing is asked in vain
		if name == "settings" || name == "add-store" || name == "remove-bucket" {
			continue
		}
		for _, where := range []place{{Profile: "nobody", Bucket: "b"}, {}} {
			raw, _ := json.Marshal(request{At: where, Items: items("x")})
			resp, err := http.Post(x.web.URL+"/api/do/"+name, "application/json", bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode == 200 {
				t.Errorf("%s: it does not mind that there is no store in %+v", name, where)
			}
		}
	}
}
