package transfer

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/s3test"
)

var said = http.Header{"Content-Type": {"text/html"}, "Cache-Control": {"max-age=9"}, "X-Amz-Meta-Author": {"somebody"}}

func sameHeaders(h http.Header) bool {
	return h.Get("Content-Type") == "text/html" && h.Get("Cache-Control") == "max-age=9" && h.Get("X-Amz-Meta-Author") == "somebody"
}

// A copy is the same thing and says the same of itself, whoever makes it and whatever
// its size.
func TestCopy(t *testing.T) {
	srv, other := store(t, "a", "b"), store(t, "z")
	srv.MinPart, other.MinPart = 1000, 1000
	c, z := client(t, srv), client(t, other)
	for _, x := range []struct {
		name    string
		to      Object
		wall    bool
		inStore bool
	}{
		{"in the bucket", Object{Client: c, Bucket: "a", Key: "copy of it"}, false, true},
		{"to another bucket", Object{Client: c, Bucket: "b", Key: "x/y"}, false, true},
		{"to another bucket, refused", Object{Client: c, Bucket: "b", Key: "x/y"}, true, false},
		{"to another store", Object{Client: z, Bucket: "z", Key: "x"}, false, false},
	} {
		for _, size := range []int{0, 10, 1000, 1001, 9999} {
			srv.NoCopyAcross = x.wall
			m := mover(t, srv, 1000)
			m.maxCopy = 3000 // above it, the store copies in parts too
			data := noise(size, uint64(size))
			srv.Set("a", "k ñ+", data, said)
			from := Object{Client: c, Bucket: "a", Key: "k ñ+"}
			page, err := c.List(t.Context(), "a", s3client.ListOptions{Prefix: from.Key})
			if err != nil {
				t.Fatal(err)
			}
			for _, listed := range []*s3client.Object{nil, &page.Objects[0]} {
				home := srv
				if x.to.Client == z {
					home = other
				}
				var p track
				res, err := m.Copy(t.Context(), from, x.to, CopyOptions{Progress: p.tell, Listed: listed})
				if err != nil {
					t.Errorf("%s, %d bytes: %v", x.name, size, err)
					continue
				}
				p.ended(t, x.name, int64(size))
				o := home.Get(x.to.Bucket, x.to.Key)
				if !bytes.Equal(o.Data, data) || !sameHeaders(o.Header) || res.InStore != x.inStore || res.Size != int64(size) || res.ETag != o.ETag {
					t.Errorf("%s, %d bytes: %+v, headers %v", x.name, size, res, o.Header)
				}
				if srv.Get("a", from.Key) == nil {
					t.Errorf("%s, %d bytes: the original is gone", x.name, size)
				}
				if home.Uploads(x.to.Bucket) != 0 {
					t.Errorf("%s, %d bytes: an upload was left half way", x.name, size)
				}

				// And then it is moved.
				res, err = m.Move(t.Context(), from, x.to, CopyOptions{Listed: listed})
				if err != nil || res.InStore != x.inStore {
					t.Errorf("%s, %d bytes, moving: %+v, %v", x.name, size, res, err)
				}
				if o := home.Get(x.to.Bucket, x.to.Key); !bytes.Equal(o.Data, data) || !sameHeaders(o.Header) || srv.Get("a", from.Key) != nil {
					t.Errorf("%s, %d bytes: it was not moved", x.name, size)
				}
				srv.Set("a", from.Key, data, said)
			}
		}
	}
}

// Once a store has said that it does not copy between two buckets, it is not asked again.
func TestWallIsRemembered(t *testing.T) {
	srv := store(t, "a", "b")
	srv.NoCopyAcross = true
	m, c := mover(t, srv, 1000), client(t, srv)
	srv.Set("a", "k", []byte("x"), nil)
	asked := func() (n int) {
		for _, r := range srv.Requests() {
			if strings.HasPrefix(r, "PUT") {
				n++
			}
		}
		return n
	}
	for i, want := range []int{2, 1, 1} {
		if _, err := m.Copy(t.Context(), Object{Client: c, Bucket: "a", Key: "k"}, Object{Client: c, Bucket: "b", Key: "k"}, CopyOptions{}); err != nil {
			t.Fatal(err)
		}
		if n := asked(); n != want {
			t.Errorf("copy %d: %d requests, want %d", i+1, n, want)
		}
	}
	if res, err := m.Copy(t.Context(), Object{Client: c, Bucket: "a", Key: "k"}, Object{Client: c, Bucket: "a", Key: "k2"}, CopyOptions{}); err != nil || !res.InStore {
		t.Errorf("inside of the bucket: %+v, %v", res, err)
	}
	// What is really wrong is still said.
	if _, err := m.Copy(t.Context(), Object{Client: c, Bucket: "a", Key: "nope"}, Object{Client: c, Bucket: "b", Key: "k"}, CopyOptions{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
	if _, err := m.Copy(t.Context(), Object{Client: c, Bucket: "a", Key: "k"}, Object{Client: c, Bucket: "nope", Key: "k"}, CopyOptions{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
}

func TestChangeHeaders(t *testing.T) {
	srv := store(t, "a")
	m, c := mover(t, srv, 1000), client(t, srv)
	srv.MinPart = 1000
	m.maxCopy = 3000
	for _, size := range []int{10, 9999} {
		data := noise(size, 1)
		srv.Set("a", "k", data, nil)
		o := Object{Client: c, Bucket: "a", Key: "k"}
		h := s3client.Headers{ContentType: "text/html", CacheControl: "max-age=9", Metadata: map[string]string{"author": "somebody"}}
		if _, err := m.Copy(t.Context(), o, o, CopyOptions{Headers: &h}); err != nil {
			t.Fatal(err)
		}
		if o := srv.Get("a", "k"); !sameHeaders(o.Header) || !bytes.Equal(o.Data, data) {
			t.Errorf("%d bytes: %v", size, o.Header)
		}
	}
}

// Nothing that moves is lost, whatever happens.
func TestMoveNeverLoses(t *testing.T) {
	srv := store(t, "a", "b")
	m, c := mover(t, srv, 1000), client(t, srv)
	data := noise(3500, 1)
	from, to := Object{Client: c, Bucket: "a", Key: "k"}, Object{Client: c, Bucket: "b", Key: "k"}
	old := func() { // as if it had been there for a while
		srv.Set("a", "k", data, nil)
		srv.Get("a", "k").Modified = time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	}
	intact := func(name string) {
		t.Helper()
		if o := srv.Get("a", "k"); o == nil || !bytes.Equal(o.Data, data) {
			t.Errorf("%s: the original is lost", name)
		}
	}

	old()
	if _, err := m.Move(t.Context(), from, from, CopyOptions{Headers: &s3client.Headers{}}); !errors.Is(err, ErrSame) {
		t.Errorf("%v", err)
	}
	intact("onto itself")

	// The same store asked with other keys, and in another style, is still the same.
	again := client(t, srv, func(cfg *s3client.Config) {
		cfg.Attempts = 2
		cfg.Endpoint = strings.Replace(cfg.Endpoint, "http://", "HTTP://", 1) + "/"
	})
	if _, err := m.Move(t.Context(), from, Object{Client: again, Bucket: "a", Key: "k"}, CopyOptions{}); !errors.Is(err, ErrSame) {
		t.Errorf("%v", err)
	}
	intact("onto itself, as somebody else")

	// And under another name there is no knowing until it has been written over.
	alias := client(t, srv, func(cfg *s3client.Config) { cfg.Endpoint = strings.Replace(cfg.Endpoint, "127.0.0.1", "localhost", 1) })
	if _, err := m.Move(t.Context(), from, Object{Client: alias, Bucket: "a", Key: "k"}, CopyOptions{}); !errors.Is(err, ErrChanged) {
		t.Errorf("%v", err)
	}
	intact("onto itself, under another name")

	old()
	srv.Misbehave(func(r *http.Request) *s3test.Fault {
		if r.Method == "DELETE" {
			return &s3test.Fault{Status: 403, Code: "AccessDenied"}
		}
		return nil
	})
	if _, err := m.Move(t.Context(), from, to, CopyOptions{}); !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "copied and not deleted") {
		t.Errorf("%v", err)
	}
	intact("one that cannot be deleted")

	// The copy is not what it should be, or is not there.
	other := store(t, "z")
	z := client(t, other)
	for name, spoil := range map[string]func(){
		"a copy that is gone":  func() { other.Set("z", "k", nil, nil) },
		"a copy that is other": func() { other.Set("z", "k", noise(3500, 2), nil) },
	} {
		old()
		srv.Misbehave(nil)
		other.MinPart = 1000
		other.Misbehave(func(r *http.Request) *s3test.Fault {
			if r.Method == "HEAD" {
				spoil()
			}
			return nil
		})
		if _, err := m.Move(t.Context(), from, Object{Client: z, Bucket: "z", Key: "k"}, CopyOptions{}); err == nil {
			t.Errorf("%s: no error", name)
		}
		intact(name)
	}

	// Somebody replaces the original just after it was copied.
	old()
	other.Misbehave(func(r *http.Request) *s3test.Fault {
		if r.Method == "HEAD" {
			srv.Set("a", "k", []byte("newer"), nil)
		}
		return nil
	})
	if _, err := m.Move(t.Context(), from, Object{Client: z, Bucket: "z", Key: "k"}, CopyOptions{}); !errors.Is(err, ErrChanged) {
		t.Errorf("%v", err)
	}
	if o := srv.Get("a", "k"); o == nil || string(o.Data) != "newer" {
		t.Error("what somebody else wrote is lost")
	}
}

func TestInto(t *testing.T) {
	srv, elsewhere := store(t, "a", "b"), store(t, "a")
	c, e := client(t, srv), client(t, elsewhere)
	again := client(t, srv, func(cfg *s3client.Config) { cfg.AccessKey = "other" })
	for _, x := range []struct {
		from, to Tree
		ok       bool
	}{
		{Tree{c, "a", "x/"}, Tree{c, "a", "y/"}, true},
		{Tree{c, "a", "x/"}, Tree{c, "b", "x/"}, true},
		{Tree{c, "a", "x/"}, Tree{e, "a", "x/"}, true},
		{Tree{c, "a", "x/y/"}, Tree{c, "a", "x/"}, true},
		{Tree{c, "a", "x/"}, Tree{c, "a", "xx/"}, true},
		{Tree{c, "a", "x/"}, Tree{c, "a", "x/"}, false},
		{Tree{c, "a", "x/"}, Tree{again, "a", "x/"}, false},
		{Tree{c, "a", "x/"}, Tree{c, "a", "x/y/"}, false},
		{Tree{c, "a", ""}, Tree{c, "a", "x/"}, false},
	} {
		if _, err := x.from.Into(x.to); (err == nil) != x.ok {
			t.Errorf("%v into %v: %v", x.from, x.to, err)
		}
	}

	place, err := Tree{c, "a", "x/x/"}.Into(Tree{c, "a", "x/"})
	if err != nil {
		t.Fatal(err)
	}
	if o, err := place("x/x/1.txt"); err != nil || o.Key != "x/1.txt" || o.Bucket != "a" {
		t.Errorf("%v, %v", o, err)
	}
	// Taking x/x/x/1.txt out would put it over x/x/1.txt, which may not have moved yet.
	if o, err := place("x/x/x/1.txt"); err == nil {
		t.Errorf("it goes to %v", o)
	}
	if o, err := place("y/1.txt"); err == nil {
		t.Errorf("it goes to %v", o)
	}
	keys := []string{"x/1", "x/y/2", "x/"}
	place, _ = Tree{c, "a", "x/"}.Into(Tree{c, "b", ""})
	var got []string
	for _, k := range keys {
		o, err := place(k)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, o.Key)
	}
	if !slices.Equal(got, []string{"1", "y/2", ""}) {
		t.Errorf("%q", got)
	}
}
