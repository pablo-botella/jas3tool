package s3client_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/s3test"
)

// oddKeys are names that break clients: each character that means something in an
// address, in XML, in a query or in a path, and the ones that mean nothing at all.
var oddKeys = []string{
	"plain.txt", "with space.txt", " leading and trailing ", "a+b", "100%", "a%2Fb", "a&b=c", "q?x=1#frag", "semi;colon:at@",
	"quote'\"", "<xml>&amp;", "back\\slash", "tab\there", "new\nline", "ctrl\x01\x1f", "~tilde", "star*(paren)!", "comma,$",
	"ñandú/año.txt", "日本語/ファイル.txt", "emoji 🎉.png", "/leading/slash", "double//slash", "dots/../up", "./here", "trailing/",
	"a/b/c/d/e/f.txt", "[brackets]{braces}", "pipe|caret^tick`", strings.Repeat("long/", 200) + "end",
}

func client(t *testing.T, srv *s3test.Server, change func(*s3client.Config)) *s3client.Client {
	t.Helper()
	cfg := s3client.Config{Endpoint: srv.URL, Region: srv.Region, PathStyle: true, AccessKey: srv.AccessKey, SecretKey: srv.SecretKey}
	if change != nil {
		change(&cfg)
	}
	c, err := s3client.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func server(t *testing.T, buckets ...string) *s3test.Server {
	t.Helper()
	srv := s3test.New(buckets...)
	t.Cleanup(srv.Close)
	return srv
}

func put(t *testing.T, c *s3client.Client, bucket, key, data string) string {
	t.Helper()
	etag, err := c.Put(t.Context(), bucket, key, strings.NewReader(data), int64(len(data)), s3client.PutOptions{})
	if err != nil {
		t.Fatalf("put %q: %v", key, err)
	}
	return etag
}

func get(t *testing.T, c *s3client.Client, bucket, key string, opt s3client.GetOptions) string {
	t.Helper()
	d, err := c.Get(t.Context(), bucket, key, opt)
	if err != nil {
		t.Fatalf("get %q: %v", key, err)
	}
	defer d.Close()
	raw, err := io.ReadAll(d)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	if int64(len(raw)) != d.Length {
		t.Errorf("get %q: %d bytes, and Length is %d", key, len(raw), d.Length)
	}
	return string(raw)
}

func list(t *testing.T, c *s3client.Client, bucket string, opt s3client.ListOptions) (keys, prefixes []string) {
	t.Helper()
	for page, err := range c.Pages(t.Context(), bucket, opt) {
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Objects {
			keys = append(keys, o.Key)
		}
		prefixes = append(prefixes, page.Prefixes...)
	}
	return keys, prefixes
}

// Every operation, with every odd key, asking in both styles.
func TestOddKeys(t *testing.T) {
	for _, style := range []string{"path", "host"} {
		t.Run(style, func(t *testing.T) {
			srv := server(t, "photos", "copies")
			c := client(t, srv, func(cfg *s3client.Config) {
				if style == "host" {
					cfg.Endpoint, cfg.PathStyle, cfg.HTTPClient = "http://s3.example.test", false, srv.Client()
				}
			})
			for i, key := range oddKeys {
				data := fmt.Sprintf("data %d", i)
				etag := put(t, c, "photos", key, data)
				if o := srv.Get("photos", key); o == nil || string(o.Data) != data {
					t.Fatalf("%q did not arrive as it is; there is %q", key, srv.Keys("photos"))
				}
				info, err := c.Head(t.Context(), "photos", key)
				if err != nil || info.Size != int64(len(data)) || info.ETag != etag || info.Modified.IsZero() {
					t.Errorf("head %q: %+v, %v", key, info, err)
				}
				if got := get(t, c, "photos", key, s3client.GetOptions{}); got != data {
					t.Errorf("get %q: %q", key, got)
				}
				if copied, err := c.Copy(t.Context(), s3client.Source{Bucket: "photos", Key: key, IfMatch: etag}, "copies", key, nil); err != nil || copied != etag {
					t.Errorf("copy %q: %q, %v", key, copied, err)
				}
				link, err := c.Link("photos", key, time.Hour, s3client.LinkOptions{})
				if err != nil {
					t.Fatal(err)
				}
				resp, err := srv.Client().Get(link)
				if err != nil {
					t.Fatal(err)
				}
				if raw, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || string(raw) != data {
					t.Errorf("link to %q: %d %s", key, resp.StatusCode, raw)
				}
				resp.Body.Close()
			}
			want := slices.Sorted(slices.Values(oddKeys))
			if got, _ := list(t, c, "photos", s3client.ListOptions{}); !slices.Equal(got, want) {
				t.Errorf("list: got %q\nwant %q", got, want)
			}
			if failed, err := c.DeleteMany(t.Context(), "photos", oddKeys); err != nil || len(failed) > 0 {
				t.Errorf("delete many: %v, %v", failed, err)
			}
			if left := srv.Keys("photos"); len(left) > 0 {
				t.Errorf("not deleted: %q", left)
			}
			for _, key := range oddKeys {
				if err := c.Delete(t.Context(), "copies", key); err != nil {
					t.Errorf("delete %q: %v", key, err)
				}
			}
			if left := srv.Keys("copies"); len(left) > 0 {
				t.Errorf("not deleted one by one: %q", left)
			}
		})
	}
}

func TestListing(t *testing.T) {
	srv := server(t, "b", "other")
	srv.PageSize = 3
	for _, key := range []string{"a.txt", "dir/1", "dir/2", "dir/sub/3", "dir with space/x", "dir.txt", "z+z/y", "z/1", "z/2"} {
		srv.Set("b", key, []byte(key), nil)
	}
	c := client(t, srv, nil)
	for _, x := range []struct {
		name           string
		opt            s3client.ListOptions
		keys, prefixes []string
	}{
		{"everything", s3client.ListOptions{}, srv.Keys("b"), nil},
		{"as folders", s3client.ListOptions{Delimiter: "/"}, []string{"a.txt", "dir.txt"}, []string{"dir with space/", "dir/", "z+z/", "z/"}},
		{"in a folder", s3client.ListOptions{Delimiter: "/", Prefix: "dir/"}, []string{"dir/1", "dir/2"}, []string{"dir/sub/"}},
		{"by prefix", s3client.ListOptions{Prefix: "dir"}, []string{"dir with space/x", "dir.txt", "dir/1", "dir/2", "dir/sub/3"}, nil},
		{"after one", s3client.ListOptions{StartAfter: "dir/2"}, []string{"dir/sub/3", "z+z/y", "z/1", "z/2"}, nil},
		{"one by one", s3client.ListOptions{Max: 1, Prefix: "z"}, []string{"z+z/y", "z/1", "z/2"}, nil},
		{"nothing", s3client.ListOptions{Prefix: "nope"}, nil, nil},
	} {
		keys, prefixes := list(t, c, "b", x.opt)
		if !slices.Equal(keys, x.keys) || !slices.Equal(prefixes, x.prefixes) {
			t.Errorf("%s: got %q and %q, want %q and %q", x.name, keys, prefixes, x.keys, x.prefixes)
		}
	}

	var keys []string
	for o, err := range c.Objects(t.Context(), "b", s3client.ListOptions{}) {
		if err != nil {
			t.Fatal(err)
		}
		if keys = append(keys, o.Key); len(keys) == 4 { // stopping half way is fine
			break
		}
		if o.Size != int64(len(o.Key)) || o.ETag == "" || strings.Contains(o.ETag, `"`) || o.Modified.IsZero() {
			t.Errorf("%+v", o)
		}
	}
	if len(keys) != 4 {
		t.Errorf("stopped at %d", len(keys))
	}

	srv.NoURLEncoding = true // a store that sends the keys as they are
	if got, _ := list(t, c, "b", s3client.ListOptions{}); !slices.Equal(got, srv.Keys("b")) {
		t.Errorf("from a store that does not encode: %q", got)
	}

	buckets, err := c.Buckets(t.Context())
	if err != nil || len(buckets) != 2 || buckets[0].Name != "b" || buckets[1].Name != "other" || buckets[0].Created.IsZero() {
		t.Errorf("buckets: %v, %v", buckets, err)
	}
	if err := c.HeadBucket(t.Context(), "b"); err != nil {
		t.Errorf("head of a bucket that is there: %v", err)
	}
	if err := c.HeadBucket(t.Context(), "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("head of a bucket that is not: %v", err)
	}
	for _, err := range c.Objects(t.Context(), "nope", s3client.ListOptions{}) {
		if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "NoSuchBucket") {
			t.Errorf("listing a bucket that is not there: %v", err)
		}
	}
}

func TestHeaders(t *testing.T) {
	srv := server(t, "b")
	c := client(t, srv, nil)
	h := s3client.Headers{
		ContentType: "text/html; charset=utf-8", CacheControl: "max-age=60", ContentDisposition: "inline", ContentLanguage: "es",
		Expires: "Thu, 01 Dec 2033 16:00:00 GMT", Metadata: map[string]string{"author": "somebody", "two-words": "a  b"},
	}
	if _, err := c.Put(t.Context(), "b", "page", strings.NewReader("<p>"), 3, s3client.PutOptions{Headers: h}); err != nil {
		t.Fatal(err)
	}
	same := func(what, key string, want s3client.Headers) {
		t.Helper()
		info, err := c.Head(t.Context(), "b", key)
		if err != nil {
			t.Fatal(err)
		}
		got := info.Headers
		if !maps.Equal(got.Metadata, want.Metadata) {
			t.Errorf("%s: metadata %v, want %v", what, got.Metadata, want.Metadata)
		}
		got.Metadata, want.Metadata = nil, nil
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: %+v, want %+v", what, got, want)
		}
	}
	same("stored", "page", h)
	if _, err := c.Copy(t.Context(), s3client.Source{Bucket: "b", Key: "page"}, "b", "copy", nil); err != nil {
		t.Fatal(err)
	}
	same("copied", "copy", h)
	other := s3client.Headers{ContentType: "text/plain", Metadata: map[string]string{"author": "nobody"}}
	if _, err := c.Copy(t.Context(), s3client.Source{Bucket: "b", Key: "page"}, "b", "page", &other); err != nil {
		t.Fatal(err)
	}
	same("changed in place", "page", other)

	for _, bad := range []s3client.Headers{{Metadata: map[string]string{"a b": "x"}}, {Metadata: map[string]string{"": "x"}}, {Metadata: map[string]string{"a": "x\r\ny: z"}}} {
		if _, err := c.Put(t.Context(), "b", "bad", strings.NewReader(""), 0, s3client.PutOptions{Headers: bad}); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}

// An object stored compressed is given as it is stored: package http would unpack it.
func TestCompressedStaysCompressed(t *testing.T) {
	srv := server(t, "b")
	data := "\x1f\x8b\x08 not really gzip"
	srv.Set("b", "x.gz", []byte(data), http.Header{"Content-Encoding": {"gzip"}, "Content-Type": {"text/plain"}})
	c := client(t, srv, nil)
	if got := get(t, c, "b", "x.gz", s3client.GetOptions{}); got != data {
		t.Errorf("%q", got)
	}
}

func TestPieces(t *testing.T) {
	srv := server(t, "b")
	c := client(t, srv, nil)
	etag := put(t, c, "b", "k", "0123456789")
	for _, x := range []struct {
		opt  s3client.GetOptions
		want string
	}{
		{s3client.GetOptions{}, "0123456789"},
		{s3client.GetOptions{Offset: 3}, "3456789"},
		{s3client.GetOptions{Offset: 3, Length: 2}, "34"},
		{s3client.GetOptions{Length: 4}, "0123"},
		{s3client.GetOptions{Offset: 8, Length: 100}, "89"},
		{s3client.GetOptions{IfMatch: etag}, "0123456789"},
		{s3client.GetOptions{Offset: 9, IfMatch: `"` + etag + `"`}, "9"},
	} {
		if got := get(t, c, "b", "k", x.opt); got != x.want {
			t.Errorf("%+v: %q, want %q", x.opt, got, x.want)
		}
	}
	d, err := c.Get(t.Context(), "b", "k", s3client.GetOptions{Offset: 4, Length: 2})
	if err != nil || d.Size != 10 || d.Length != 2 {
		t.Errorf("size %d, length %d, %v", d.Size, d.Length, err)
	}
	d.Close()

	var e *s3client.Error
	if _, err := c.Get(t.Context(), "b", "k", s3client.GetOptions{Offset: 10}); !errors.As(err, &e) || e.Status != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("past the end: %v", err)
	}
	put(t, c, "b", "k", "replaced!!")
	if _, err := c.Get(t.Context(), "b", "k", s3client.GetOptions{IfMatch: etag}); !errors.As(err, &e) || e.Status != http.StatusPreconditionFailed {
		t.Errorf("replaced: %v", err)
	}
	if _, err := c.Copy(t.Context(), s3client.Source{Bucket: "b", Key: "k", IfMatch: etag}, "b", "k2", nil); !errors.As(err, &e) || e.Status != http.StatusPreconditionFailed {
		t.Errorf("copying what was replaced: %v", err)
	}
}

func TestEmptyObject(t *testing.T) {
	srv := server(t, "b")
	c := client(t, srv, nil)
	put(t, c, "b", "empty", "")
	if o := srv.Get("b", "empty"); o == nil || len(o.Data) != 0 {
		t.Fatal("it is not there")
	}
	if got := get(t, c, "b", "empty", s3client.GetOptions{}); got != "" {
		t.Errorf("%q", got)
	}
	if info, err := c.Head(t.Context(), "b", "empty"); err != nil || info.Size != 0 {
		t.Errorf("%+v, %v", info, err)
	}
}

func TestErrors(t *testing.T) {
	srv := server(t, "b", "private")
	srv.Public = []string{"b"}
	srv.Set("b", "k", []byte("x"), nil)
	c := client(t, srv, nil)

	_, err := c.Head(t.Context(), "b", "nope")
	if !errors.Is(err, fs.ErrNotExist) || err.Error() != "HEAD s3://b/nope: 404 Not Found" {
		t.Errorf("head: %v", err)
	}
	_, err = c.Get(t.Context(), "b", "nope", s3client.GetOptions{})
	var e *s3client.Error
	if !errors.Is(err, fs.ErrNotExist) || !errors.As(err, &e) || e.Code != "NoSuchKey" || e.RequestID != "TEST-REQUEST" ||
		err.Error() != "GET s3://b/nope: 404 Not Found: NoSuchKey: The specified key does not exist." {
		t.Errorf("get: %v (%+v)", err, e)
	}

	wrong := client(t, srv, func(cfg *s3client.Config) { cfg.SecretKey = "this is not the key" })
	_, err = wrong.Get(t.Context(), "b", "k", s3client.GetOptions{})
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "SignatureDoesNotMatch") || strings.Contains(err.Error(), "this is not the key") {
		t.Errorf("with the wrong key: %v", err)
	}

	public := client(t, srv, func(cfg *s3client.Config) { cfg.AccessKey, cfg.SecretKey = "", "" })
	if got := get(t, public, "b", "k", s3client.GetOptions{}); got != "x" || !public.Anonymous() {
		t.Errorf("a public object: %q", got)
	}
	if err := public.Delete(t.Context(), "b", "k"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("deleting with no keys: %v", err)
	}

	for name, f := range map[string]func() error{
		"no bucket":     func() error { _, err := c.List(t.Context(), "", s3client.ListOptions{}); return err },
		"no key":        func() error { return c.Delete(t.Context(), "b", "") },
		"key too long":  func() error { return c.Delete(t.Context(), "b", strings.Repeat("x", 1025)) },
		"odd bucket":    func() error { return c.Delete(t.Context(), "b?x", "k") },
		"minus a piece": func() error { _, err := c.Get(t.Context(), "b", "k", s3client.GetOptions{Offset: -1}); return err },
		"empty among":   func() error { _, err := c.DeleteMany(t.Context(), "b", []string{"a", ""}); return err },
		"no parts":      func() error { _, err := c.Complete(t.Context(), "b", "k", "id", nil); return err },
		"part zero": func() error {
			_, err := c.UploadPart(t.Context(), "b", "k", "id", 0, strings.NewReader(""), 0, nil)
			return err
		},
		"too big": func() error {
			_, err := c.Put(t.Context(), "b", "k", strings.NewReader(""), s3client.MaxPut+1, s3client.PutOptions{})
			return err
		},
		"shorter than said": func() error {
			_, err := c.Put(t.Context(), "b", "short", strings.NewReader("abc"), 10, s3client.PutOptions{})
			return err
		},
	} {
		srv.Requests()
		if err := f(); err == nil {
			t.Errorf("%s: no error", name)
		}
		if asked := srv.Requests(); len(asked) > 0 {
			t.Errorf("%s: the store was asked: %q", name, asked)
		}
	}
}

func TestRedirectIsExplained(t *testing.T) {
	srv := server(t, "b")
	srv.Misbehave(func(*http.Request) *s3test.Fault {
		return &s3test.Fault{Status: http.StatusMovedPermanently, Code: "PermanentRedirect", Message: "The bucket must be addressed using the specified endpoint."}
	})
	_, err := client(t, srv, nil).List(t.Context(), "b", s3client.ListOptions{})
	if err == nil || !strings.Contains(err.Error(), "PermanentRedirect") || !strings.Contains(err.Error(), "check the endpoint and the region") {
		t.Errorf("%v", err)
	}
	if n := len(srv.Requests()); n != 1 {
		t.Errorf("%d requests", n)
	}
}

// failing makes the first n requests of a store go wrong.
func failing(srv *s3test.Server, n int32, f s3test.Fault) {
	var count atomic.Int32
	srv.Misbehave(func(*http.Request) *s3test.Fault {
		if count.Add(1) <= n {
			return &f
		}
		return nil
	})
}

func TestRetries(t *testing.T) {
	for _, x := range []struct {
		name     string
		faults   int32
		fault    s3test.Fault
		requests int
		ok       bool
	}{
		{"busy twice", 2, s3test.Fault{Status: 503, Code: "SlowDown"}, 3, true},
		{"broken", 1, s3test.Fault{Status: 500, Code: "InternalError"}, 2, true},
		{"too many requests", 1, s3test.Fault{Status: 429, RetryAfter: "1"}, 2, true},
		{"timeout, as a 400", 1, s3test.Fault{Status: 400, Code: "RequestTimeout"}, 2, true},
		{"no answer", 2, s3test.Fault{Hang: true}, 3, true},
		{"for ever", 100, s3test.Fault{Status: 503, Code: "SlowDown"}, 4, false},
		{"forbidden", 100, s3test.Fault{Status: 403, Code: "AccessDenied"}, 1, false},
		{"not there", 100, s3test.Fault{Status: 404, Code: "NoSuchKey"}, 1, false},
		{"cannot do it", 100, s3test.Fault{Status: 501, Code: "NotImplemented"}, 1, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			srv := server(t, "b")
			failing(srv, x.faults, x.fault)
			c := client(t, srv, func(cfg *s3client.Config) { cfg.Attempts = 4 })
			_, err := c.Put(t.Context(), "b", "k", strings.NewReader("data"), 4, s3client.PutOptions{})
			if (err == nil) != x.ok {
				t.Errorf("error %v", err)
			}
			if n := len(srv.Requests()); n != x.requests && x.fault.Hang == false {
				t.Errorf("%d requests, want %d", n, x.requests)
			}
			if o := srv.Get("b", "k"); (o != nil && string(o.Data) == "data") != x.ok {
				t.Errorf("stored: %v", o)
			}
		})
	}
}

// Stores answer 200 and then find out: what matters is inside.
func TestErrorInsideAGoodAnswer(t *testing.T) {
	srv := server(t, "b")
	srv.Set("b", "k", []byte("x"), nil)
	failing(srv, 1, s3test.Fault{Inside: true, Code: "InternalError", Message: "We encountered an internal error. Please try again."})
	c := client(t, srv, nil)
	if _, err := c.Copy(t.Context(), s3client.Source{Bucket: "b", Key: "k"}, "b", "copy", nil); err != nil {
		t.Errorf("it was not tried again: %v", err)
	}
	failing(srv, 100, s3test.Fault{Inside: true, Code: "InternalError", Message: "Again."})
	c = client(t, srv, func(cfg *s3client.Config) { cfg.Attempts = 2 })
	var e *s3client.Error
	if _, err := c.Copy(t.Context(), s3client.Source{Bucket: "b", Key: "k"}, "b", "copy2", nil); !errors.As(err, &e) || e.Code != "InternalError" || e.Key != "copy2" {
		t.Errorf("a failure went for a success: %v", err)
	}
	if srv.Get("b", "copy2") != nil {
		t.Error("it is there")
	}
}

// A computer whose clock is wrong works anyway: the store says what time it is.
func TestWrongClock(t *testing.T) {
	srv := server(t, "b")
	for _, off := range []time.Duration{-3 * time.Hour, 48 * time.Hour} {
		srv.Now = func() time.Time { return time.Now().Add(off) }
		c := client(t, srv, nil)
		srv.Requests()
		put(t, c, "b", "k", "x")
		put(t, c, "b", "k", "y")
		if n := len(srv.Requests()); n != 3 { // the first one twice, and the second already right
			t.Errorf("%v off: %d requests", off, n)
		}
		link, err := c.Link("b", "k", time.Minute, s3client.LinkOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := http.Get(link); err != nil || resp.StatusCode != 200 {
			t.Errorf("%v off: the link does not work: %v %v", off, resp.StatusCode, err)
		}
	}
}

func TestStalled(t *testing.T) {
	srv := server(t, "b")
	srv.Set("b", "k", []byte("x"), nil)
	failing(srv, 100, s3test.Fault{Delay: time.Second})
	c := client(t, srv, func(cfg *s3client.Config) { cfg.IdleTimeout, cfg.Attempts = 50*time.Millisecond, 2 })
	start := time.Now()
	if _, err := c.Head(t.Context(), "b", "k"); !errors.Is(err, s3client.ErrStalled) {
		t.Errorf("%v", err)
	}
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Errorf("it took %v to give up", d)
	}
}

// A slow reader is not a stalled connection as long as it reads now and then.
func TestSlowReaderIsNotStalled(t *testing.T) {
	srv := server(t, "b")
	srv.Set("b", "k", bytes.Repeat([]byte("x"), 8<<20), nil)
	c := client(t, srv, func(cfg *s3client.Config) { cfg.IdleTimeout = 300 * time.Millisecond })
	d, err := c.Get(t.Context(), "b", "k", s3client.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	buf := make([]byte, 1<<20)
	for range 8 {
		time.Sleep(80 * time.Millisecond)
		if _, err := io.ReadFull(d, buf); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCancel(t *testing.T) {
	srv := server(t, "b")
	failing(srv, 100, s3test.Fault{Status: 503})
	c := client(t, srv, nil)
	why := errors.New("the user changed their mind")
	ctx, cancel := context.WithCancelCause(t.Context())
	time.AfterFunc(100*time.Millisecond, func() { cancel(why) })
	start := time.Now()
	if _, err := c.Head(ctx, "b", "k"); !errors.Is(err, why) {
		t.Errorf("%v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("it took %v", d)
	}
}

// Whoever sends a lot is told how it goes, also when it has to start again.
func TestSent(t *testing.T) {
	srv := server(t, "b")
	failing(srv, 1, s3test.Fault{Status: 503})
	c := client(t, srv, nil)
	data := strings.Repeat("x", 3<<20)
	var told []int64
	sent := func(n int64) { told = append(told, n) }
	if _, err := c.Put(t.Context(), "b", "k", strings.NewReader(data), int64(len(data)), s3client.PutOptions{Sent: sent}); err != nil {
		t.Fatal(err)
	}
	if len(told) < 2 || told[len(told)-1] != int64(len(data)) {
		t.Errorf("told %v", told)
	}
	again := 0
	for i := 1; i < len(told); i++ {
		if told[i] <= told[i-1] {
			again++
		}
	}
	if again > 1 {
		t.Errorf("it started again %d times: %v", again, told)
	}
	id, err := c.Create(t.Context(), "b", "k2", s3client.Headers{})
	if err != nil {
		t.Fatal(err)
	}
	told = nil
	if _, err := c.UploadPart(t.Context(), "b", "k2", id, 1, strings.NewReader(data), int64(len(data)), sent); err != nil || len(told) == 0 || told[len(told)-1] != int64(len(data)) {
		t.Errorf("part: %v, told %v", err, told)
	}
}

// What is sent is not what was looked at before: the store notices and so do we.
func TestFileChangesWhileSent(t *testing.T) {
	srv := server(t, "b")
	c := client(t, srv, nil)
	var e *s3client.Error
	_, err := c.Put(t.Context(), "b", "k", &shifty{}, 4, s3client.PutOptions{})
	if !errors.As(err, &e) || e.Code != "XAmzContentSHA256Mismatch" {
		t.Errorf("%v", err)
	}
	if srv.Get("b", "k") != nil {
		t.Error("it was stored")
	}
}

type shifty struct{ n atomic.Int32 }

func (s *shifty) ReadAt(p []byte, off int64) (int, error) {
	b := byte('a' + s.n.Add(1))
	for i := range p {
		p[i] = b
	}
	return len(p), nil
}

func TestDeleteMany(t *testing.T) {
	srv := server(t, "b")
	fill := func() (keys []string) {
		for i := range 2500 {
			key := fmt.Sprintf("n/%04d", i)
			srv.Set("b", key, nil, nil)
			keys = append(keys, key)
		}
		srv.Set("b", "locked/1", nil, nil)
		srv.Set("b", "stays", nil, nil)
		srv.Requests()
		return append(keys, "never was there")
	}
	c := client(t, srv, nil)
	failed, err := c.DeleteMany(t.Context(), "b", append(fill(), "locked/1"))
	if err != nil || len(failed) != 1 || !errors.Is(failed["locked/1"], fs.ErrPermission) {
		t.Errorf("failed %v, %v", failed, err)
	}
	if got := srv.Keys("b"); !slices.Equal(got, []string{"locked/1", "stays"}) {
		t.Errorf("left: %q", got)
	}
	if n := len(srv.Requests()); n != 3 {
		t.Errorf("%d requests for 2502 keys", n)
	}

	// A store that only deletes one at a time: it is asked once, and remembered.
	srv.NoBatchDelete = true
	if failed, err := c.DeleteMany(t.Context(), "b", fill()); err != nil || len(failed) != 0 {
		t.Errorf("one by one: %v, %v", failed, err)
	}
	if got := srv.Keys("b"); !slices.Equal(got, []string{"locked/1", "stays"}) {
		t.Errorf("left one by one: %q", got)
	}
	if n := len(srv.Requests()); n != 2502 {
		t.Errorf("%d requests", n)
	}
}

func TestParts(t *testing.T) {
	srv := server(t, "b", "c")
	srv.MinPart, srv.PageSize = 4, 2
	c := client(t, srv, nil)
	h := s3client.Headers{ContentType: "text/x-parts", Metadata: map[string]string{"a": "b"}}
	id, err := c.Create(t.Context(), "b", "big", h)
	if err != nil {
		t.Fatal(err)
	}
	srv.Set("c", "source", []byte("--COPIED--"), nil)
	pieces := []string{"aaaa", "bbbbb", "", "dd"}
	var parts []s3client.Part
	for i, s := range pieces {
		var p s3client.Part
		if i == 2 {
			p, err = c.CopyPart(t.Context(), s3client.Source{Bucket: "c", Key: "source", IfMatch: srv.Get("c", "source").ETag}, 2, 6, "b", "big", id, 3)
		} else {
			p, err = c.UploadPart(t.Context(), "b", "big", id, i+1, strings.NewReader(s), int64(len(s)), nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, p)
	}
	if there, err := c.Parts(t.Context(), "b", "big", id); err != nil || !slices.Equal(there, parts) {
		t.Errorf("parts: %v, %v; want %v", there, err, parts)
	}
	if _, err := c.Head(t.Context(), "b", "big"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("it is there before its time: %v", err)
	}
	etag, err := c.Complete(t.Context(), "b", "big", id, parts)
	if err != nil || !strings.HasSuffix(etag, "-4") {
		t.Fatalf("%q, %v", etag, err)
	}
	if got := get(t, c, "b", "big", s3client.GetOptions{}); got != "aaaabbbbbCOPIEDdd" {
		t.Errorf("%q", got)
	}
	info, err := c.Head(t.Context(), "b", "big")
	if err != nil || info.ContentType != "text/x-parts" || info.Metadata["a"] != "b" {
		t.Errorf("%+v, %v", info, err)
	}
	for _, i := range []*s3client.Info{info, {}, {ETag: "abc"}, {ETag: strings.Repeat("ab", 16), Encryption: "aws:kms"}} {
		if sum, ok := i.MD5(); ok || sum != "" {
			t.Errorf("the ETag %q is no MD5, and it gives %q", i.ETag, sum)
		}
	}
	if sum, ok := (&s3client.Info{ETag: strings.Repeat("AB", 16), Encryption: "AES256"}).MD5(); !ok || sum != strings.Repeat("ab", 16) {
		t.Errorf("%q, %v", sum, ok)
	}
	var e *s3client.Error
	if _, err := c.Complete(t.Context(), "b", "big", id, parts); !errors.As(err, &e) || e.Code != "NoSuchUpload" {
		t.Errorf("completed twice: %v", err)
	}
}

func TestUploads(t *testing.T) {
	srv := server(t, "b")
	srv.PageSize = 2
	c := client(t, srv, nil)
	want := []string{"a b+c", "dir/1", "dir/1", "dir/2", "ñ"}
	for _, key := range want {
		if _, err := c.Create(t.Context(), "b", key, s3client.Headers{}); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for u, err := range c.Uploads(t.Context(), "b", "") {
		if err != nil {
			t.Fatal(err)
		}
		if u.Started.IsZero() {
			t.Error("with no date")
		}
		got = append(got, u.Key)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	for u, err := range c.Uploads(t.Context(), "b", "dir/") {
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Abort(t.Context(), "b", u.Key, u.ID); err != nil {
			t.Error(err)
		}
		if err := c.Abort(t.Context(), "b", u.Key, u.ID); err != nil {
			t.Errorf("aborted twice: %v", err)
		}
	}
	if n := srv.Uploads("b"); n != 2 {
		t.Errorf("%d left", n)
	}
}

func TestLinks(t *testing.T) {
	srv := server(t, "b")
	c := client(t, srv, func(cfg *s3client.Config) { cfg.Attempts = 1 })
	put(t, c, "b", "a b.txt", "hello")
	ask := func(method, link, ctype, body string) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequest(method, link, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(raw)
	}
	link := func(opt s3client.LinkOptions) string {
		t.Helper()
		l, err := c.Link("b", "a b.txt", time.Minute, opt)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	status, h, body := ask("GET", link(s3client.LinkOptions{Filename: `año "1".txt`, ContentType: "text/plain"}), "", "")
	if status != 200 || body != "hello" || h.Get("Content-Type") != "text/plain" || h.Get("Content-Disposition") != "attachment; filename*=UTF-8''a%C3%B1o%20%221%22.txt" {
		t.Errorf("get: %d %q %v", status, body, h)
	}
	if status, _, _ := ask("PUT", link(s3client.LinkOptions{}), "", "x"); status != 403 {
		t.Errorf("a link to read stored something: %d", status)
	}
	if status, _, _ := ask("PUT", link(s3client.LinkOptions{Method: "PUT", ContentType: "text/csv"}), "text/csv", "a,b"); status != 200 {
		t.Errorf("put: %d", status)
	}
	if o := srv.Get("b", "a b.txt"); string(o.Data) != "a,b" || o.Header.Get("Content-Type") != "text/csv" {
		t.Errorf("stored %q as %q", o.Data, o.Header.Get("Content-Type"))
	}
	if status, _, _ := ask("PUT", link(s3client.LinkOptions{Method: "PUT", ContentType: "text/csv"}), "text/html", "<"); status != 403 {
		t.Errorf("with another type: %d", status)
	}
	old := link(s3client.LinkOptions{})
	srv.Now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if status, _, _ := ask("GET", old, "", ""); status != 403 {
		t.Errorf("expired: %d", status)
	}
}

func TestSameStore(t *testing.T) {
	srv := server(t, "b")
	a := client(t, srv, nil)
	if !a.SameStore(client(t, srv, func(c *s3client.Config) { c.Attempts = 9 })) {
		t.Error("the same store and keys")
	}
	for name, change := range map[string]func(*s3client.Config){
		"another key":      func(c *s3client.Config) { c.AccessKey = "other" },
		"another endpoint": func(c *s3client.Config) { c.Endpoint = "https://s3.example.com" },
		"another region":   func(c *s3client.Config) { c.Region = "other" },
	} {
		if a.SameStore(client(t, srv, change)) {
			t.Error(name)
		}
	}
}

// Many at once, with a store that fails now and then: nothing is lost nor mixed up.
func TestManyAtOnce(t *testing.T) {
	srv := server(t, "b")
	var mu sync.Mutex
	dice := rand.New(rand.NewPCG(1, 2))
	srv.Misbehave(func(*http.Request) *s3test.Fault {
		mu.Lock()
		defer mu.Unlock()
		switch dice.IntN(10) {
		case 0:
			return &s3test.Fault{Status: 503}
		case 1:
			return &s3test.Fault{Hang: true}
		}
		return nil
	})
	c := client(t, srv, func(cfg *s3client.Config) { cfg.Attempts = 12 })
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() {
			key, data := fmt.Sprintf("k%03d", i), strings.Repeat(fmt.Sprint(i, " "), 1000)
			if _, err := c.Put(t.Context(), "b", key, strings.NewReader(data), int64(len(data)), s3client.PutOptions{}); err != nil {
				t.Errorf("%s: %v", key, err)
				return
			}
			d, err := c.Get(t.Context(), "b", key, s3client.GetOptions{})
			if err != nil {
				t.Errorf("%s: %v", key, err)
				return
			}
			defer d.Close()
			if raw, err := io.ReadAll(d); err != nil || string(raw) != data {
				t.Errorf("%s: %d bytes, %v", key, len(raw), err)
			}
		})
	}
	wg.Wait()
}
