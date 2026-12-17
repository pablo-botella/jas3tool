package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/s3test"
)

const mib = 1 << 20

func store(t testing.TB, buckets ...string) *s3test.Server {
	t.Helper()
	srv := s3test.New(buckets...)
	t.Cleanup(srv.Close)
	return srv
}

func client(t testing.TB, srv *s3test.Server, change ...func(*s3client.Config)) *s3client.Client {
	t.Helper()
	cfg := s3client.Config{Endpoint: srv.URL, Region: srv.Region, PathStyle: true, AccessKey: srv.AccessKey, SecretKey: srv.SecretKey}
	for _, f := range change {
		f(&cfg)
	}
	c, err := s3client.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// mover returns one with small parts, so that tests are quick.
func mover(t testing.TB, srv *s3test.Server, part int64) *Mover {
	t.Helper()
	m, err := New(Options{Streams: 4})
	if err != nil {
		t.Fatal(err)
	}
	m.part = part
	srv.MinPart = min(srv.MinPart, part)
	return m
}

// noise is data that does not repeat, the same for the same seed.
func noise(size int, seed uint64) []byte {
	out := make([]byte, size)
	r := rand.New(rand.NewPCG(seed, 1))
	for i := range out {
		out[i] = byte(r.Uint32())
	}
	return out
}

func file(t testing.TB, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, data, 0o666); err != nil {
		t.Fatal(err)
	}
	return path
}

// track checks that the progress of something makes sense.
type track struct {
	mu                 sync.Mutex
	calls              int
	last, total, least int64
}

func (p *track) tell(done, total int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	p.last, p.total = done, total
	p.least = min(p.least, done)
}

func (p *track) ended(t *testing.T, what string, size int64) {
	t.Helper()
	if size > 0 && (p.calls == 0 || p.last != size || p.least < 0) {
		t.Errorf("%s: the progress ended at %d of %d, with %d calls, and was as low as %d", what, p.last, size, p.calls, p.least)
	}
}

func only(t *testing.T, dir string, want ...string) {
	t.Helper()
	var got []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("in the folder there is %q, and there should be %q", got, want)
	}
}

// What goes and comes back is the same, whatever its size is compared with that of a
// part, by every way there is.
func TestThereAndBack(t *testing.T) {
	const part = 1000
	srv := store(t, "b")
	c := client(t, srv)
	m := mover(t, srv, part)
	for _, size := range []int{0, 1, part - 1, part, part + 1, 2 * part, 5*part + 7, 40 * part} {
		data := noise(size, uint64(size))
		to := Object{Client: c, Bucket: "b", Key: fmt.Sprintf("file %d.txt", size)}
		what := fmt.Sprint(size, " bytes")

		var up track
		res, err := m.Upload(t.Context(), file(t, data), to, UploadOptions{Progress: up.tell, Headers: s3client.Headers{Metadata: map[string]string{"a": "b"}}})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		up.ended(t, what+" up", int64(size))
		o := srv.Get("b", to.Key)
		if !bytes.Equal(o.Data, data) || res.Size != int64(size) || res.ETag != o.ETag {
			t.Errorf("%s: what was stored is different: %+v", what, res)
		}
		if got := o.Header.Get("X-Amz-Meta-A"); got != "b" || !strings.HasPrefix(o.Header.Get("Content-Type"), "text/plain") {
			t.Errorf("%s: headers %v", what, o.Header)
		}

		dir := t.TempDir()
		path := filepath.Join(dir, "new", "folder", "x.bin")
		var down track
		res, err = m.Download(t.Context(), to, path, DownloadOptions{Progress: down.tell})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		down.ended(t, what+" down", int64(size))
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s: what was read is different: %v", what, err)
		}
		if res.Checked != (size <= part) || res.ETag != o.ETag || res.Size != int64(size) { // in parts the ETag is no MD5
			t.Errorf("%s: %+v", what, res)
		}
		if fi, err := os.Stat(path); err != nil || !fi.ModTime().Equal(o.Modified) {
			t.Errorf("%s: the file is of %v and the object of %v", what, fi.ModTime(), o.Modified)
		}
		only(t, filepath.Dir(path), "x.bin")

		var out bytes.Buffer
		if _, err := m.DownloadTo(t.Context(), to, &out, DownloadOptions{}); err != nil || !bytes.Equal(out.Bytes(), data) {
			t.Errorf("%s: what was written is different: %v", what, err)
		}
		if _, err := m.UploadFrom(t.Context(), &trickle{data: data}, Object{Client: c, Bucket: "b", Key: "from a reader"}, UploadOptions{}); err != nil || !bytes.Equal(srv.Get("b", "from a reader").Data, data) {
			t.Errorf("%s: what was stored from a reader is different: %v", what, err)
		}
	}
	if n := srv.Uploads("b"); n != 0 {
		t.Errorf("%d uploads were left half way", n)
	}
}

// trickle gives little by little.
type trickle struct{ data []byte }

func (r *trickle) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), 77)], r.data)
	r.data = r.data[n:]
	return n, nil
}

// An object stored in one piece has an MD5, and it is checked also when it is read in
// parts. Here a listing is all that is known of it.
func TestChecked(t *testing.T) {
	srv := store(t, "b")
	c := client(t, srv)
	m := mover(t, srv, 1000)
	data := noise(5500, 1)
	srv.Set("b", "k", data, nil)
	page, err := c.List(t.Context(), "b", s3client.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "x")
	for _, listed := range []*s3client.Object{nil, &page.Objects[0]} {
		res, err := m.Download(t.Context(), Object{Client: c, Bucket: "b", Key: "k"}, path, DownloadOptions{Listed: listed})
		if err != nil || !res.Checked {
			t.Errorf("%+v, %v", res, err)
		}
	}

	// A store that gives something other than what it says it has.
	srv.Get("b", "k").ETag = strings.Repeat("0123456789abcdef", 2)
	for _, part := range []int64{1000, 10000} {
		m.part = part
		if _, err := m.Download(t.Context(), Object{Client: c, Bucket: "b", Key: "k"}, path, DownloadOptions{Resume: true}); !errors.Is(err, ErrDamaged) {
			t.Errorf("%v", err)
		}
		if _, err := m.DownloadTo(t.Context(), Object{Client: c, Bucket: "b", Key: "k"}, io.Discard, DownloadOptions{}); !errors.Is(err, ErrDamaged) {
			t.Errorf("%v", err)
		}
		if _, err := m.copyThrough(t.Context(), Object{Client: c, Bucket: "b", Key: "k"}, Object{Client: c, Bucket: "b", Key: "k2"}, &meta{size: 5500}, CopyOptions{}); part == 10000 && !errors.Is(err, ErrDamaged) {
			t.Errorf("%v", err)
		}
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Errorf("the file that was there is not the same: %v", err)
	}
	only(t, dir, "x")
}

// A store and a network that fail all the time.
func TestThroughTrouble(t *testing.T) {
	srv := store(t, "b", "c")
	var mu sync.Mutex
	dice := rand.New(rand.NewPCG(3, 4))
	srv.Misbehave(func(r *http.Request) *s3test.Fault {
		mu.Lock()
		defer mu.Unlock()
		switch dice.IntN(8) {
		case 0:
			return &s3test.Fault{Status: 503, Code: "SlowDown"}
		case 1:
			return &s3test.Fault{Hang: true}
		case 2, 3:
			return &s3test.Fault{Cut: int64(1 + dice.IntN(20000))}
		}
		return nil
	})
	c := client(t, srv, func(cfg *s3client.Config) { cfg.Attempts = 15 })
	m := mover(t, srv, 30000)
	data := noise(400_000, 9)
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			to := Object{Client: c, Bucket: "b", Key: fmt.Sprint("k", i)}
			mine := data[:len(data)-i*70_000]
			src := filepath.Join(dir, fmt.Sprint("in", i))
			if err := os.WriteFile(src, mine, 0o666); err != nil {
				t.Error(err)
			}
			var up, down track
			if _, err := m.Upload(t.Context(), src, to, UploadOptions{Progress: up.tell}); err != nil {
				t.Errorf("up %d: %v", i, err)
				return
			}
			up.ended(t, "up", int64(len(mine)))
			path := filepath.Join(dir, fmt.Sprint("out", i))
			if _, err := m.Download(t.Context(), to, path, DownloadOptions{Progress: down.tell}); err != nil {
				t.Errorf("down %d: %v", i, err)
				return
			}
			down.ended(t, "down", int64(len(mine)))
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, mine) {
				t.Errorf("%d is different: %v", i, err)
			}
			moved := Object{Client: c, Bucket: "c", Key: to.Key}
			if _, err := m.Move(t.Context(), to, moved, CopyOptions{}); err != nil {
				t.Errorf("move %d: %v", i, err)
			}
		})
	}
	wg.Wait()
	if n := srv.Uploads("b") + srv.Uploads("c"); n != 0 {
		t.Errorf("%d uploads were left half way", n)
	}
	if got := srv.Keys("b"); len(got) != 0 {
		t.Errorf("left where they were: %q", got)
	}
	for i := range 6 {
		if o := srv.Get("c", fmt.Sprint("k", i)); o == nil || !bytes.Equal(o.Data, data[:len(data)-i*70_000]) {
			t.Errorf("%d is different after moving it", i)
		}
	}
}

// The answer to the request that ends an upload gets lost: the upload is done and must
// not be taken for a failure.
func TestLostAnswer(t *testing.T) {
	srv := store(t, "b")
	var lost atomic.Int32
	srv.Misbehave(func(r *http.Request) *s3test.Fault {
		if r.Method == "POST" && r.URL.Query().Has("uploadId") && lost.Add(1) == 1 {
			return &s3test.Fault{After: true}
		}
		return nil
	})
	m := mover(t, srv, 1000)
	data := noise(3500, 2)
	res, err := m.Upload(t.Context(), file(t, data), Object{Client: client(t, srv), Bucket: "b", Key: "k"}, UploadOptions{})
	if err != nil || lost.Load() != 2 {
		t.Fatalf("%v, after asking %d times", err, lost.Load())
	}
	if o := srv.Get("b", "k"); !bytes.Equal(o.Data, data) || o.ETag != res.ETag {
		t.Errorf("%+v", res)
	}
}

// stopAfter cancels when a number of requests of some kind have been served.
func stopAfter(srv *s3test.Server, n int32, cancel func(), is func(*http.Request) bool) {
	var count atomic.Int32
	srv.Misbehave(func(r *http.Request) *s3test.Fault {
		if is(r) && count.Add(1) > n {
			cancel()
			return &s3test.Fault{Delay: 20 * time.Millisecond, Hang: true}
		}
		return nil
	})
}

func isPart(r *http.Request) bool  { return r.Method == "PUT" && r.URL.Query().Has("partNumber") }
func isPiece(r *http.Request) bool { return r.Method == "GET" && r.Header.Get("Range") != "" }

// What is large goes in larger parts: the protocol allows 10,000 of them, of 5 GiB at most.
func TestPartSize(t *testing.T) {
	const gib, tib = 1 << 30, 1 << 40
	for _, c := range []struct{ size, wanted, want int64 }{
		{100 * mib, DefaultPartSize, DefaultPartSize},
		{100 * gib, DefaultPartSize, DefaultPartSize}, // in 6,400 parts
		{100 * gib, 5 * mib, 11 * mib},
		{200 * gib, DefaultPartSize, 21 * mib},
		{5 * tib, DefaultPartSize, 525 * mib}, // the largest object there can be
		{5 * tib, s3client.MaxPart, s3client.MaxPart},
	} {
		got := partSize(c.size, c.wanted)
		if n := pieces(got, c.size); got != c.want || n > s3client.MaxParts || got > s3client.MaxPart {
			t.Errorf("%d bytes, in parts of %d: %d, %d parts", c.size, c.wanted, got, n)
		}
	}
}

func TestUploadInterrupted(t *testing.T) {
	srv := store(t, "b")
	srv.PageSize = 2 // what is there is listed in more than one page, as with 6,400 parts
	m, err := New(Options{PartSize: 5 * mib, Streams: 2})
	if err != nil {
		t.Fatal(err)
	}
	c := client(t, srv)
	to := Object{Client: c, Bucket: "b", Key: "big"}
	data := noise(27*mib+5, 5)
	path := file(t, data)

	// Without Resume nothing is left behind.
	ctx, cancel := context.WithCancel(t.Context())
	stopAfter(srv, 2, cancel, isPart)
	if _, err := m.Upload(ctx, path, to, UploadOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	if n := srv.Uploads("b"); n != 0 || srv.Get("b", "big") != nil {
		t.Errorf("%d uploads were left half way", n)
	}

	// With it, the next time sends only what is missing.
	ctx, cancel = context.WithCancel(t.Context())
	stopAfter(srv, 3, cancel, isPart)
	if _, err := m.Upload(ctx, path, to, UploadOptions{Resume: true}); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	if n := srv.Uploads("b"); n != 1 {
		t.Fatalf("%d uploads to go on with", n)
	}
	srv.Misbehave(nil)
	srv.Requests()
	// Even if a part is no longer the same in the file, and others ask for other parts.
	copy(data[100:], "changed")
	if err := os.WriteFile(path, data, 0o666); err != nil {
		t.Fatal(err)
	}
	other, _ := New(Options{PartSize: 8 * mib})
	var p track
	res, err := other.Upload(t.Context(), path, to, UploadOptions{Resume: true, Progress: p.tell})
	if err != nil {
		t.Fatal(err)
	}
	p.ended(t, "resumed", int64(len(data)))
	if o := srv.Get("b", "big"); !bytes.Equal(o.Data, data) || o.ETag != res.ETag {
		t.Error("what was stored is different")
	}
	sent := 0
	for _, r := range srv.Requests() {
		if strings.Contains(r, "partNumber") {
			sent++
		}
	}
	// There were 2 or 3 of the 6 parts, and the first one changed.
	if res.Reused < 5*mib || int64(sent) != 6-res.Reused/(5*mib) {
		t.Errorf("%d bytes were there already, and %d parts were sent", res.Reused, sent)
	}
	if n := srv.Uploads("b"); n != 0 {
		t.Errorf("%d uploads were left", n)
	}
}

func TestSizeOfParts(t *testing.T) {
	const gib = 1 << 30
	part := func(number int, size int64) s3client.Part { return s3client.Part{Number: number, Size: size} }
	for _, c := range []struct {
		size, wanted int64
		there        []s3client.Part
		want         int64
	}{
		{40 * mib, 16 * mib, nil, 16 * mib},
		{40 * mib, 16 * mib, []s3client.Part{part(3, 8*mib)}, 16 * mib}, // only the last one, which is shorter
		{40 * mib, 16 * mib, []s3client.Part{part(2, 16*mib), part(3, 8*mib)}, 16 * mib},
		{40 * mib, 8 * mib, []s3client.Part{part(1, 16*mib), part(2, 16*mib)}, 16 * mib}, // sent with other settings
		{40 * mib, 5 * mib, []s3client.Part{part(1, 16*mib), part(3, 8*mib)}, 16 * mib},
		{40 * mib, 32 * mib, []s3client.Part{part(3, 8*mib)}, 16 * mib}, // the last one tells the size of the others
		{27*mib + 5, 8 * mib, []s3client.Part{part(1, 5*mib), part(2, 5*mib)}, 5 * mib},
		{100 * gib, DefaultPartSize, []s3client.Part{part(6400, DefaultPartSize)}, DefaultPartSize},
		{40 * mib, 16 * mib, []s3client.Part{part(1, 1024)}, 16 * mib}, // nothing that makes sense
		{40 * mib, 16 * mib, []s3client.Part{part(7, 16*mib)}, 16 * mib},
	} {
		there := map[int]s3client.Part{}
		for _, p := range c.there {
			there[p.Number] = p
		}
		if got := sizeOfParts(c.wanted, c.size, there); got != c.want {
			t.Errorf("%d bytes in parts of %d, with %v: %d, not %d", c.size, c.wanted, c.there, got, c.want)
		}
	}
}

// What was left of an upload is used, even if all there is is its last part.
func TestResumeWithTheLastPart(t *testing.T) {
	srv := store(t, "b")
	m := mover(t, srv, 8*mib)
	c := client(t, srv)
	to := Object{Client: c, Bucket: "b", Key: "big"}
	data := noise(21*mib, 9) // two parts of 8 MiB and one of 5
	path := file(t, data)
	id, err := c.Create(t.Context(), "b", "big", s3client.Headers{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.UploadPart(t.Context(), "b", "big", id, 3, bytes.NewReader(data[16*mib:]), 5*mib, nil); err != nil {
		t.Fatal(err)
	}
	srv.Requests()
	res, err := m.Upload(t.Context(), path, to, UploadOptions{Resume: true})
	if err != nil {
		t.Fatal(err)
	}
	if o := srv.Get("b", "big"); o == nil || !bytes.Equal(o.Data, data) {
		t.Error("what was stored is different")
	}
	var sent []string
	for _, r := range srv.Requests() {
		if strings.Contains(r, "partNumber") {
			sent = append(sent, r)
		}
	}
	if len(sent) != 2 || res.Reused != 5*mib {
		t.Errorf("%d bytes were there already, and these parts were sent: %q", res.Reused, sent)
	}
}

func TestFileChangesMeanwhile(t *testing.T) {
	srv := store(t, "b")
	m := mover(t, srv, 1000)
	for _, size := range []int{500, 5000} {
		path := file(t, noise(size, 1))
		var once sync.Once
		srv.Misbehave(func(r *http.Request) *s3test.Fault {
			if r.Method == "PUT" {
				once.Do(func() {
					f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
					if err == nil {
						_, err = f.WriteString("more")
						f.Close()
					}
					if err != nil {
						t.Error(err)
					}
				})
				return &s3test.Fault{Status: 400, Code: "XAmzContentSHA256Mismatch"}
			}
			return nil
		})
		if _, err := m.Upload(t.Context(), path, Object{Client: client(t, srv), Bucket: "b", Key: "k"}, UploadOptions{}); !errors.Is(err, ErrFileChanged) {
			t.Errorf("%d bytes: %v", size, err)
		}
		if srv.Get("b", "k") != nil || srv.Uploads("b") != 0 {
			t.Errorf("%d bytes: something was left", size)
		}
	}
}

func TestUploadRefusals(t *testing.T) {
	srv := store(t, "b")
	m := mover(t, srv, 1000)
	c := client(t, srv)
	if _, err := m.Upload(t.Context(), t.TempDir(), Object{Client: c, Bucket: "b", Key: "k"}, UploadOptions{}); err == nil {
		t.Error("a folder was stored")
	}
	if _, err := m.Upload(t.Context(), filepath.Join(t.TempDir(), "nope"), Object{Client: c, Bucket: "b", Key: "k"}, UploadOptions{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
	if _, err := m.Upload(t.Context(), file(t, noise(5000, 1)), Object{Client: c, Bucket: "nope", Key: "k"}, UploadOptions{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
	if _, err := m.UploadFrom(t.Context(), io.MultiReader(bytes.NewReader(noise(5000, 1)), broken{}), Object{Client: c, Bucket: "b", Key: "k"}, UploadOptions{}); !errors.Is(err, errBroken) {
		t.Errorf("%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	r, w := io.Pipe()
	go func() {
		w.Write(noise(2500, 1))
		time.Sleep(50 * time.Millisecond)
		cancel() // and the writer never ends
	}()
	if _, err := m.UploadFrom(ctx, r, Object{Client: c, Bucket: "b", Key: "k"}, UploadOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	if srv.Get("b", "k") != nil || srv.Uploads("b") != 0 {
		t.Error("something was left")
	}
	for _, opt := range []Options{{PartSize: 1000}, {PartSize: 6 << 30}, {Limit: 1000}, {Limit: -1}} {
		if _, err := New(opt); err == nil {
			t.Errorf("%+v was accepted", opt)
		}
	}
}

var errBroken = errors.New("broken")

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errBroken }

func TestDownloadInterrupted(t *testing.T) {
	srv := store(t, "b")
	m, err := New(Options{PartSize: 5 * mib, Streams: 2})
	if err != nil {
		t.Fatal(err)
	}
	c := client(t, srv)
	from := Object{Client: c, Bucket: "b", Key: "big"}
	data := noise(27*mib+5, 5)
	srv.Set("b", "big", data, nil)
	dir := t.TempDir()
	path := filepath.Join(dir, "big")

	ctx, cancel := context.WithCancel(t.Context())
	stopAfter(srv, 2, cancel, isPiece)
	if _, err := m.Download(ctx, from, path, DownloadOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	only(t, dir)

	interrupt := func() {
		t.Helper()
		os.Remove(path)
		ctx, cancel := context.WithCancel(t.Context())
		stopAfter(srv, 3, cancel, isPiece)
		if _, err := m.Download(ctx, from, path, DownloadOptions{Resume: true}); !errors.Is(err, context.Canceled) {
			t.Fatalf("%v", err)
		}
		only(t, dir, "big.jas3part", "big.jas3part.json")
		srv.Misbehave(nil)
		srv.Requests()
	}
	asked := func() (n int) {
		for _, r := range srv.Requests() {
			if strings.HasPrefix(r, "GET") {
				n++
			}
		}
		return n
	}

	interrupt()
	var p track
	res, err := m.Download(t.Context(), from, path, DownloadOptions{Resume: true, Progress: p.tell})
	if err != nil || res.Reused == 0 || !res.Checked {
		t.Fatalf("%+v, %v", res, err)
	}
	p.ended(t, "resumed", int64(len(data)))
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Errorf("what was read is different: %v", err)
	}
	if n := asked(); int64(n) != int64(pieces(5*mib, int64(len(data))))-res.Reused/(5*mib) {
		t.Errorf("%d bytes were there already, and %d parts were asked for", res.Reused, n)
	}
	only(t, dir, "big")

	// If the object is another one, what there was of the old one is of no use.
	interrupt()
	data = noise(21*mib, 6)
	srv.Set("b", "big", data, nil)
	if res, err := m.Download(t.Context(), from, path, DownloadOptions{Resume: true}); err != nil || res.Reused != 0 {
		t.Errorf("%+v, %v", res, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Errorf("what was read is different: %v", err)
	}
	only(t, dir, "big")

	// Notes that cannot be trusted are not trusted.
	for name, spoil := range map[string]func(){
		"broken":    func() { os.WriteFile(path+".jas3part.json", []byte(`{"etag":`), 0o666) },
		"gone":      func() { os.Remove(path + ".jas3part.json") },
		"too short": func() { os.Truncate(path+".jas3part", 10) },
	} {
		interrupt()
		spoil()
		if res, err := m.Download(t.Context(), from, path, DownloadOptions{Resume: true}); err != nil || res.Reused != 0 {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s: what was read is different: %v", name, err)
		}
		only(t, dir, "big")
	}
}

// Nobody gets a mix of two objects.
func TestObjectChangesMeanwhile(t *testing.T) {
	srv := store(t, "b")
	c := client(t, srv)
	m := mover(t, srv, 1000)
	from := Object{Client: c, Bucket: "b", Key: "k"}
	before, after := noise(9500, 1), noise(7300, 2)
	for name, do := range map[string]func() ([]byte, error){
		"to a file": func() ([]byte, error) {
			path := filepath.Join(t.TempDir(), "x")
			if _, err := m.Download(t.Context(), from, path, DownloadOptions{}); err != nil {
				return nil, err
			}
			return os.ReadFile(path)
		},
		"through here": func() ([]byte, error) {
			_, err := m.copyThroughSteady(t.Context(), from, Object{Client: c, Bucket: "b", Key: "k2"})
			if err != nil {
				return nil, err
			}
			return srv.Get("b", "k2").Data, nil
		},
	} {
		srv.Misbehave(nil)
		srv.Set("b", "k", before, nil)
		var count atomic.Int32
		srv.Misbehave(func(r *http.Request) *s3test.Fault {
			if isPiece(r) && count.Add(1) == 4 {
				srv.Set("b", "k", after, nil)
			}
			return nil
		})
		got, err := do()
		if err != nil || !bytes.Equal(got, after) {
			t.Errorf("%s: %d bytes that are not the last ones, %v", name, len(got), err)
		}
		if n := srv.Uploads("b"); n != 0 {
			t.Errorf("%s: %d uploads were left half way", name, n)
		}
	}

	// One that changes all the time cannot be read.
	var n atomic.Int64
	srv.Misbehave(func(r *http.Request) *s3test.Fault {
		if isPiece(r) {
			srv.Set("b", "k", noise(9500, uint64(n.Add(1))), nil)
		}
		return nil
	})
	dir := t.TempDir()
	if _, err := m.Download(t.Context(), from, filepath.Join(dir, "x"), DownloadOptions{Resume: true}); !errors.Is(err, ErrChanged) {
		t.Errorf("%v", err)
	}
	only(t, dir)
}

func (m *Mover) copyThroughSteady(ctx context.Context, from, to Object) (Result, error) {
	return steady(ctx, from, nil, func(o meta) (Result, error) { return m.copyThrough(ctx, from, to, &o, CopyOptions{}) })
}

func TestDownloadBusy(t *testing.T) {
	srv := store(t, "b")
	m, _ := New(Options{PartSize: 5 * mib})
	c := client(t, srv)
	from := Object{Client: c, Bucket: "b", Key: "big"}
	data := noise(12*mib, 5)
	srv.Set("b", "big", data, nil)
	path := filepath.Join(t.TempDir(), "big")
	inside, goOn := make(chan bool), make(chan bool)
	var once sync.Once
	srv.Misbehave(func(r *http.Request) *s3test.Fault {
		if isPiece(r) {
			once.Do(func() { inside <- true; <-goOn })
		}
		return nil
	})
	done := make(chan error)
	go func() {
		_, err := m.Download(t.Context(), from, path, DownloadOptions{Resume: true})
		done <- err
	}()
	<-inside
	if _, err := m.Download(t.Context(), from, path, DownloadOptions{Resume: true}); !errors.Is(err, ErrBusy) {
		t.Errorf("two at once: %v", err)
	}
	if err := DiscardDownload(path); !errors.Is(err, ErrBusy) {
		t.Errorf("discarded while it goes on: %v", err)
	}
	goOn <- true
	if err := <-done; err != nil {
		t.Error(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Errorf("what was read is different: %v", err)
	}
	only(t, filepath.Dir(path), "big")
}

// What is left for the next time can be given up.
func TestDiscard(t *testing.T) {
	srv := store(t, "b")
	m := mover(t, srv, 1000)
	c := client(t, srv)
	path := file(t, noise(9500, 1))
	for _, key := range []string{"k", "k2"} {
		ctx, cancel := context.WithCancel(t.Context())
		stopAfter(srv, 4, cancel, isPart)
		if _, err := m.Upload(ctx, path, Object{Client: c, Bucket: "b", Key: key}, UploadOptions{Resume: true}); err == nil {
			t.Fatal("it was not interrupted")
		}
	}
	srv.Misbehave(nil)
	if n := srv.Uploads("b"); n != 2 {
		t.Fatalf("%d were left", n)
	}
	for range 2 { // the second time there is nothing to do
		if err := DiscardUpload(t.Context(), Object{Client: c, Bucket: "b", Key: "k"}); err != nil {
			t.Error(err)
		}
		if n := srv.Uploads("b"); n != 1 {
			t.Errorf("%d are left, and one is of another object", n)
		}
	}

	srv.Set("b", "k", noise(9500, 2), nil)
	ctx, cancel := context.WithCancel(t.Context())
	stopAfter(srv, 4, cancel, isPiece)
	to := filepath.Join(t.TempDir(), "x")
	if _, err := m.Download(ctx, Object{Client: c, Bucket: "b", Key: "k"}, to, DownloadOptions{Resume: true}); err == nil {
		t.Fatal("it was not interrupted")
	}
	only(t, filepath.Dir(to), "x.jas3part", "x.jas3part.json")
	for range 2 {
		if err := DiscardDownload(to); err != nil {
			t.Error(err)
		}
		only(t, filepath.Dir(to))
	}
}

func TestDownloadDestinations(t *testing.T) {
	srv := store(t, "b")
	m := mover(t, srv, 1000)
	c := client(t, srv)
	from := Object{Client: c, Bucket: "b", Key: "k"}
	srv.Set("b", "k", []byte("new"), nil)

	dir := t.TempDir()
	if _, err := m.Download(t.Context(), from, dir, DownloadOptions{}); err == nil || !strings.Contains(err.Error(), "is a folder") {
		t.Errorf("%v", err)
	}
	if _, err := m.Download(t.Context(), from, os.DevNull, DownloadOptions{}); err == nil || !strings.Contains(err.Error(), "is not a file") {
		t.Errorf("%v", err)
	}
	if _, err := m.Download(t.Context(), Object{Client: c, Bucket: "b", Key: "nope"}, filepath.Join(dir, "x"), DownloadOptions{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%v", err)
	}
	only(t, dir)

	// A name as long as a file system takes.
	long := filepath.Join(dir, strings.Repeat("ñ", 120)+".txt")
	if _, err := m.Download(t.Context(), from, long, DownloadOptions{}); err != nil {
		t.Error(err)
	}
	if a, b := beside(long, ".x"), beside(long+"2", ".x"); a == b || len(filepath.Base(a)) > 200 {
		t.Errorf("%s\n%s", a, b)
	}
	os.Remove(long)

	// Through a link it is the file that changes, and it keeps its permissions.
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	if err := os.WriteFile(real, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no links here: %v", err)
	}
	if _, err := m.Download(t.Context(), from, link, DownloadOptions{}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(link)
	if got, _ := os.ReadFile(real); err != nil || string(got) != "new" || fi.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("%q, %v", got, err)
	}
	if fi, err := os.Stat(real); err != nil || fi.Mode().Perm()&0o007 != 0 && fi.Mode().Perm() != 0o666 {
		t.Errorf("%v, %v", fi.Mode(), err)
	}
}

func TestPieceOfAnObject(t *testing.T) {
	srv := store(t, "b")
	m := mover(t, srv, 1000)
	c := client(t, srv)
	srv.Set("b", "k", []byte("0123456789"), nil)
	srv.Set("b", "empty", nil, nil)
	for _, x := range []struct {
		key            string
		offset, length int64
		want           string
	}{
		{"k", 0, 0, "0123456789"}, {"k", 2, 0, "23456789"}, {"k", 2, 3, "234"}, {"k", 0, 4, "0123"}, {"k", -3, 0, "789"},
		{"k", -3, 2, "78"}, {"k", -30, 2, "01"}, {"k", 8, 30, "89"}, {"k", 10, 0, ""}, {"k", 30, 5, ""}, {"empty", -5, 0, ""}, {"empty", 0, 5, ""},
	} {
		var out bytes.Buffer
		res, err := m.DownloadTo(t.Context(), Object{Client: c, Bucket: "b", Key: x.key}, &out, DownloadOptions{Offset: x.offset, Length: x.length})
		if err != nil || out.String() != x.want || res.Size != int64(len(x.want)) {
			t.Errorf("%+v: %q, %+v, %v", x, out.String(), res, err)
		}
	}
}

type full struct{ left int }

var errFull = errors.New("no space left")

func (w *full) Write(p []byte) (int, error) {
	if w.left -= len(p); w.left < 0 {
		return 0, errFull
	}
	return len(p), nil
}

// When it is this side that fails there is no point in asking again.
func TestWriterFails(t *testing.T) {
	srv := store(t, "b")
	m := mover(t, srv, 1000)
	srv.Set("b", "k", noise(300_000, 1), nil)
	srv.Requests()
	if _, err := m.DownloadTo(t.Context(), Object{Client: client(t, srv), Bucket: "b", Key: "k"}, &full{left: 100_000}, DownloadOptions{}); !errors.Is(err, errFull) {
		t.Errorf("%v", err)
	}
	if got := srv.Requests(); len(got) != 2 {
		t.Errorf("%q", got)
	}
}

func TestLimit(t *testing.T) {
	srv := store(t, "b")
	c := client(t, srv)
	m, err := New(Options{Limit: 1 * mib})
	if err != nil {
		t.Fatal(err)
	}
	data := noise(700<<10, 1)
	path := file(t, data)
	start := time.Now()
	if _, err := m.Upload(t.Context(), path, Object{Client: c, Bucket: "b", Key: "k"}, UploadOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Download(t.Context(), Object{Client: c, Bucket: "b", Key: "k"}, path, DownloadOptions{}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 1200*time.Millisecond || d > 4*time.Second {
		t.Errorf("1.4 MiB at 1 MiB a second took %v", d)
	}
	if m, _ := New(Options{Limit: 128 << 10, Streams: 8}); m.Streams() != 2 {
		t.Errorf("%d streams for so little", m.Streams())
	}
	// It does not keep anybody waiting once it is over.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	slow, _ := New(Options{Limit: slowest})
	start = time.Now()
	if _, err := slow.Upload(ctx, path, Object{Client: c, Bucket: "b", Key: "k"}, UploadOptions{}); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}

func TestStreamsAreShared(t *testing.T) {
	srv := store(t, "b")
	var now, most atomic.Int32
	srv.Misbehave(func(r *http.Request) *s3test.Fault {
		n := now.Add(1)
		for {
			if seen := most.Load(); n <= seen || most.CompareAndSwap(seen, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		now.Add(-1)
		return nil
	})
	m := mover(t, srv, 1000) // 4 streams
	c := client(t, srv)
	var wg sync.WaitGroup
	for i := range 5 {
		path := file(t, noise(i*4000+500, 1))
		wg.Go(func() {
			if _, err := m.Upload(t.Context(), path, Object{Client: c, Bucket: "b", Key: fmt.Sprint(i)}, UploadOptions{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := most.Load(); n < 3 || n > 9 { // 4 with data, and at most one of each that has none
		t.Errorf("%d requests at once", n)
	}
}
