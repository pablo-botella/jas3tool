package transfer

import "testing"

func TestFilter(t *testing.T) {
	for _, x := range []struct {
		include, exclude []string
		yes, no          []string
	}{
		{nil, nil, []string{"a", "a/b.c", ""}, nil},
		{[]string{"*.jpg"}, nil, []string{"a.jpg", "x/y/b.jpg", "album.jpg/notes.txt"}, []string{"a.JPG", "a.jpg.txt", "jpg"}},
		{nil, []string{"*.tmp", ".git"}, []string{"a.txt", "gitx/.gitignore"}, []string{"a.tmp", "x/b.tmp", ".git/config", "sub/.git/HEAD", ".git"}},
		{nil, []string{"build/"}, []string{"build", "x/build", "rebuild/x"}, []string{"build/x", "x/build/y/z"}},
		{[]string{"docs/*.md"}, nil, []string{"docs/a.md", "docs/x.md/y"}, []string{"docs/old/a.md", "x/docs/a.md", "a.md"}},
		{[]string{"docs/**.md"}, nil, []string{"docs/a.md", "docs/old/a.md"}, []string{"x/docs/a.md"}},
		{nil, []string{"/docs"}, []string{"a"}, []string{"docs", "docs/a"}},
		{nil, []string{"a/b"}, []string{"a/bc", "x/a/b", "a/c"}, []string{"a/b", "a/b/c/d"}},
		{[]string{"*.txt"}, []string{"old/"}, []string{"a.txt", "new/a.txt"}, []string{"old/a.txt", "a.md"}},
		{[]string{"a?c"}, nil, []string{"abc", "añc"}, []string{"ac", "abbc", "a/c"}},
		{[]string{"a.c+(x)[y]"}, nil, []string{"a.c+(x)[y]"}, []string{"abc+(x)[y]", "a.c+(x)y"}},
		{[]string{"**"}, nil, []string{"a", "a/b\nc"}, nil},
	} {
		f, err := NewFilter(x.include, x.exclude)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range x.yes {
			if !f.Match(name) {
				t.Errorf("include %q, exclude %q: %q is out", x.include, x.exclude, name)
			}
		}
		for _, name := range x.no {
			if f.Match(name) {
				t.Errorf("include %q, exclude %q: %q is in", x.include, x.exclude, name)
			}
		}
	}
	if !(*Filter)(nil).Match("x") {
		t.Error("no filter takes nothing")
	}
	for _, bad := range []string{"", "/"} {
		if _, err := NewFilter(nil, []string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
