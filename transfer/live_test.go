package transfer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/internal/live"
	"github.com/pablo-botella/jas3tool/s3client"
)

// The same on a real store, with sizes that take parts.
func TestLive(t *testing.T) {
	c, bucket, prefix := live.Store(t)
	m, err := New(Options{PartSize: 5 * mib})
	if err != nil {
		t.Fatal(err)
	}
	data := noise(33*mib+321, uint64(time.Now().UnixNano()))
	path := file(t, data)
	dir := t.TempDir()
	same := func(what, path string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s: what was read is different: %v", what, err)
		}
	}
	took := func(what string, start time.Time) {
		d := time.Since(start)
		t.Logf("%s: %v, %.1f MiB/s", what, d.Round(time.Millisecond), float64(len(data))/mib/d.Seconds())
	}
	h := s3client.Headers{ContentType: "application/x-noise", Metadata: map[string]string{"a": "b"}}
	big := Object{Client: c, Bucket: bucket, Key: prefix + "big ñ+.bin"}

	start := time.Now()
	var up, down track
	res, err := m.Upload(t.Context(), path, big, UploadOptions{Headers: h, Progress: up.tell})
	if err != nil {
		t.Fatal(err)
	}
	took("up", start)
	up.ended(t, "up", int64(len(data)))
	start = time.Now()
	if got, err := m.Download(t.Context(), big, filepath.Join(dir, "big"), DownloadOptions{Progress: down.tell}); err != nil || got.ETag != res.ETag {
		t.Fatalf("%+v, %v", got, err)
	}
	took("down", start)
	down.ended(t, "down", int64(len(data)))
	same("down", filepath.Join(dir, "big"))

	// In one piece it has an MD5.
	small, _ := New(Options{PartSize: 64 * mib})
	if _, err := small.Upload(t.Context(), path, Object{Client: c, Bucket: bucket, Key: prefix + "whole"}, UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	if res, err := m.Download(t.Context(), Object{Client: c, Bucket: bucket, Key: prefix + "whole"}, filepath.Join(dir, "whole"), DownloadOptions{}); err != nil || !res.Checked {
		t.Errorf("%+v, %v", res, err)
	}
	same("whole", filepath.Join(dir, "whole"))
	if res, err := small.Download(t.Context(), Object{Client: c, Bucket: bucket, Key: prefix + "whole"}, filepath.Join(dir, "whole"), DownloadOptions{}); err != nil || !res.Checked {
		t.Errorf("%+v, %v", res, err)
	}
	same("whole, in one piece", filepath.Join(dir, "whole"))

	// Interrupted, both ways, and resumed.
	stop := func(at int64) (context.Context, func(done, total int64)) {
		ctx, cancel := context.WithCancel(t.Context())
		return ctx, func(done, _ int64) {
			if done > at {
				cancel()
			}
		}
	}
	two, _ := New(Options{PartSize: 5 * mib, Streams: 2})
	again := Object{Client: c, Bucket: bucket, Key: prefix + "again"}
	ctx, tell := stop(18 * mib)
	if _, err := two.Upload(ctx, path, again, UploadOptions{Resume: true, Progress: tell}); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	res, err = m.Upload(t.Context(), path, again, UploadOptions{Resume: true})
	if err != nil || res.Reused == 0 {
		t.Errorf("%+v, %v", res, err)
	}
	t.Logf("resumed up: %d MiB were there", res.Reused/mib)
	ctx, tell = stop(18 * mib)
	if _, err := two.Download(ctx, again, filepath.Join(dir, "again"), DownloadOptions{Resume: true, Progress: tell}); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	res, err = m.Download(t.Context(), again, filepath.Join(dir, "again"), DownloadOptions{Resume: true})
	if err != nil || res.Reused == 0 {
		t.Errorf("%+v, %v", res, err)
	}
	t.Logf("resumed down: %d MiB were there", res.Reused/mib)
	same("again", filepath.Join(dir, "again"))

	// Around, by the store, in parts by the store, and through here.
	moved := Object{Client: c, Bucket: bucket, Key: prefix + "moved/it.bin"}
	if res, err := m.Move(t.Context(), big, moved, CopyOptions{}); err != nil || !res.InStore {
		t.Errorf("%+v, %v", res, err)
	}
	m.maxCopy = 10 * mib
	parts := Object{Client: c, Bucket: bucket, Key: prefix + "moved/in parts.bin"}
	if res, err := m.Move(t.Context(), moved, parts, CopyOptions{}); err != nil || !res.InStore {
		t.Errorf("%+v, %v", res, err)
	}
	start = time.Now()
	here := Object{Client: c, Bucket: bucket, Key: prefix + "moved/through here.bin"}
	m.walls.Store(wall{c.Endpoint(), bucket, bucket}, true)
	if res, err := m.Move(t.Context(), parts, here, CopyOptions{}); err != nil || res.InStore {
		t.Errorf("%+v, %v", res, err)
	}
	took("through here", start)
	if info, err := c.Head(t.Context(), bucket, here.Key); err != nil || info.ContentType != h.ContentType || info.Metadata["a"] != "b" {
		t.Errorf("%+v, %v", info, err)
	}
	if _, err := m.Download(t.Context(), here, filepath.Join(dir, "here"), DownloadOptions{}); err != nil {
		t.Error(err)
	}
	same("moved three times", filepath.Join(dir, "here"))
	var left []string
	for o, err := range c.Objects(t.Context(), bucket, s3client.ListOptions{Prefix: prefix}) {
		if err != nil {
			t.Fatal(err)
		}
		left = append(left, o.Key[len(prefix):])
	}
	if len(left) != 3 { // whole, again and the one that moved
		t.Errorf("%q", left)
	}

	// From a reader.
	if _, err := m.UploadFrom(t.Context(), bytes.NewReader(data), Object{Client: c, Bucket: bucket, Key: prefix + "from a reader"}, UploadOptions{}); err != nil {
		t.Error(err)
	}
	var out bytes.Buffer
	if _, err := m.DownloadTo(t.Context(), Object{Client: c, Bucket: bucket, Key: prefix + "from a reader"}, &out, DownloadOptions{}); err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Errorf("%d bytes, %v", out.Len(), err)
	}
}
