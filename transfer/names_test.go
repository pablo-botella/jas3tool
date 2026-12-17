package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestPlace(t *testing.T) {
	dir := t.TempDir()
	f := Folder{Path: dir}
	for _, name := range []string{"a.txt", "a/b/c.txt", "with space/ñ 日本.txt", ".hidden", "a..b", "...x"} {
		got, err := f.Place(name)
		if want := filepath.Join(dir, filepath.FromSlash(name)); err != nil || got != want {
			t.Errorf("%q: %q, %v", name, got, err)
		}
	}
	bad := []string{"", "/etc/passwd", "../x", "a/../../x", "a//b", "a/./b", "a/", "x\x00y"}
	if runtime.GOOS == "windows" {
		bad = append(bad, `a\b`, `..\x`, "C:/x", "c:x", "a:b", "nul", "sub/CON", "com1", "what?", "a*b", "a|b", `a"b`, "<x>", "dot.", "space ", "folder./x", "folder /x", "line\nbreak")
	}
	for _, name := range bad {
		if got, err := f.Place(name); err == nil {
			t.Errorf("%q goes to %q", name, got)
		}
	}

	// Two names that are the same file here.
	f = Folder{Path: dir}
	first, err := f.Place("Dir/ÁÉ.txt")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := f.Place("Dir/ÁÉ.txt"); err != nil || again != first {
		t.Errorf("the same one again: %q, %v", again, err)
	}
	_, err = f.Place("dir/áé.TXT")
	if same := runtime.GOOS == "windows" || runtime.GOOS == "darwin"; same != (err != nil) {
		t.Errorf("names that only differ in case: %v", err)
	}
}

func TestFiles(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "a.txt"), "1")
	write(filepath.Join(dir, "sub", "b c.txt"), "22")
	write(filepath.Join(dir, "sub", "deep", "ñ.txt"), "333")
	write(filepath.Join(outside, "x.txt"), "4444")
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o777); err != nil {
		t.Fatal(err)
	}
	want := []string{"a.txt 1", "sub/b c.txt 2", "sub/deep/ñ.txt 3"}
	linked := os.Symlink(filepath.Join(outside, "x.txt"), filepath.Join(dir, "link to a file.txt")) == nil
	if linked {
		want = []string{"a.txt 1", "link to a file.txt 4", "sub/b c.txt 2", "sub/deep/ñ.txt 3"}
		os.Symlink(outside, filepath.Join(dir, "link to a folder"))
		os.Symlink(filepath.Join(outside, "nope"), filepath.Join(dir, "link to nothing"))
	}
	var got, left []string
	for f, err := range Files(dir) {
		if err != nil {
			left = append(left, f.Name)
			if f.Name == "link to a folder" && !errors.Is(err, ErrNotFollowed) || f.Name == "link to nothing" && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: %v", f.Name, err)
			}
			continue
		}
		got = append(got, f.Name+" "+string('0'+byte(f.Size)))
		if f.Path != filepath.Join(dir, filepath.FromSlash(f.Name)) || f.Modified.IsZero() {
			t.Errorf("%+v", f)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	if linked && !slices.Equal(left, []string{"link to a folder", "link to nothing"}) {
		t.Errorf("left out: %q", left)
	}
	n := 0
	for range Files(dir) {
		if n++; n == 2 {
			break
		}
	}
	if n != 2 {
		t.Errorf("it went on until %d", n)
	}
	n = 0
	for _, err := range Files(filepath.Join(dir, "nope")) {
		if n++; !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%v", err)
		}
	}
	if n != 1 {
		t.Errorf("a folder that is not there gives %d things", n)
	}
}

func TestTypeOf(t *testing.T) {
	utf8Text, latin := []byte("año"), []byte("a\xf1o")
	for _, x := range []struct {
		head  []byte
		names []string
		want  string
	}{
		{utf8Text, []string{"x.txt"}, "text/plain; charset=utf-8"},
		{latin, []string{"x.txt"}, "text/plain"},
		{nil, []string{"index.HTML"}, "text/html; charset=utf-8"},
		{utf8Text, []string{"app.js"}, "text/javascript; charset=utf-8"},
		{nil, []string{"a.json"}, "application/json"},
		{nil, []string{"a/b.c/photo.JPG"}, "image/jpeg"},
		{nil, []string{"avatars/1234", `C:\photos.old\me.png`}, "image/png"},
		{nil, []string{"index.html", "x.txt"}, "text/html; charset=utf-8"},
		{nil, []string{"a.b/noextension"}, "application/octet-stream"},
		{nil, []string{"x.nobodyknowsthis"}, "application/octet-stream"},
		{nil, nil, "application/octet-stream"},
	} {
		if got := TypeOf(x.head, x.names...); got != x.want {
			t.Errorf("%q: %s, want %s", x.names, got, x.want)
		}
	}
	// What is looked at can end in the middle of a character.
	for cut := range 4 {
		long := strings.Repeat("x", lookAt-cut) + "🎉🎉"
		if got := TypeOf([]byte(long[:lookAt]), "x.txt"); got != "text/plain; charset=utf-8" {
			t.Errorf("cut at %d: %s", cut, got)
		}
	}
	if got := TypeOf([]byte(strings.Repeat("x", lookAt-1)+"\xf1"), "x.txt"); got == "text/plain" {
		t.Log("a byte at the end that could be the beginning of a character gets the benefit of the doubt")
	}
}
