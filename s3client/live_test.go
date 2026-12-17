package s3client_test

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/internal/live"
	"github.com/pablo-botella/jas3tool/s3client"
)

// The same operations the tests make on the store in memory, on a real one: what one
// believes of the protocol and what a store does are two things.
func TestLive(t *testing.T) {
	c, bucket, prefix := live.Store(t)
	ctx := t.Context()

	if err := c.HeadBucket(ctx, bucket); err != nil {
		t.Fatal(err)
	}
	if buckets, err := c.Buckets(ctx); err != nil {
		t.Logf("the keys may not list buckets: %v", err)
	} else if !slices.ContainsFunc(buckets, func(b s3client.Bucket) bool { return b.Name == bucket }) {
		t.Errorf("the bucket is not among the %d of the store", len(buckets))
	}

	keys := []string{}
	for _, key := range oddKeys {
		// "." and ".." as elements are refused by the web server in front of some
		// stores, which is theirs to decide, and the total length is limited.
		if strings.Contains("/"+key, "/.") || len(prefix+key) > 1024 {
			continue
		}
		keys = append(keys, key)
	}
	var stored []string
	for _, key := range keys {
		data := "data of " + key
		etag, err := c.Put(ctx, bucket, prefix+key, strings.NewReader(data), int64(len(data)), s3client.PutOptions{})
		if err != nil {
			t.Errorf("put %q: %v", key, err)
			continue
		}
		stored = append(stored, prefix+key)
		info, err := c.Head(ctx, bucket, prefix+key)
		if err != nil || info.Size != int64(len(data)) || info.ETag != etag {
			t.Errorf("head %q: %+v, %v", key, info, err)
		}
		if got := get(t, c, bucket, prefix+key, s3client.GetOptions{IfMatch: etag}); got != data {
			t.Errorf("get %q: %q", key, got)
		}
		if got := get(t, c, bucket, prefix+key, s3client.GetOptions{Offset: 5, Length: 2, IfMatch: etag}); got != "of" {
			t.Errorf("a piece of %q: %q", key, got)
		}
		if _, err := c.Copy(ctx, s3client.Source{Bucket: bucket, Key: prefix + key, IfMatch: etag}, bucket, prefix+"copies/"+key, nil); err != nil {
			t.Errorf("copy %q: %v", key, err)
		} else if got := get(t, c, bucket, prefix+"copies/"+key, s3client.GetOptions{}); got != data {
			t.Errorf("the copy of %q: %q", key, got)
		}
		link, err := c.Link(bucket, prefix+key, time.Minute, s3client.LinkOptions{Filename: "año.txt"})
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Get(link)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(raw) != data || !strings.Contains(resp.Header.Get("Content-Disposition"), "a%C3%B1o.txt") {
			t.Errorf("the link to %q: %s %.300s", key, resp.Status, raw)
		}
	}
	slices.Sort(stored)
	var got, prefixes []string
	for page, err := range c.Pages(ctx, bucket, s3client.ListOptions{Prefix: prefix, Max: 7}) {
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Objects {
			if !strings.HasPrefix(o.Key, prefix+"copies/") {
				got = append(got, o.Key)
			}
		}
	}
	if !slices.Equal(got, stored) {
		t.Errorf("list: got %q\nwant %q", got, stored)
	}
	for page, err := range c.Pages(ctx, bucket, s3client.ListOptions{Prefix: prefix, Delimiter: "/", Max: 3}) {
		if err != nil {
			t.Fatal(err)
		}
		prefixes = append(prefixes, page.Prefixes...)
	}
	if !slices.Contains(prefixes, prefix+"copies/") || !slices.Contains(prefixes, prefix+"ñandú/") || !slices.IsSorted(prefixes) {
		t.Errorf("as folders: %q", prefixes)
	}

	t.Run("headers", func(t *testing.T) {
		key := prefix + "headers"
		h := s3client.Headers{ContentType: "text/html; charset=utf-8", CacheControl: "max-age=60", ContentDisposition: "inline",
			ContentLanguage: "es", Metadata: map[string]string{"author": "somebody", "two-words": "a b"}}
		check := func(what string, h s3client.Headers) {
			t.Helper()
			info, err := c.Head(ctx, bucket, key)
			if err != nil {
				t.Fatal(err)
			}
			if info.ContentType != h.ContentType || info.CacheControl != h.CacheControl || info.ContentDisposition != h.ContentDisposition ||
				info.ContentLanguage != h.ContentLanguage || !maps.Equal(info.Metadata, h.Metadata) {
				t.Errorf("%s: got %+v, want %+v", what, info.Headers, h)
			}
		}
		if _, err := c.Put(ctx, bucket, key, strings.NewReader("x"), 1, s3client.PutOptions{Headers: h}); err != nil {
			t.Fatal(err)
		}
		check("stored", h)
		h = s3client.Headers{ContentType: "text/plain", Metadata: map[string]string{"author": "nobody"}}
		if _, err := c.Copy(ctx, s3client.Source{Bucket: bucket, Key: key}, bucket, key, &h); err != nil {
			t.Fatal(err)
		}
		check("changed in place", h)
	})

	t.Run("errors", func(t *testing.T) {
		if _, err := c.Head(ctx, bucket, prefix+"nope"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("head: %v", err)
		}
		if _, err := c.Get(ctx, bucket, prefix+"nope", s3client.GetOptions{}); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("get: %v", err)
		} else {
			t.Logf("what it says of a key that is not there: %v", err)
		}
		if _, err := c.Copy(ctx, s3client.Source{Bucket: bucket, Key: prefix + "nope"}, bucket, prefix+"x", nil); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("copy: %v", err)
		}
		if err := c.Delete(ctx, bucket, prefix+"nope"); err != nil {
			t.Errorf("deleting what is not there: %v", err)
		}
		etag := put(t, c, bucket, prefix+"changes", "one")
		put(t, c, bucket, prefix+"changes", "two")
		var e *s3client.Error
		if _, err := c.Get(ctx, bucket, prefix+"changes", s3client.GetOptions{IfMatch: etag}); !errors.As(err, &e) || e.Status != http.StatusPreconditionFailed {
			t.Errorf("get of what was replaced: %v", err)
		}
		if _, err := c.Copy(ctx, s3client.Source{Bucket: bucket, Key: prefix + "changes", IfMatch: etag}, bucket, prefix+"x", nil); !errors.As(err, &e) || e.Status != http.StatusPreconditionFailed {
			t.Errorf("copy of what was replaced: %v", err)
		}
		if _, err := c.Get(ctx, bucket, prefix+"changes", s3client.GetOptions{Offset: 3}); !errors.As(err, &e) || e.Status != http.StatusRequestedRangeNotSatisfiable {
			t.Errorf("past the end: %v", err)
		}
		if _, err := c.Put(ctx, bucket, prefix+"shifty", &shifty{}, 4, s3client.PutOptions{}); !errors.As(err, &e) {
			t.Errorf("data that changed on the way: %v", err)
		} else {
			t.Logf("what it says of data that is not what was signed: %v", err)
		}
		if got := get(t, c, bucket, prefix+"changes", s3client.GetOptions{}); got != "two" {
			t.Errorf("%q", got)
		}
		put(t, c, bucket, prefix+"empty", "")
		if info, err := c.Head(ctx, bucket, prefix+"empty"); err != nil || info.Size != 0 {
			t.Errorf("an empty object: %+v, %v", info, err)
		}
	})

	t.Run("parts", func(t *testing.T) {
		key := prefix + "in parts ñ+.bin"
		data := make([]byte, 5<<20+5<<20+12345)
		rand.Read(data)
		id, err := c.Create(ctx, bucket, key, s3client.Headers{ContentType: "application/x-parts", Metadata: map[string]string{"a": "b"}})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for u, err := range c.Uploads(ctx, bucket, key) {
			if err != nil {
				t.Fatal(err)
			}
			found = found || u.ID == id && u.Key == key
		}
		if !found {
			t.Error("the upload is not among the unfinished ones")
		}
		var parts []s3client.Part
		for n := 1; n <= 3; n++ {
			piece := data[(n-1)*5<<20 : min(n*5<<20, len(data))]
			p, err := c.UploadPart(ctx, bucket, key, id, n, bytes.NewReader(piece), int64(len(piece)), nil)
			if err != nil {
				t.Fatal(err)
			}
			parts = append(parts, p)
		}
		if there, err := c.Parts(ctx, bucket, key, id); err != nil || !slices.Equal(there, parts) {
			t.Errorf("parts: %v, %v; want %v", there, err, parts)
		}
		etag, err := c.Complete(ctx, bucket, key, id, parts)
		if err != nil {
			t.Fatal(err)
		}
		if got := get(t, c, bucket, key, s3client.GetOptions{IfMatch: etag}); got != string(data) {
			t.Errorf("%d bytes that are not the same %d", len(got), len(data))
		}
		info, err := c.Head(ctx, bucket, key)
		if err != nil || info.ContentType != "application/x-parts" || info.Metadata["a"] != "b" || info.ETag != etag {
			t.Errorf("%+v, %v", info, err)
		}
		_, err = c.Complete(ctx, bucket, key, id, parts)
		t.Logf("completing twice: %v", err)

		// And out of parts of another object.
		if id, err = c.Create(ctx, bucket, key+".copy", s3client.Headers{}); err != nil {
			t.Fatal(err)
		}
		parts = parts[:0]
		for n, at := 1, int64(0); at < int64(len(data)); n, at = n+1, at+5<<20 {
			p, err := c.CopyPart(ctx, s3client.Source{Bucket: bucket, Key: key, IfMatch: etag}, at, min(5<<20, int64(len(data))-at), bucket, key+".copy", id, n)
			if err != nil {
				t.Fatal(err)
			}
			parts = append(parts, p)
		}
		if _, err := c.Complete(ctx, bucket, key+".copy", id, parts); err != nil {
			t.Fatal(err)
		}
		if got := get(t, c, bucket, key+".copy", s3client.GetOptions{}); got != string(data) {
			t.Errorf("the copy has %d bytes that are not the same %d", len(got), len(data))
		}
		if id, err = c.Create(ctx, bucket, key+".aborted", s3client.Headers{}); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(c.Abort(ctx, bucket, key+".aborted", id), c.Abort(ctx, bucket, key+".aborted", id)); err != nil {
			t.Errorf("abort, twice: %v", err)
		}
	})

	t.Run("delete many", func(t *testing.T) {
		failed, err := c.DeleteMany(ctx, bucket, append(stored, prefix+"never was there"))
		if err != nil || len(failed) > 0 {
			t.Fatalf("%v, %v", failed, err)
		}
		for page, err := range c.Pages(ctx, bucket, s3client.ListOptions{Prefix: prefix}) {
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range page.Objects {
				if slices.Contains(stored, o.Key) {
					t.Errorf("%q is still there", o.Key)
				}
			}
		}
	})
}
