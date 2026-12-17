package s3client_test

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/internal/live"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/s3test"
)

// versions makes a story of what happens to some objects, and checks that the store
// tells it back, page by page whatever their size.
func versions(t *testing.T, c *s3client.Client, bucket, prefix string, keys []string) {
	t.Helper()
	ctx := t.Context()
	put := func(key, data string) {
		t.Helper()
		if _, err := c.Put(ctx, bucket, prefix+key, strings.NewReader(data), int64(len(data)), s3client.PutOptions{}); err != nil {
			t.Fatalf("%q: %v", key, err)
		}
	}
	if state, err := c.Versioning(ctx, bucket); err != nil || state != s3client.VersionsEnabled {
		t.Fatalf("%q, %v", state, err)
	}
	var want []string
	for i, key := range keys {
		put(key, "first")
		put(key, "second one")
		story := []string{"second one", "first"}
		if i%2 == 1 {
			if err := c.Delete(ctx, bucket, prefix+key); err != nil {
				t.Fatal(err)
			}
			story = slices.Insert(story, 0, "deleted")
		}
		for j, what := range story {
			want = append(want, fmt.Sprintf("%q %s latest=%v", key, what, j == 0))
		}
	}

	read := func(v s3client.Version) string {
		if v.Deleted {
			return "deleted"
		}
		d, err := c.Get(ctx, bucket, v.Key, s3client.GetOptions{Version: v.ID, IfMatch: v.ETag})
		if err != nil {
			t.Errorf("%q %s: %v", v.Key, v.ID, err)
			return ""
		}
		defer d.Close()
		raw, err := io.ReadAll(d)
		if err != nil || d.VersionID != v.ID || d.Size != v.Size || v.Size != int64(len(raw)) {
			t.Errorf("%q %s: %+v, %v", v.Key, v.ID, d.Info, err)
		}
		return string(raw)
	}
	tell := func(all []s3client.Version) (out []string) {
		for _, v := range all {
			out = append(out, fmt.Sprintf("%q %s latest=%v", strings.TrimPrefix(v.Key, prefix), read(v), v.Latest))
		}
		return out
	}
	var all []s3client.Version
	for _, size := range []int{0, 1, 2, 7} {
		all = nil
		for v, err := range c.Versions(ctx, bucket, s3client.ListOptions{Prefix: prefix, Max: size}) {
			if err != nil {
				t.Fatalf("by %d: %v", size, err)
			}
			all = append(all, v)
		}
		got := make([]string, len(all))
		for i, v := range all {
			got[i] = v.Key + " " + v.ID
		}
		if !slices.IsSortedFunc(all, func(a, b s3client.Version) int { return strings.Compare(a.Key, b.Key) }) || len(all) != len(want) {
			t.Fatalf("by %d: there are %d, and not %d: %q", size, len(all), len(want), got)
		}
	}
	sorted := slices.Clone(want)
	slices.Sort(sorted)
	got := tell(all)
	slices.Sort(got)
	if !slices.Equal(got, sorted) {
		t.Errorf("got  %q\nwant %q", got, sorted)
	}
	for i, v := range all { // the newest first, whatever the key
		if first := i == 0 || all[i-1].Key != v.Key; first != v.Latest {
			t.Errorf("%q: place %d, latest %v", v.Key, i, v.Latest)
		}
	}

	// Head, links and copies of an old one.
	old := all[slices.IndexFunc(all, func(v s3client.Version) bool { return !v.Latest && v.Size == 5 })]
	if info, err := c.HeadVersion(ctx, bucket, old.Key, old.ID); err != nil || info.VersionID != old.ID || info.Size != 5 {
		t.Errorf("%+v, %v", info, err)
	}
	if _, err := c.Copy(ctx, s3client.Source{Bucket: bucket, Key: old.Key, Version: old.ID, IfMatch: old.ETag}, bucket, old.Key, nil); err != nil {
		t.Errorf("an old one onto itself: %v", err)
	}
	if got := get(t, c, bucket, old.Key, s3client.GetOptions{}); got != "first" {
		t.Errorf("what there is now is %q", got)
	}
	link, err := c.Link(bucket, old.Key, time.Minute, s3client.LinkOptions{Version: old.ID})
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := http.Get(link); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("%v, %v", resp, err)
	} else if raw, _ := io.ReadAll(resp.Body); string(raw) != "first" {
		t.Errorf("the link reads %q", raw)
	}

	// The mark of having been deleted is not an object, and without it the one before
	// is there again.
	mark := all[slices.IndexFunc(all, func(v s3client.Version) bool { return v.Deleted })]
	if _, err := c.Head(ctx, bucket, mark.Key); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
	if _, err := c.HeadVersion(ctx, bucket, mark.Key, mark.ID); err == nil {
		t.Error("a mark can be read")
	} else {
		t.Logf("to read a mark: %v", err)
	}
	if err := c.DeleteVersion(ctx, bucket, mark.Key, mark.ID); err != nil {
		t.Error(err)
	}
	if got := get(t, c, bucket, mark.Key, s3client.GetOptions{}); got != "second one" {
		t.Errorf("what came back is %q", got)
	}
	if _, err := c.HeadVersion(ctx, bucket, old.Key, "nope"); err == nil {
		t.Error("there is a version nope")
	} else {
		t.Logf("to read what is not there: %v", err)
	}

	// All of them, at once.
	all = nil
	for v, err := range c.Versions(ctx, bucket, s3client.ListOptions{Prefix: prefix}) {
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, v)
	}
	if failed, err := c.DeleteVersions(ctx, bucket, all); err != nil || len(failed) > 0 {
		t.Errorf("%v, %v", failed, err)
	}
	for v, err := range c.Versions(ctx, bucket, s3client.ListOptions{Prefix: prefix}) {
		t.Errorf("%q %s is left, %v", v.Key, v.ID, err)
		break
	}
}

func TestVersions(t *testing.T) {
	for _, encoded := range []bool{true, false} {
		srv := s3test.New("b")
		defer srv.Close()
		srv.Versioned, srv.NoURLEncoding = true, !encoded
		c := client(t, srv, nil)
		versions(t, c, "b", "x/", []string{"a", "a b+c%2F.txt", "a/b", "ñ", "z&<>\"'"})
	}
}

func TestLiveVersions(t *testing.T) {
	c, bucket, prefix := live.Store(t)
	if state, err := c.Versioning(t.Context(), bucket); err != nil || state != s3client.VersionsEnabled {
		t.Skipf("the bucket keeps no versions: %q, %v", state, err)
	}
	versions(t, c, bucket, prefix, []string{"a", "a b+c%2F.txt", "a/b", "ñ", "z&<>\"'", "dir/1", "dir/2"})

	// By folders, page by page.
	for _, key := range []string{"a", "dir/1", "dir/2", "other/1", "z"} {
		for range 2 {
			if _, err := c.Put(t.Context(), bucket, prefix+key, strings.NewReader("x"), 1, s3client.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	folders(t, c, bucket, prefix)
}

// folders lists what there was as folders, with pages of all sizes.
func folders(t *testing.T, c *s3client.Client, bucket, prefix string) {
	t.Helper()
	for _, size := range []int{0, 1, 2, 3} {
		var got []string
		for page, err := range c.VersionPages(t.Context(), bucket, s3client.ListOptions{Prefix: prefix, Delimiter: "/", Max: size}) {
			if err != nil {
				t.Fatal(err)
			}
			for _, v := range page.Versions {
				got = append(got, strings.TrimPrefix(v.Key, prefix))
			}
			for _, p := range page.Prefixes {
				got = append(got, strings.TrimPrefix(p, prefix))
			}
		}
		slices.Sort(got)
		if want := []string{"a", "a", "dir/", "other/", "z", "z"}; !slices.Equal(got, want) {
			t.Errorf("by %d: %q", size, got)
		}
	}
}

func TestVersionFolders(t *testing.T) {
	srv := s3test.New("b")
	defer srv.Close()
	srv.Versioned = true
	for _, key := range []string{"a", "dir/1", "dir/2", "other/1", "z"} {
		srv.Set("b", "x/"+key, nil, nil)
		srv.Set("b", "x/"+key, nil, nil)
	}
	folders(t, client(t, srv, nil), "b", "x/")
}

// What could not be deleted is told by its place, whether the store repeats the version
// or not.
func TestDeleteVersionsFails(t *testing.T) {
	srv := s3test.New("b")
	defer srv.Close()
	srv.Versioned = true
	c := client(t, srv, nil)
	var all []s3client.Version
	for _, key := range []string{"a", "locked/1", "locked/1", "odd\x01"} {
		srv.Set("b", key, []byte("x"), nil)
	}
	for v, err := range c.Versions(t.Context(), "b", s3client.ListOptions{}) {
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, v)
	}
	failed, err := c.DeleteVersions(t.Context(), "b", all)
	if err != nil || len(all) != 4 || len(failed) != 2 || !errors.Is(failed[1], fs.ErrPermission) || !errors.Is(failed[2], fs.ErrPermission) || srv.Versions("b") != 2 {
		t.Errorf("%v, %v, %d left", failed, err, srv.Versions("b"))
	}

	for _, x := range []struct{ answer, want string }{
		{"<Error><Key>locked/1</Key><Code>AccessDenied</Code><Message>no</Message></Error>", "map[1:DELETE s3://b/locked/1: 403 Forbidden: AccessDenied: no 2:DELETE s3://b/locked/1: 403 Forbidden: AccessDenied: no] <nil>"},
		{"<Error><Key>what</Key><Code>AccessDenied</Code></Error>", "map[] DELETE s3://b/what: 403 Forbidden: AccessDenied"},
	} {
		c, err := s3client.New(s3client.Config{Endpoint: srv.URL, Region: srv.Region, PathStyle: true, AccessKey: srv.AccessKey, SecretKey: srv.SecretKey,
			HTTPClient: &http.Client{Transport: answers(func(r *http.Request) (int, string) {
				return 200, "<DeleteResult>" + x.answer + "</DeleteResult>"
			})}})
		if err != nil {
			t.Fatal(err)
		}
		failed, err := c.DeleteVersions(t.Context(), "b", all[:3])
		if got := fmt.Sprint(failed, " ", err); got != x.want {
			t.Errorf("got  %s\nwant %s", got, x.want)
		}
	}
	if _, err := c.DeleteVersions(t.Context(), "b", []s3client.Version{{}}); err == nil {
		t.Error("no version was needed")
	}
	if err := c.DeleteVersion(t.Context(), "b", "a", ""); err == nil {
		t.Error("no version was needed")
	}
}

// answers is a store that says always what a function does.
type answers func(*http.Request) (int, string)

func (f answers) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
	}
	status, body := f(r)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
}

// A store that sends the same page again and again does not keep anybody for ever.
func TestVersionsEnd(t *testing.T) {
	c, err := s3client.New(s3client.Config{Endpoint: "http://s3.example.com", Region: "x", AccessKey: "a", SecretKey: "b",
		HTTPClient: &http.Client{Transport: answers(func(*http.Request) (int, string) {
			return 200, "<ListVersionsResult><IsTruncated>true</IsTruncated><Version><Key>a</Key><VersionId>1</VersionId></Version></ListVersionsResult>"
		})}})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, err = range c.Versions(t.Context(), "b", s3client.ListOptions{}) {
		n++
	}
	if err == nil || n > 3 {
		t.Errorf("%d, %v", n, err)
	}
}
