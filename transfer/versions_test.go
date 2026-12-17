package transfer

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pablo-botella/jas3tool/internal/live"
	"github.com/pablo-botella/jas3tool/s3client"
)

// What there was can be read and copied like what there is, in one piece or in parts,
// and nothing is written to it.
func TestOldVersions(t *testing.T) {
	srv := store(t, "a", "b")
	srv.Versioned = true
	c := client(t, srv)
	m := mover(t, srv, 1000)
	m.maxCopy = 3000
	for _, size := range []int{10, 2500, 7000} {
		key := fmt.Sprint("k", size)
		old, now := noise(size, 1), noise(size, 2)
		srv.Set("a", key, old, nil)
		srv.Set("a", key, now, nil)
		var id string
		for v, err := range c.Versions(t.Context(), "a", s3client.ListOptions{Prefix: key}) {
			if err != nil {
				t.Fatal(err)
			}
			id = v.ID // the last one is the oldest
		}
		from := Object{Client: c, Bucket: "a", Key: key, Version: id}

		path := filepath.Join(t.TempDir(), "f")
		if res, err := m.Download(t.Context(), from, path, DownloadOptions{Resume: true}); err != nil || !res.Checked {
			t.Errorf("%d: %+v, %v", size, res, err)
		} else if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, old) {
			t.Errorf("%d: what was read is another one, %v", size, err)
		}
		to := Object{Client: c, Bucket: "b", Key: key}
		if res, err := m.Copy(t.Context(), from, to, CopyOptions{}); err != nil || !res.InStore || !bytes.Equal(srv.Get("b", key).Data, old) {
			t.Errorf("%d: %+v, %v", size, res, err)
		}
		other := Object{Client: client(t, srv), Bucket: "b", Key: key + "-through"}
		if _, err := m.copyThroughSteady(t.Context(), from, other); err != nil || !bytes.Equal(srv.Get("b", other.Key).Data, old) {
			t.Errorf("%d through here: %v", size, err)
		}
		same := Object{Client: c, Bucket: "a", Key: key}
		if _, err := m.Copy(t.Context(), from, same, CopyOptions{}); err != nil || !bytes.Equal(srv.Get("a", key).Data, old) {
			t.Errorf("%d onto itself: %v", size, err)
		}

		if _, err := m.Move(t.Context(), from, to, CopyOptions{}); err == nil || !strings.Contains(err.Error(), "can be copied, and not moved") {
			t.Errorf("%v", err)
		}
		for _, err := range []error{
			second(m.Copy(t.Context(), same, from, CopyOptions{Headers: &s3client.Headers{}})),
			second(m.Copy(t.Context(), to, from, CopyOptions{})),
			second(m.Upload(t.Context(), path, from, UploadOptions{})),
			second(m.UploadFrom(t.Context(), strings.NewReader("x"), from, UploadOptions{})),
		} {
			if err == nil || !strings.Contains(err.Error(), "what is stored is always a new version") {
				t.Errorf("%v", err)
			}
		}
	}
}

func second(_ Result, err error) error { return err }

// lose deletes some objects in several ways, and checks which ones are found.
func lose(t *testing.T, c *s3client.Client, bucket, prefix string) {
	t.Helper()
	put := func(key, data string) {
		t.Helper()
		if _, err := c.Put(t.Context(), bucket, prefix+key, strings.NewReader(data), int64(len(data)), s3client.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	del := func(key string) {
		t.Helper()
		if err := c.Delete(t.Context(), bucket, prefix+key); err != nil {
			t.Fatal(err)
		}
	}
	put("here", "x")
	put("once", "1")
	del("once")
	put("twice", "22")
	del("twice")
	del("twice")
	del("never") // the store marks what was not there, and there is nothing to bring back
	put("z/back", "old")
	del("z/back")
	put("z/back", "new") // deleted, and stored again
	put("z/changed", "old")
	put("z/changed", "new one")
	del("z/changed")
	tree := Tree{Client: c, Bucket: bucket, Prefix: prefix}
	var got []string
	for o, err := range tree.Deleted(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s:%d:%d", strings.TrimPrefix(o.Key, prefix), o.Size, len(o.Marks)))
		if failed, err := c.DeleteVersions(t.Context(), bucket, o.Marks); err != nil || len(failed) > 0 {
			t.Errorf("%v, %v", failed, err)
		}
		if info, err := c.Head(t.Context(), bucket, o.Key); err != nil || info.Size != o.Size || info.VersionID != o.ID {
			t.Errorf("%q is not back: %+v, %v", o.Key, info, err)
		}
	}
	// Some stores do not mark again what is already marked.
	if s := strings.Replace(strings.Join(got, " "), "twice:2:1", "twice:2:2", 1); s != "once:1:1 twice:2:2 z/changed:7:1" {
		t.Errorf("found %s", s)
	}
	if _, err := c.Head(t.Context(), bucket, prefix+"never"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
}

func TestDeleted(t *testing.T) {
	srv := store(t, "b")
	srv.Versioned, srv.PageSize = true, 2
	lose(t, client(t, srv), "b", "x/")
}

func TestLiveDeleted(t *testing.T) {
	c, bucket, prefix := live.Store(t)
	if state, err := c.Versioning(t.Context(), bucket); err != nil || state != s3client.VersionsEnabled {
		t.Skipf("the bucket keeps no versions: %q, %v", state, err)
	}
	lose(t, c, bucket, prefix)
}
