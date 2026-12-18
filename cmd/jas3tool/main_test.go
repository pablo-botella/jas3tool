package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/s3test"
)

// bench is a place to run the program: a folder, and two stores that are the profiles
// web, the one by default, and other.
type bench struct {
	*testing.T
	web, other *s3test.Server
	dir        string
}

func newBench(t *testing.T) *bench {
	t.Helper()
	b := &bench{T: t, web: s3test.New("docs", "photos"), other: s3test.New("backup"), dir: t.TempDir()}
	t.Cleanup(b.web.Close)
	t.Cleanup(b.other.Close)
	b.web.MinPart, b.other.MinPart = 1, 1
	t.Chdir(b.dir)
	t.Setenv("TEST_OTHER_SECRET", b.other.SecretKey)
	profile := func(s *s3test.Server, secret string) string {
		return fmt.Sprintf(`{"endpoint": %q, "region": %q, "path_style": true, "access_key": %q, %s}`, s.URL, s.Region, s.AccessKey, secret)
	}
	file := filepath.Join(t.TempDir(), "credentials.json")
	b.write(file, fmt.Sprintf(`{"web": %s, "other": %s}`, profile(b.web, fmt.Sprintf(`"secret_key": %q`, b.web.SecretKey)), profile(b.other, `"secret_key_env": "TEST_OTHER_SECRET"`)))
	for _, name := range []string{envEndpoint, envRegion, envPathStyle, envAccessKey, envSecretKey, envToken} {
		t.Setenv(name, "")
	}
	t.Setenv(envCredentials, file)
	t.Setenv(envProfile, "web")
	return b
}

func (b *bench) write(path, data string) {
	b.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o666); err != nil {
		b.Fatal(err)
	}
}

func (b *bench) read(path string) string {
	b.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		b.Error(err)
	}
	return string(raw)
}

// files are the ones there are in the folder, with what they have.
func (b *bench) files() string {
	var out []string
	filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, filepath.ToSlash(path)+"="+b.read(path))
		}
		return nil
	})
	return strings.Join(out, " ")
}

func (b *bench) objects(s *s3test.Server, bucket string) string {
	var out []string
	for _, key := range s.Keys(bucket) {
		out = append(out, key+"="+string(s.Get(bucket, key).Data))
	}
	return strings.Join(out, " ")
}

func (b *bench) set(s *s3test.Server, bucket string, pairs ...string) {
	for _, p := range pairs {
		key, data, _ := strings.Cut(p, "=")
		s.Set(bucket, key, []byte(data), http.Header{"Content-Type": {"text/plain"}, "X-Amz-Meta-By": {"me"}})
	}
}

func (b *bench) input(in string, args ...string) (code int, out, errs string) {
	var stdout, stderr bytes.Buffer
	code = run(context.Background(), args, strings.NewReader(in), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// ok runs the program, that has to end well, and returns what it wrote.
func (b *bench) ok(args ...string) string {
	b.Helper()
	code, out, errs := b.input("", args...)
	if code != exitOK {
		b.Errorf("%q ended with %d: %s%s", args, code, out, errs)
	}
	return out
}

// bad runs the program, that has to end in some way and say something about it.
func (b *bench) bad(code int, says string, args ...string) string {
	b.Helper()
	got, out, errs := b.input("", args...)
	if got != code || !strings.Contains(errs, says) {
		b.Errorf("%q ended with %d, and not %d, or does not say %q: %s%s", args, got, code, says, out, errs)
	}
	return out
}

func (b *bench) same(what, got, want string) {
	b.Helper()
	if got != want {
		b.Errorf("%s: got  %s\nwant %s", what, got, want)
	}
}

// records reads what is written with -json.
func (b *bench) records(out string) (all []map[string]any) {
	b.Helper()
	for line := range strings.Lines(out) {
		var r map[string]any
		if err := json.Unmarshal([]byte(line), &r); err != nil || r["type"] == nil {
			b.Errorf("%q is not a record: %v", line, err)
			continue
		}
		all = append(all, r)
	}
	return all
}

func TestHelp(t *testing.T) {
	b := newBench(t)
	code, _, errs := b.input("")
	if code != exitUsage || !strings.Contains(errs, "Usage:") {
		t.Errorf("with nothing: %d, %s", code, errs)
	}
	all := b.ok("help")
	for _, c := range commands {
		if !strings.Contains(all, "\n  "+c.name+" ") {
			t.Errorf("the help does not list %s", c.name)
		}
		text := b.ok("help", c.name)
		if !strings.HasPrefix(text, "jas3tool "+c.name) {
			t.Errorf("%s: %s", c.name, text)
		}
		for line := range strings.Lines(text) {
			if n := len([]rune(strings.TrimRight(line, "\n"))); n > 100 {
				t.Errorf("%s: a line of %d: %s", c.name, n, line)
			}
		}
		b.same(c.name+" -h", b.ok(c.name, "-help"), text)
	}
	for _, topic := range topics {
		if text := b.ok("help", topic.name); len(text) < 100 || strings.HasPrefix(text, "\n") {
			t.Errorf("%s: %s", topic.name, text)
		}
	}
	b.bad(exitUsage, `no help about "nope"`, "help", "nope")
	b.bad(exitUsage, `no command "nope"`, "nope")
	b.bad(exitUsage, "not defined: -nope: see jas3tool help ls", "ls", "-nope")
	if out := b.ok("--version"); !strings.HasPrefix(out, "jas3tool ") {
		t.Error(out)
	}
	if r := b.records(b.ok("version", "-json")); len(r) != 1 || r[0]["type"] != "program" {
		t.Error(r)
	}
}

func TestList(t *testing.T) {
	b := newBench(t)
	b.web.PageSize = 2
	b.set(b.web, "photos", "a.jpg=1", "2026/b.jpg=22", "2026/summer/c.jpg=333", "2026.zip=4444", "z.txt=55555", "ñ+ 1%.jpg=1")
	b.same("buckets", b.ok("ls", "-names"), "s3://docs/\ns3://photos/\n")
	date := regexp.MustCompile(`\d{4}-\d\d-\d\d \d\d:\d\d:\d\d`)
	b.same("as folders", date.ReplaceAllString(b.ok("ls", "s3://photos"), "#"), `#             4  2026.zip
                              DIR  2026/
#             1  a.jpg
#             5  z.txt
#             1  ñ+ 1%.jpg
`)
	b.same("what begins like it", date.ReplaceAllString(b.ok("ls", "s3://photos/2026"), "#"), `#             4  2026.zip
                              DIR  2026/
`)
	b.same("everything", b.ok("ls", "-r", "-names", "s3://photos"), "s3://photos/2026.zip\ns3://photos/2026/b.jpg\ns3://photos/2026/summer/c.jpg\ns3://photos/a.jpg\ns3://photos/z.txt\ns3://photos/ñ+ 1%.jpg\n")
	b.same("by pattern", b.ok("ls", "-r", "-names", "-include", "*.jpg", "-exclude", "summer/", "s3://photos/2026/"), "s3://photos/2026/b.jpg\n")
	b.same("only some", b.ok("ls", "s3://photos", "-names", "-exclude", "*.jpg"), "s3://photos/2026.zip\ns3://photos/z.txt\n")
	if out := b.ok("ls", "-h", "s3://photos/z"); !strings.Contains(out, "  5 B  z.txt") {
		t.Error(out)
	}
	b.same("nothing", b.ok("ls", "s3://photos/nope/"), "")

	r := b.records(b.ok("ls", "-json", "s3://photos", "s3://other@"))
	if len(r) != 6 || r[0]["type"] != "object" || r[0]["address"] != "s3://photos/2026.zip" || r[0]["size"] != 4.0 || r[0]["modified"] == nil || r[0]["etag"] == nil ||
		r[1]["type"] != "folder" || r[1]["key"] != "2026/" || r[5]["type"] != "bucket" || r[5]["address"] != "s3://other@backup/" {
		t.Errorf("%v", r)
	}

	b.bad(exitFailed, "NoSuchBucket", "ls", "s3://nope")
	b.bad(exitUsage, "is not the address", "ls", "photos")
	b.bad(exitUsage, "not the name of a bucket", "ls", "s3:///x")
	b.bad(exitUsage, "not the name of a bucket", "ls", "s3://a b/x")
}

// A name can have anything in it, and neither breaks a line nor does anything to the
// terminal.
func TestOddNames(t *testing.T) {
	b := newBench(t)
	key := "a\nb\x1b[31m\u202e\xff.txt"
	b.web.Set("docs", key, []byte("x"), nil)
	b.set(b.web, "docs", "b=good")
	if out := b.ok("ls", "s3://docs"); !strings.Contains(out, `a\nb\x1b[31m\u202e\xff.txt`) || strings.Count(out, "\n") != 2 {
		t.Errorf("%q", out)
	}
	// Written on lines, its second half would be the name of another one.
	if out := b.bad(exitFailed, "does not fit on a line", "ls", "-names", "s3://docs"); out != "s3://docs/b\n" {
		t.Errorf("%q", out)
	}
	b.web.Set("docs", "a\nb", []byte("x"), nil)
	code, out, errs := b.input(b.ok("ls", "-json", "-exclude", "b", "s3://docs/a"), "rm", "-from", "-")
	if code != exitFailed { // \xff does not go through JSON
		t.Errorf("%d %s %s", code, out, errs)
	}
	b.same("after deleting it", strings.Join(slices.DeleteFunc(b.web.Keys("docs"), func(k string) bool { return k == key }), " "), "b")
}

func TestStatAndDu(t *testing.T) {
	b := newBench(t)
	b.web.Set("docs", "a/b.html", []byte("hello"), http.Header{"Content-Type": {"text/html"}, "Cache-Control": {"max-age=60"}, "X-Amz-Meta-Author": {"somebody"}})
	b.set(b.web, "docs", "a/c/1=1", "a/c/2=22", "a/c/d/3=333", "b=4444")
	out := b.ok("stat", "s3://docs/a/b.html")
	for _, want := range []string{"s3://docs/a/b.html\n", "  size                  5\n", "  content-type          text/html\n", "  cache-control         max-age=60\n", "  meta author           somebody\n", "  etag  "} {
		if !strings.Contains(out, want) {
			t.Errorf("it does not say %q: %s", want, out)
		}
	}
	r := b.records(b.bad(exitFailed, "", "stat", "-json", "s3://docs/a/b.html", "s3://docs/nope"))
	if len(r) != 2 || r[0]["content_type"] != "text/html" || r[0]["md5"] != "5d41402abc4b2a76b9719d911017c592" || r[0]["headers"].(map[string]any)["cache-control"] != "max-age=60" ||
		r[0]["metadata"].(map[string]any)["author"] != "somebody" || !strings.Contains(fmt.Sprint(r[1]["error"]), "404") {
		t.Errorf("%v", r)
	}
	b.bad(exitFailed, "404", "stat", "s3://docs/nope")
	b.bad(exitUsage, "not the address of an object", "stat", "s3://docs")

	b.same("du", b.ok("du", "s3://docs/a/"), "            11          4  s3://docs/a/\n")
	b.same("du by folders", b.ok("du", "-depth", "2", "s3://docs"), `            15          5  s3://docs/
            11          4  s3://docs/a/
             6          3  s3://docs/a/c/
`)
	if r := b.records(b.ok("du", "-json", "s3://docs")); len(r) != 1 || r[0]["objects"] != 5.0 || r[0]["size"] != 15.0 {
		t.Errorf("%v", r)
	}
	b.same("du of nothing", b.ok("du", "s3://docs/nope"), "             0          0  s3://docs/nope\n")
}

func TestCat(t *testing.T) {
	b := newBench(t)
	b.set(b.web, "docs", "a=0123456789", "b=xyz")
	b.same("both", b.ok("cat", "s3://docs/a", "s3://docs/b"), "0123456789xyz")
	b.same("the beginning", b.ok("cat", "-bytes", "0-2", "s3://docs/a"), "012")
	b.same("the rest", b.ok("cat", "-bytes", "7-", "s3://docs/a"), "789")
	b.same("the end", b.ok("cat", "s3://docs/a", "-bytes", "-2"), "89")
	for _, bad := range []string{"x", "5", "5-2", "-0", "-x", "1-x"} {
		b.bad(exitUsage, "a piece is like", "cat", "-bytes", bad, "s3://docs/a")
	}
	b.bad(exitFailed, "404", "cat", "s3://docs/nope")
}

func TestGet(t *testing.T) {
	b := newBench(t)
	b.set(b.web, "docs", "x/a.txt=A", "x/b.txt=B", "x/sub/c.txt=C", "y/a.txt=other A", "x/sub/=", "x/=")
	reset := func() {
		for _, name := range []string{"a.txt", "b.txt", "new", "dir", "x", "docs"} {
			os.RemoveAll(name)
		}
	}
	for _, x := range []struct {
		args []string
		want string
	}{
		{[]string{"s3://docs/x/a.txt"}, "a.txt=A"},
		{[]string{"s3://docs/x/a.txt", "new"}, "new=A"},
		{[]string{"s3://docs/x/a.txt", "new/"}, "new/a.txt=A"},
		{[]string{"s3://docs/x/a.txt", "new/deep/z.txt"}, "new/deep/z.txt=A"},
		{[]string{"s3://docs/x/a.txt", "s3://docs/x/b.txt", "."}, "a.txt=A b.txt=B"},
		{[]string{"s3://docs/x/a.txt", "s3://docs/x/b.txt"}, "a.txt=A b.txt=B"},
		{[]string{"-r", "s3://docs/x"}, "x/a.txt=A x/b.txt=B x/sub/c.txt=C"},
		{[]string{"-r", "s3://docs/x/", "dir/in"}, "dir/in/a.txt=A dir/in/b.txt=B dir/in/sub/c.txt=C"},
		{[]string{"-r", "s3://docs/x", "-include", "*.txt", "-exclude", "b.*", "dir"}, "dir/a.txt=A dir/sub/c.txt=C"},
		{[]string{"-r", "s3://docs", "-include", "y/"}, "docs/y/a.txt=other A"},
		{[]string{"-r", "-dry-run", "s3://docs"}, ""},
	} {
		reset()
		b.ok(append([]string{"get"}, x.args...)...)
		b.same(fmt.Sprint("get ", x.args), b.files(), x.want)
	}

	reset()
	if err := os.Mkdir("dir", 0o777); err != nil {
		t.Fatal(err)
	}
	b.ok("get", "s3://docs/x/a.txt", "dir") // a folder that is there needs no slash
	b.same("into a folder", b.files(), "dir/a.txt=A")
	b.same("to the output", b.ok("get", "s3://docs/x/a.txt", "s3://docs/x/b.txt", "-"), "AB")

	// Two with the same name do not go one over the other.
	reset()
	b.bad(exitFailed, "would be written over s3://docs/x/a.txt", "get", "s3://docs/x/a.txt", "s3://docs/y/a.txt")
	b.same("the first one", b.files(), "a.txt=A")

	// What is there with the same size is left alone, and the rest is replaced.
	reset()
	b.write("dir/a.txt", "-")
	b.write("dir/b.txt", "old")
	out := b.ok("get", "-r", "-skip-existing", "s3://docs/x/", "dir")
	b.same("skipping", b.files(), "dir/a.txt=- dir/b.txt=B dir/sub/c.txt=C")
	if !strings.Contains(out, "a.txt  (already there)") {
		t.Error(out)
	}
	b.ok("get", "-skip-existing", "s3://docs/x/a.txt", "dir/a.txt")
	b.same("skipping one", b.read("dir/a.txt"), "-")

	b.bad(exitUsage, "it takes -r", "get", "s3://docs/x/")
	b.bad(exitUsage, "not the address of an object", "get", "s3://docs")
	b.bad(exitUsage, "only one address", "get", "-r", "s3://docs/x", "s3://docs/y")
	b.bad(exitUsage, "cannot go to the output", "get", "-r", "s3://docs/x", "-")
	b.bad(exitUsage, "there is no address", "get")
	b.bad(exitUsage, "there is no address", "get", "x")
	b.bad(exitFailed, "there is nothing in s3://docs/nope/", "get", "-r", "s3://docs/nope")
	b.bad(exitFailed, "NoSuchBucket", "get", "-r", "s3://nope")
	b.bad(exitFailed, "jas3tool: get s3://docs/nope: ", "get", "s3://docs/nope", "x")
}

// What has no place here is said, and the rest is read.
func TestGetOddNames(t *testing.T) {
	b := newBench(t)
	b.set(b.web, "docs", "x/good=1", "x/../../evil=2", "x//double=3", "x/sub/ok=4")
	b.bad(exitFailed, "cannot be the name of a file here", "get", "-r", "s3://docs/x", "dir")
	b.same("the others", b.files(), "dir/good=1 dir/sub/ok=4")
	out := b.bad(exitFailed, "", "get", "-r", "s3://docs/x", "dir", "-json")
	var done, failed int
	for _, r := range b.records(out) {
		switch r["state"] {
		case "done":
			done++
		case "failed":
			failed++
		}
	}
	if done != 2 || failed != 2 {
		t.Errorf("%d done and %d failed: %s", done, failed, out)
	}
	if runtime.GOOS == "windows" {
		b.set(b.web, "docs", "case/A.txt=1", "case/a.txt=2")
		b.bad(exitFailed, "would be the same file", "get", "-r", "s3://docs/case")
	}
}

func TestPut(t *testing.T) {
	b := newBench(t)
	b.write("a.txt", "A")
	b.write("b.txt", "B")
	b.write("dir/c.txt", "C")
	b.write("dir/sub/d.jpg", "D")
	b.write("dir/.git/e", "E")
	clean := func() {
		for _, key := range b.web.Keys("docs") {
			b.ok("rm", "-q", "s3://docs/"+key)
		}
	}
	for _, x := range []struct {
		args []string
		want string
	}{
		{[]string{"a.txt", "s3://docs"}, "a.txt=A"},
		{[]string{"a.txt", "s3://docs/"}, "a.txt=A"},
		{[]string{"a.txt", "s3://docs/x/"}, "x/a.txt=A"},
		{[]string{"a.txt", "s3://docs/x"}, "x=A"},
		{[]string{"a.txt", "dir/c.txt", "s3://docs/x/"}, "x/a.txt=A x/c.txt=C"},
		{[]string{"*.txt", "s3://docs/x/"}, "x/a.txt=A x/b.txt=B"},
		{[]string{"-r", "dir", "s3://docs/x"}, "x/.git/e=E x/c.txt=C x/sub/d.jpg=D"},
		{[]string{"-r", "dir", "s3://docs", "-exclude", ".git"}, "c.txt=C sub/d.jpg=D"},
		{[]string{"-r", "dir", "-dry-run", "s3://docs"}, ""},
		{[]string{"a.txt", "s3://docs/ spaces ñ+%41?"}, " spaces ñ+%41?=A"},
	} {
		clean()
		b.ok(append([]string{"put"}, x.args...)...)
		b.same(fmt.Sprint("put ", x.args), b.objects(b.web, "docs"), x.want)
	}

	clean()
	code, _, errs := b.input("from the input", "put", "-", "s3://docs/in.txt")
	b.same("from the input", b.objects(b.web, "docs"), "in.txt=from the input")
	if code != exitOK {
		t.Error(errs)
	}

	b.ok("put", "a.txt", "s3://docs/h", "-type", "text/csv", "-cache-control", "max-age=1", "-meta", "Who=me", "-meta", "why=x=y")
	if h := b.web.Get("docs", "h").Header; h.Get("Content-Type") != "text/csv" || h.Get("Cache-Control") != "max-age=1" || h.Get("X-Amz-Meta-Who") != "me" || h.Get("X-Amz-Meta-Why") != "x=y" {
		t.Errorf("%v", h)
	}
	b.ok("put", "a.txt", "s3://docs/page.html")
	if h := b.web.Get("docs", "page.html").Header; h.Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("%v", h)
	}

	clean()
	b.set(b.web, "docs", "x/c.txt=-", "x/sub/d.jpg=old")
	out := b.ok("put", "-r", "-skip-existing", "dir", "s3://docs/x", "-json")
	b.same("skipping", b.objects(b.web, "docs"), "x/.git/e=E x/c.txt=- x/sub/d.jpg=D")
	r := b.records(out)
	if last := r[len(r)-1]; last["type"] != "total" || last["op"] != "put" || last["done"] != 2.0 || last["skipped"] != 1.0 || last["failed"] != 0.0 || last["size"] != 2.0 {
		t.Errorf("%v", last)
	}
	b.ok("put", "-skip-existing", "a.txt", "s3://docs/x/c.txt")
	b.same("skipping one", string(b.web.Get("docs", "x/c.txt").Data), "-")

	b.bad(exitUsage, "it takes -r", "put", "dir", "s3://docs/")
	b.bad(exitUsage, "has to end in a slash", "put", "a.txt", "b.txt", "s3://docs/x")
	b.bad(exitUsage, "would be the same object", "put", "a.txt", filepath.Join("dir", "..", "a.txt"), "s3://docs/")
	b.bad(exitUsage, "has no name", "put", "-", "s3://docs/")
	b.bad(exitUsage, "what to store and where", "put", "a.txt")
	b.bad(exitUsage, "is not the address", "put", "a.txt", "b.txt")
	b.bad(exitUsage, "-r is for folders", "put", "-r", "a.txt", "s3://docs/")
	b.bad(exitUsage, "like name=value", "put", "-meta", "x", "a.txt", "s3://docs/")
	b.bad(exitFailed, "there are no files like", "put", "*.nope", "s3://docs/")
	b.bad(exitFailed, "nope", "put", "nope", "s3://docs/")
	b.bad(exitFailed, "nope", "put", "-r", "nope", "s3://docs/")
	if err := os.Mkdir("empty", 0o777); err != nil {
		t.Fatal(err)
	}
	b.bad(exitFailed, "there are no files in empty", "put", "-r", "empty", "s3://docs/")
}

func TestCopyAndMove(t *testing.T) {
	b := newBench(t)
	clean := func() {
		for _, key := range b.web.Keys("docs") {
			b.ok("rm", "-q", "s3://docs/"+key)
		}
		for _, key := range b.other.Keys("backup") {
			b.ok("rm", "-q", "s3://other@backup/"+key)
		}
		b.set(b.web, "docs", "x/a=A", "x/b=B", "x/sub/c=C", "y/a=Y")
	}
	for _, x := range []struct {
		args            []string
		copied, moved   string // in docs, of the same store
		backup, removed string // in the other one
	}{
		{[]string{"s3://docs/x/a", "s3://docs/z"}, "x/a=A x/b=B x/sub/c=C y/a=Y z=A", "x/b=B x/sub/c=C y/a=Y z=A", "", ""},
		{[]string{"s3://docs/x/a", "s3://docs/z/"}, "x/a=A x/b=B x/sub/c=C y/a=Y z/a=A", "x/b=B x/sub/c=C y/a=Y z/a=A", "", ""},
		{[]string{"s3://docs/x/a", "s3://docs/x/b", "s3://docs"}, "a=A b=B x/a=A x/b=B x/sub/c=C y/a=Y", "a=A b=B x/sub/c=C y/a=Y", "", ""},
		{[]string{"-r", "s3://docs/x", "s3://docs/y"}, "x/a=A x/b=B x/sub/c=C y/a=A y/b=B y/sub/c=C", "y/a=A y/b=B y/sub/c=C", "", ""},
		{[]string{"-r", "-exclude", "sub", "s3://docs/x", "s3://docs/z"}, "x/a=A x/b=B x/sub/c=C y/a=Y z/a=A z/b=B", "x/sub/c=C y/a=Y z/a=A z/b=B", "", ""},
		{[]string{"-r", "-skip-existing", "s3://docs/x", "s3://docs/y"}, "x/a=A x/b=B x/sub/c=C y/a=Y y/b=B y/sub/c=C", "x/a=A y/a=Y y/b=B y/sub/c=C", "", ""},
		{[]string{"-r", "-dry-run", "s3://docs/x", "s3://docs/y"}, "x/a=A x/b=B x/sub/c=C y/a=Y", "x/a=A x/b=B x/sub/c=C y/a=Y", "", ""},
		{[]string{"s3://docs/x/a", "s3://other@backup"}, "x/a=A x/b=B x/sub/c=C y/a=Y", "x/b=B x/sub/c=C y/a=Y", "a=A", "a=A"},
		{[]string{"-r", "s3://web@docs/x", "s3://other@backup/z"}, "x/a=A x/b=B x/sub/c=C y/a=Y", "y/a=Y", "z/a=A z/b=B z/sub/c=C", "z/a=A z/b=B z/sub/c=C"},
	} {
		clean()
		b.ok(append([]string{"cp"}, x.args...)...)
		b.same(fmt.Sprint("cp ", x.args), b.objects(b.web, "docs"), x.copied)
		b.same(fmt.Sprint("cp ", x.args, " there"), b.objects(b.other, "backup"), x.backup)
		clean()
		b.ok(append([]string{"mv"}, x.args...)...)
		b.same(fmt.Sprint("mv ", x.args), b.objects(b.web, "docs"), x.moved)
		b.same(fmt.Sprint("mv ", x.args, " there"), b.objects(b.other, "backup"), x.removed)
	}

	// With what it says of itself, changed or not.
	clean()
	b.ok("cp", "s3://docs/x/a", "s3://other@backup/a")
	if h := b.other.Get("backup", "a").Header; h.Get("Content-Type") != "text/plain" || h.Get("X-Amz-Meta-By") != "me" {
		t.Errorf("%v", h)
	}
	b.ok("cp", "-type", "text/html", "-meta", "by=", "-meta", "new=1", "s3://docs/x/a", "s3://docs/x/a")
	if h := b.web.Get("docs", "x/a").Header; h.Get("Content-Type") != "text/html" || h.Get("X-Amz-Meta-New") != "1" || h.Get("X-Amz-Meta-By") != "" {
		t.Errorf("%v", h)
	}

	b.bad(exitFailed, "it is the same object", "cp", "s3://docs/x/a", "s3://docs/x/a")
	b.bad(exitFailed, "it is the same object", "mv", "-type", "a/b", "s3://docs/x/a", "s3://docs/x/a")
	b.same("onto itself", string(b.web.Get("docs", "x/a").Data), "A")
	b.bad(exitUsage, "is inside of", "mv", "-r", "s3://docs/x", "s3://docs/x/new")
	b.bad(exitUsage, "is inside of", "cp", "-r", "s3://docs", "s3://docs/all")
	b.bad(exitUsage, "files are for put and get", "cp", "a.txt", "s3://docs/")
	b.bad(exitUsage, "files are for put and get", "mv", "s3://docs/x/a", "a.txt")
	b.bad(exitUsage, "has to end in a slash", "cp", "s3://docs/x/a", "s3://docs/x/b", "s3://docs/z")
	b.bad(exitUsage, "would be the same object", "mv", "s3://docs/x/a", "s3://docs/y/a", "s3://docs/z/")
	b.bad(exitUsage, "say it with -force", "mv", "-r", "s3://docs", "s3://photos")
	b.bad(exitFailed, "there is nothing in", "mv", "-r", "s3://docs/nope", "s3://docs/z")
	b.bad(exitFailed, "404", "mv", "s3://docs/nope", "s3://docs/z")
	b.bad(exitFailed, "no profile", "cp", "s3://docs/x/a", "s3://nope@docs/z")

	b.ok("mv", "-r", "-force", "s3://docs", "s3://photos")
	if b.objects(b.web, "docs") != "" || len(b.web.Keys("photos")) != 4 {
		t.Errorf("%s", b.objects(b.web, "photos"))
	}

	// A folder made as an object goes with it, or away when it has no name there.
	clean()
	b.set(b.web, "docs", "f/=", "f/1=1", "f/g/=")
	b.ok("mv", "-r", "s3://docs/f", "s3://other@backup")
	b.same("folders", b.objects(b.other, "backup"), "1=1 g/=")
	if b.web.Get("docs", "f/") != nil {
		t.Error("the folder is still there")
	}

	// One that would land on others that have not moved yet.
	clean()
	b.set(b.web, "docs", "n/n/1=deep", "n/n/n/1=deeper")
	b.bad(exitFailed, "among the ones that are being taken", "mv", "-r", "s3://docs/n/n", "s3://docs/n")
	if string(b.web.Get("docs", "n/1").Data) != "deep" || string(b.web.Get("docs", "n/n/n/1").Data) != "deeper" {
		t.Errorf("%s", b.objects(b.web, "docs"))
	}
}

func TestRemove(t *testing.T) {
	b := newBench(t)
	b.web.PageSize = 2
	fill := func() { b.set(b.web, "docs", "a=1", "b=2", "x/1.txt=1", "x/2.tmp=2", "x/s/3.tmp=3", "x-ray=4", "x=5") }
	fill()
	out := b.ok("rm", "s3://docs/a", "s3://docs/b")
	if !strings.Contains(out, "s3://docs/a  (deleted)\n") {
		t.Error(out)
	}
	b.same("two", b.objects(b.web, "docs"), "x=5 x-ray=4 x/1.txt=1 x/2.tmp=2 x/s/3.tmp=3")

	// What is not there is an error, and the rest is deleted.
	fill()
	b.bad(exitFailed, "jas3tool: rm s3://docs/nope: HEAD", "rm", "s3://docs/a", "s3://docs/nope")
	if b.web.Get("docs", "a") != nil {
		t.Error("it was not deleted")
	}
	b.web.Requests()
	b.ok("rm", "-force", "s3://docs/b", "s3://docs/nope")
	if n := len(b.web.Requests()); n != 1 || b.web.Get("docs", "b") != nil {
		t.Errorf("%d requests", n)
	}

	fill()
	b.ok("rm", "-r", "-dry-run", "s3://docs/x")
	b.ok("rm", "-r", "-include", "*.tmp", "s3://docs/x")
	b.same("by pattern", b.objects(b.web, "docs"), "a=1 b=2 x=5 x-ray=4 x/1.txt=1")
	b.ok("rm", "-r", "s3://docs/x")
	b.same("a folder, and only it", b.objects(b.web, "docs"), "a=1 b=2 x=5 x-ray=4")
	b.bad(exitFailed, "there is nothing in s3://docs/x/", "rm", "-r", "s3://docs/x")

	b.bad(exitUsage, "say it with -force", "rm", "-r", "s3://docs")
	b.bad(exitUsage, "say it with -force", "rm", "-r", "s3://docs/")
	b.bad(exitUsage, "is a bucket", "rm", "s3://docs")
	b.bad(exitUsage, "has no bucket", "rm", "-r", "-force", "s3://")
	b.same("nothing was lost", b.objects(b.web, "docs"), "a=1 b=2 x=5 x-ray=4")
	b.ok("rm", "-r", "-force", "s3://docs")
	b.same("everything", b.objects(b.web, "docs"), "")

	// From what another command wrote, of several stores at once.
	fill()
	b.set(b.other, "backup", "o=1", "p=2")
	list := b.ok("ls", "-r", "-names", "s3://docs/x/", "s3://other@backup")
	code, _, errs := b.input("\ufeff"+strings.ReplaceAll(list, "\n", "\r\n"), "rm", "-from", "-")
	if code != exitOK {
		t.Error(errs)
	}
	b.same("from a list", b.objects(b.web, "docs")+b.objects(b.other, "backup"), "a=1 b=2 x=5 x-ray=4")
	b.write("list", "s3://docs/a\n\n"+`{"type":"object","address":"s3://docs/b","size":1}`)
	b.ok("rm", "-from", "list", "s3://docs/x")
	b.same("from a file", b.objects(b.web, "docs"), "x-ray=4")
	b.write("list", `{"type":"total"}`)
	b.bad(exitFailed, "line 1 of list", "rm", "-from", "list")
	b.write("list", "\n")
	b.bad(exitFailed, "there is nothing in list", "rm", "-from", "list")

	b.set(b.web, "docs", "locked/1=1", "locked/2=2")
	r := b.records(b.bad(exitFailed, "", "rm", "-r", "-json", "s3://docs/locked"))
	if len(r) != 3 || r[0]["state"] != "failed" || r[2]["failed"] != 2.0 {
		t.Errorf("%v", r)
	}
}

// What is deleted or replaced where the bucket keeps versions is still there.
func TestVersions(t *testing.T) {
	b := newBench(t)
	b.web.Versioned = true
	b.web.PageSize = 3
	b.set(b.web, "docs", "a=one", "a=two", "b=B", "dir/1=1", "dir/2=2", "dir/sub/3=3")
	ids := func(address string) (out []string) {
		for _, r := range b.records(b.ok("ls", "-versions", "-json", address)) {
			out = append(out, fmt.Sprint(r["version_id"]))
		}
		return out
	}

	// Deleted, and told that it is not gone.
	code, _, errs := b.input("", "rm", "s3://docs/a")
	if code != exitOK || !strings.Contains(errs, "s3://docs/ keeps versions") {
		t.Errorf("%d %s", code, errs)
	}
	if _, _, errs := b.input("", "rm", "-r", "-q", "s3://docs/dir"); errs != "" {
		t.Errorf("not so quiet: %s", errs)
	}
	b.same("what there is", b.ok("ls", "-r", "-names", "s3://docs"), "s3://docs/b\n")
	b.same("how much", b.ok("du", "s3://docs"), "             1          1  s3://docs/\n")
	b.same("how much with what there was", b.ok("du", "-versions", "s3://docs"), "            10          6  s3://docs/\n")

	out := b.ok("ls", "-versions", "s3://docs")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 5 || !strings.Contains(lines[0], "       DELETED  a  (version ") || !strings.Contains(lines[1], "             3  a  (version ") ||
		!strings.Contains(lines[3], "  b  (version ") || !strings.HasSuffix(lines[4], "           DIR  dir/") {
		t.Errorf("%s", out)
	}
	r := b.records(b.ok("ls", "-versions", "-json", "s3://docs/a"))
	if len(r) != 3 || r[0]["deleted"] != true || r[0]["latest"] != true || r[0]["size"] != nil || r[1]["deleted"] != nil || r[1]["latest"] != nil || r[1]["size"] != 3.0 || r[2]["type"] != "version" {
		t.Errorf("%v", r)
	}
	b.same("by pattern", strings.Join(strings.Fields(b.ok("ls", "-versions", "-r", "-exclude", "*", "s3://docs")), " "), "")

	// An old one can be read, linked to and copied.
	two, one := ids("s3://docs/a")[1], ids("s3://docs/a")[2]
	b.same("an old one", b.ok("cat", "-version", one, "s3://docs/a"), "one")
	b.ok("get", "-version", two, "s3://docs/a", "old")
	b.same("into a file", b.files(), "old=two")
	if out := b.ok("stat", "-version", one, "s3://docs/a"); !strings.Contains(out, "  version               "+one+"\n") {
		t.Error(out)
	}
	resp, err := http.Get(strings.TrimSpace(b.ok("url", "-version", one, "s3://docs/a")))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	b.same("with a link", string(raw), "one")
	b.ok("cp", "-version", one, "s3://docs/a", "s3://docs/a")
	b.same("the last one again", b.ok("cat", "s3://docs/a"), "one")
	b.ok("cp", "-version", two, "-type", "x/y", "s3://docs/a", "s3://other@backup/a")
	b.same("to another store", b.objects(b.other, "backup"), "a=two")

	b.bad(exitFailed, "404", "cat", "-version", "nope", "s3://docs/a")
	b.bad(exitFailed, "405", "cat", "-version", ids("s3://docs/a")[1], "s3://docs/a")
	b.bad(exitFailed, "there is no such version", "rm", "-version", "nope", "s3://docs/a")
	b.bad(exitFailed, "there is no such version", "rm", "-version", one, "s3://docs/b")
	b.bad(exitUsage, "-version is for one object", "cat", "-version", one, "s3://docs/a", "s3://docs/b")
	b.bad(exitUsage, "-version is for one object", "cat", "-version", one)
	b.bad(exitUsage, "-version is for one object", "rm", "-r", "-version", one, "s3://docs/a")
	b.bad(exitUsage, "it takes -json", "ls", "-versions", "-names", "s3://docs")
	b.bad(exitUsage, "is already a version", "rm", "-versions", "-version", one, "s3://docs/a")

	// What was deleted comes back, once or twice deleted, and the rest is left alone.
	b.web.Mark("docs", "dir/1")
	b.ok("undelete", "-r", "-dry-run", "s3://docs/")
	b.same("not yet", b.ok("ls", "-names", "-r", "s3://docs/dir/"), "")
	if out := b.ok("undelete", "-r", "-exclude", "sub/", "s3://docs/dir"); !strings.Contains(out, "s3://docs/dir/1  (version ") || !strings.Contains(out, "  (back)\n") {
		t.Error(out)
	}
	b.same("back", b.objects(b.web, "docs"), "a=one b=B dir/1=1 dir/2=2")
	b.ok("undelete", "s3://docs/dir/sub/3")
	b.same("one more", b.ok("cat", "s3://docs/dir/sub/3"), "3")
	b.bad(exitFailed, "undelete s3://docs/dir/sub/3: nothing was deleted there", "undelete", "s3://docs/dir/sub/3")
	b.bad(exitFailed, "nothing was deleted there", "undelete", "-r", "s3://docs/nope")
	b.bad(exitUsage, "it takes -r", "undelete", "s3://docs")
	if r := b.records(b.bad(exitFailed, "", "undelete", "-json", "s3://docs/b")); len(r) != 2 || r[0]["op"] != "undelete" || r[0]["state"] != "failed" || r[1]["failed"] != 1.0 {
		t.Errorf("%v", r)
	}

	// One version is deleted for good, and the others stay.
	b.ok("rm", "-version", ids("s3://docs/a")[0], "s3://docs/a")
	if n := len(ids("s3://docs/a")); n != 3 {
		t.Errorf("there are %d", n)
	}
	b.ok("rm", "-version", ids("s3://docs/a")[0], "s3://docs/a") // the mark: it was deleted, and no longer is
	b.same("without the mark", b.ok("cat", "s3://docs/a"), "two")

	// The list of versions is also a list of arguments, and each one is what it says.
	var old []string
	for line := range strings.Lines(b.ok("ls", "-versions", "-json", "s3://docs/a")) {
		if !strings.Contains(line, `"latest":true`) {
			old = append(old, line)
		}
	}
	if code, out, errs := b.input(strings.Join(old, ""), "rm", "-from", "-"); code != exitOK || !strings.Contains(out, "s3://docs/a  (version "+one+")  (deleted)") {
		t.Errorf("%d %s %s", code, out, errs)
	}
	b.same("only the last one", strings.Join(ids("s3://docs/a"), " "), two)
	// The version that stat says is the one there is: deleting it is deleting the object.
	if code, _, errs := b.input(b.ok("stat", "-json", "s3://docs/a"), "rm", "-from", "-"); code != exitOK {
		t.Error(errs)
	}
	b.same("marked", b.ok("cat", "-version", two, "s3://docs/a"), "two")

	// All of them, for good. With a name, only the ones of that name.
	b.set(b.web, "docs", "dir/1-and-more=x")
	b.ok("rm", "-versions", "s3://docs/dir/1")
	b.same("of one", b.ok("ls", "-versions", "s3://docs/dir/1", "-json", "-exclude", "1-and-more"), "")
	b.same("the others", b.ok("cat", "s3://docs/dir/1-and-more"), "x")
	b.bad(exitFailed, "there is nothing in s3://docs/dir/1", "rm", "-versions", "s3://docs/dir/1")
	b.bad(exitUsage, "say it with -force", "rm", "-versions", "-r", "s3://docs")
	b.ok("rm", "-versions", "-r", "s3://docs/dir")
	b.ok("rm", "-versions", "-r", "-force", "-dry-run", "s3://docs")
	if b.web.Versions("docs") == 0 {
		t.Error("it was not to do it")
	}
	b.ok("rm", "-versions", "-r", "-force", "s3://docs")
	if n := b.web.Versions("docs"); n != 0 {
		t.Errorf("%d are left", n)
	}
	b.same("nothing", b.ok("ls", "-versions", "-r", "s3://docs"), "")
}

// Where the bucket keeps no versions, each object has one.
func TestNoVersions(t *testing.T) {
	b := newBench(t)
	b.set(b.web, "docs", "a=1", "b=2")
	if out := b.ok("ls", "-versions", "s3://docs"); strings.Count(out, "  (version null)\n") != 2 {
		t.Error(out)
	}
	if _, _, errs := b.input("", "rm", "s3://docs/a"); strings.Contains(errs, "versions") {
		t.Error(errs)
	}
	b.bad(exitFailed, "nothing was deleted there", "undelete", "s3://docs/a")
	b.ok("rm", "-versions", "s3://docs/b")
	b.same("nothing", b.objects(b.web, "docs"), "")
}

// Names of files can be like JSON.
func TestFromForFiles(t *testing.T) {
	b := newBench(t)
	b.write("{1}.txt", "x")
	if code, _, errs := b.input("{1}.txt\n", "put", "-from", "-", "s3://docs/"); code != exitOK {
		t.Error(errs)
	}
	b.same("put", b.objects(b.web, "docs"), "{1}.txt=x")
}

// The last argument is still where things go when the others come from a list.
func TestFromWithPlace(t *testing.T) {
	b := newBench(t)
	b.set(b.web, "docs", "x/a=A", "x/b=B")
	for _, args := range [][]string{{"get", "-from", "-", "dir/"}, {"cp", "-from", "-", "s3://docs/y/"}, {"mv", "s3://docs/z/", "-from", "-"}} {
		if code, out, errs := b.input("s3://docs/x/a\ns3://docs/x/b\n", args...); code != exitOK {
			t.Errorf("%q: %s%s", args, out, errs)
		}
	}
	b.same("read", b.files(), "dir/a=A dir/b=B")
	b.same("copied and moved", b.objects(b.web, "docs"), "y/a=A y/b=B z/a=A z/b=B")
}

func TestURL(t *testing.T) {
	b := newBench(t)
	b.set(b.web, "docs", "a b.txt=hello")
	ask := func(method, link, body string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequest(method, strings.TrimSpace(link), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(raw)
	}
	if code, h, body := ask("GET", b.ok("url", "-save-as", "x.txt", "s3://docs/a b.txt"), ""); code != 200 || body != "hello" || !strings.Contains(h.Get("Content-Disposition"), "x.txt") {
		t.Errorf("%d %v %s", code, h, body)
	}
	if code, _, body := ask("PUT", b.ok("url", "-put", "-expires", "1d12h", "s3://docs/new"), "data"); code != 200 || string(b.web.Get("docs", "new").Data) != "data" {
		t.Errorf("%d %s", code, body)
	}
	b.same("public", b.ok("url", "-public", "s3://docs/a b.txt"), b.web.URL+"/docs/a%20b.txt\n")
	r := b.records(b.ok("url", "-json", "-expires", "2h", "s3://docs/new"))
	until, err := time.Parse(time.RFC3339, fmt.Sprint(r[0]["expires"]))
	if left := time.Until(until); err != nil || left < 119*time.Minute || left > 2*time.Hour {
		t.Errorf("%v, %v", r, err)
	}
	b.bad(exitFailed, "seven days", "url", "-expires", "8d", "s3://docs/new")
	for _, bad := range []string{"x", "5", "-1h", "xd", "0h"} {
		b.bad(exitUsage, "duration", "url", "-expires", bad, "s3://docs/new")
	}
}

func TestUploads(t *testing.T) {
	b := newBench(t)
	b.write("big", strings.Repeat("x", 6<<20))
	put := func(to string, more ...string) []string {
		return append([]string{"put", "-resume", "-jobs", "1", "-part-size", "5M", "big", to}, more...)
	}
	// interrupted is what happens with Ctrl+C when some parts have been stored.
	interrupted := func(parts int32, args []string) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var n atomic.Int32
		b.web.Misbehave(func(r *http.Request) *s3test.Fault {
			if r.Method == "PUT" && n.Add(1) > parts {
				cancel()
				return &s3test.Fault{Delay: 50 * time.Millisecond, Hang: true}
			}
			return nil
		})
		defer b.web.Misbehave(nil)
		var out, errs bytes.Buffer
		if code := run(ctx, args, nil, &out, &errs); code != exitInterrupted || !strings.Contains(errs.String(), "jas3tool: interrupted") {
			t.Errorf("%d: %s%s", code, &out, &errs)
		}
	}
	interrupted(1, put("s3://docs/x/big"))
	if out := b.ok("uploads", "s3://docs"); !strings.Contains(out, "s3://docs/x/big\n") {
		t.Error(out)
	}
	r := b.records(b.ok("uploads", "-json", "s3://docs/x/"))
	if len(r) != 1 || r[0]["type"] != "upload" || r[0]["upload_id"] == "" || r[0]["created"] == nil {
		t.Errorf("%v", r)
	}
	b.same("not so old", b.ok("uploads", "-older", "1h", "-abort", "s3://docs"), "")
	r = b.records(b.ok(put("s3://docs/x/big", "-json")...))
	if r[0]["state"] != "done" || r[0]["reused"] != float64(5<<20) || b.web.Uploads("docs") != 0 {
		t.Errorf("%v", r)
	}
	// Without -resume nothing is left behind.
	interrupted(1, []string{"put", "-part-size", "5M", "big", "s3://docs/y"})
	b.same("what was left", b.ok("uploads", "s3://docs"), "")
	interrupted(0, put("s3://docs/y"))
	if out := b.ok("uploads", "-abort", "s3://docs"); !strings.Contains(out, "s3://docs/y  given up") || b.web.Uploads("docs") != 0 {
		t.Errorf("%d left: %s", b.web.Uploads("docs"), out)
	}
}

func TestProfiles(t *testing.T) {
	b := newBench(t)
	out := b.ok("profiles")
	if !strings.Contains(out, "keys in the file\n") || !strings.Contains(out, "keys in the file and the variable TEST_OTHER_SECRET\n") {
		t.Error(out)
	}
	for _, s := range []string{out, b.ok("profiles", "-json"), b.ok("profiles", "-check")} {
		if strings.Contains(s, b.web.SecretKey) || strings.Contains(s, b.web.AccessKey) {
			t.Errorf("it shows a key: %s", s)
		}
	}
	if r := b.records(b.ok("profiles", "-check", "-json")); len(r) != 2 || r[0]["name"] != "web" || r[0]["check"] != "good" {
		t.Errorf("%v", r)
	}
	b.web.Misbehave(func(*http.Request) *s3test.Fault { return &s3test.Fault{Status: 403, Code: "AccessDenied"} })
	if out := b.ok("profiles", "-check", "-profile", "web"); !strings.Contains(out, "good, but not for listing buckets") || strings.Contains(out, "other") {
		t.Error(out)
	}
	b.bad(exitFailed, "s3://bucket", "ls")
	t.Setenv("TEST_OTHER_SECRET", "wrong")
	if out := b.bad(exitFailed, "", "profiles", "-check"); !strings.Contains(out, "bad: ") || !strings.Contains(out, "SignatureDoesNotMatch") {
		t.Error(out)
	}
	t.Setenv("TEST_OTHER_SECRET", "")
	b.bad(exitFailed, `profile "other": secret_key: environment variable TEST_OTHER_SECRET is not set`, "ls", "s3://other@")
}

func TestWhichProfile(t *testing.T) {
	b := newBench(t)
	b.same("the variable", b.ok("ls", "-names"), "s3://docs/\ns3://photos/\n")
	b.same("the flag", b.ok("ls", "-names", "-profile", "other"), "s3://backup/\n")
	b.same("the address", b.ok("ls", "-names", "-profile", "web", "s3://other@"), "s3://other@backup/\n")
	t.Setenv(envProfile, "")
	b.bad(exitUsage, "there are web, other", "ls")
	b.bad(exitFailed, `has no profile "nope"`, "ls", "-profile", "nope")

	file := filepath.Join(b.dir, "one.json")
	b.write(file, fmt.Sprintf(`{"only": {"endpoint": %q, "region": %q, "path_style": true, "access_key": %q, "secret_key": %q}}`, b.other.URL, b.other.Region, b.other.AccessKey, b.other.SecretKey))
	b.same("the only one", b.ok("ls", "-names", "-credentials", file), "s3://backup/\n")

	t.Setenv(envEndpoint, b.web.URL)
	t.Setenv(envRegion, b.web.Region)
	t.Setenv(envPathStyle, "true")
	t.Setenv(envAccessKey, b.web.AccessKey)
	t.Setenv(envSecretKey, b.web.SecretKey)
	b.same("the environment", b.ok("ls", "-names"), "s3://docs/\ns3://photos/\n")
	b.same("a file that was asked for", b.ok("ls", "-names", "-credentials", file), "s3://backup/\n")
	t.Setenv(envPathStyle, "maybe")
	b.bad(exitFailed, envPathStyle, "ls")

	t.Setenv(envEndpoint, "")
	t.Setenv(envCredentials, filepath.Join(b.dir, "nope.json"))
	b.bad(exitFailed, "nope.json", "ls")
	t.Setenv(envCredentials, "")
	t.Setenv("AppData", b.dir)
	t.Setenv("XDG_CONFIG_HOME", b.dir)
	t.Setenv("HOME", b.dir)
	b.bad(exitFailed, "there is no credentials file at", "ls")
}

func TestFlagsAnywhere(t *testing.T) {
	b := newBench(t)
	b.write("-r", "dash")
	b.write("a", "A")
	b.ok("put", "a", "-type", "x/y", "s3://docs/1", "-q")
	b.ok("put", "-type", "x/y", "--", "-r", "s3://docs/2")
	b.same("both", b.objects(b.web, "docs"), "1=A 2=dash")
	if b.web.Get("docs", "1").Header.Get("Content-Type") != "x/y" {
		t.Error("the flag in the middle was lost")
	}
	b.bad(exitUsage, "a size is like", "put", "-limit", "fast", "a", "s3://docs/")
	b.bad(exitUsage, "5 MiB", "put", "-part-size", "1M", "a", "s3://docs/")
	b.bad(exitUsage, "too low", "put", "-limit", "1K", "a", "s3://docs/")
	b.bad(exitUsage, "matches nothing", "ls", "-include", "/", "s3://docs")
}

func TestVerbose(t *testing.T) {
	b := newBench(t)
	b.set(b.web, "docs", "a=1")
	_, out, errs := b.input("", "cat", "-v", "s3://docs/a")
	if out != "1" || !strings.Contains(errs, "GET "+b.web.URL+"/docs/a: 200 OK, ") || strings.Contains(errs, "Signature") {
		t.Errorf("%s %s", out, errs)
	}
}

// When the keys are wrong, or the bucket is not there, it is said once.
func TestHopeless(t *testing.T) {
	b := newBench(t)
	for i := range 100 {
		b.write(fmt.Sprintf("dir/%d", i), "x")
	}
	b.web.Requests()
	code, _, errs := b.input("", "put", "-r", "-jobs", "4", "dir", "s3://nope")
	if n := strings.Count(errs, "NoSuchBucket"); code != exitFailed || n < 1 || n > 4 || len(b.web.Requests()) > 8 {
		t.Errorf("said %d times: %s", n, errs)
	}
}

type closedPipe struct{ n int }

func (w *closedPipe) Write(p []byte) (int, error) {
	if w.n -= len(p); w.n < 0 {
		return 0, errors.New("broken pipe")
	}
	return len(p), nil
}

// When nobody reads any more, it stops.
func TestNobodyReads(t *testing.T) {
	b := newBench(t)
	for i := range 3000 {
		b.web.Set("docs", fmt.Sprintf("%05d", i), nil, nil)
	}
	b.web.PageSize = 100
	b.web.Requests()
	var errs bytes.Buffer
	if code := run(context.Background(), []string{"ls", "s3://docs"}, nil, &closedPipe{1000}, &errs); code != exitFailed || errs.Len() > 0 {
		t.Errorf("%d: %s", code, &errs)
	}
	if n := len(b.web.Requests()); n > 5 {
		t.Errorf("it went on for %d requests", n)
	}
}

// The line that says how things go is there only when errors go to a terminal, and the
// other tests write to buffers. The null device is a character device, as a terminal
// is, and takes the place of one.
func TestStatusLine(t *testing.T) {
	b := newBench(t)
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if !newPrinter(io.Discard, null, func(error) {}).live {
		t.Skip("the null device is not a character device here")
	}
	b.set(b.web, "docs", "a=1", "b=2", "x/1.txt=1", "x/2.txt=2")
	b.write("up/c.txt", "3")
	for _, args := range [][]string{
		{"get", "-r", "s3://docs/x/", "down"},
		{"put", "-r", "up", "s3://docs/up/"},
		{"cp", "s3://docs/a", "s3://docs/a2"},
		{"mv", "s3://docs/a2", "s3://other@backup/a2"},
		{"rm", "s3://docs/a"},
		{"rm", "-r", "s3://docs/x/"},
	} {
		var out bytes.Buffer
		if code := run(context.Background(), args, strings.NewReader(""), &out, null); code != exitOK {
			t.Errorf("%q ended with %d: %s", args, code, &out)
		}
	}
	b.same("docs", b.objects(b.web, "docs"), "b=2 up/c.txt=3")
	b.same("backup", b.objects(b.other, "backup"), "a2=1")
	b.same("files", b.files(), "down/1.txt=1 down/2.txt=2 up/c.txt=3")
}

func TestSizes(t *testing.T) {
	for in, want := range map[string]int64{"1048576": 1 << 20, "64M": 64 << 20, "64MiB": 64 << 20, "64mb": 64 << 20, "1.5G": 3 << 29, "2 k": 2048, "1T": 1 << 40, "10b": 10} {
		var n size
		if err := n.Set(in); err != nil || int64(n) != want {
			t.Errorf("%s: %d, %v", in, n, err)
		}
	}
	for _, bad := range []string{"", "M", "x", "-1", "0", "1X", "1MM", "1e300", "NaN"} {
		var n size
		if err := n.Set(bad); err == nil {
			t.Errorf("%q is %d", bad, n)
		}
	}
}
