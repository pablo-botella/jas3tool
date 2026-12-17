package transfer

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/pablo-botella/jas3tool/internal/lock"
	"github.com/pablo-botella/jas3tool/s3client"
)

// DownloadOptions goes with an object that is being read.
type DownloadOptions struct {
	// Progress is told how much has been read so far, and of how much. It is called by
	// one goroutine at a time and should be quick.
	Progress func(done, total int64)
	// Listed is the object as a listing showed it, if there was one. It saves asking.
	Listed *s3client.Object
	// Offset and Length are for reading a piece of the object, and only matter to
	// DownloadTo. A Length of 0 is up to the end, and an Offset below 0 is counted from
	// there: -100 is the last 100 bytes.
	Offset, Length int64
	// Resume goes on with a download to the same file that was interrupted, if the
	// object is still the same. And if this one is interrupted, it leaves what it has
	// next to the file, with the extension .jas3part, for the next time. It only
	// matters to what comes in parts.
	Resume bool
}

// ErrBusy is why a download with Resume fails when there is another one of the same
// file going on.
var ErrBusy = errors.New("it is already being downloaded")

// Download reads an object into a file, replacing it if it is there. The folders it
// takes are made. The file gets the date of the object.
func (m *Mover) Download(ctx context.Context, from Object, path string, opt DownloadOptions) (Result, error) {
	path, mode, err := destination(path)
	if err != nil {
		return Result{}, err
	}
	return steady(ctx, from, opt.Listed, func(o meta) (Result, error) {
		return m.download(ctx, from, o, path, mode, opt)
	})
}

// destination says which file has to be written so that path has something new, and
// with which permissions.
func destination(path string) (string, os.FileMode, error) {
	fi, err := os.Stat(path) // follows links
	if errors.Is(err, os.ErrNotExist) {
		return path, 0, os.MkdirAll(filepath.Dir(path), 0o777)
	}
	if err != nil {
		return "", 0, err
	}
	if fi.IsDir() {
		return "", 0, fmt.Errorf("%s is a folder", path)
	}
	if !fi.Mode().IsRegular() { // it would be replaced by a file, not written to
		return "", 0, fmt.Errorf("%s is not a file", path)
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return path, fi.Mode().Perm(), nil
}

func (m *Mover) download(ctx context.Context, from Object, o meta, path string, mode os.FileMode, opt DownloadOptions) (res Result, err error) {
	small := o.size <= m.part
	w, err := create(path, o, partSize(o.size, m.part), opt.Resume && !small && o.etag != "")
	if err != nil {
		return res, err
	}
	defer func() {
		// What is of an object that is no longer there, or is not what it should
		// be, is of no use to anybody.
		useless := errors.Is(err, ErrChanged) || errors.Is(err, ErrDamaged)
		err = errors.Join(err, w.close(!useless))
	}()

	p := &meter{tell: opt.Progress, total: o.size}
	sum := ""
	if small {
		if err := m.take(ctx); err != nil {
			return res, err
		}
		h := md5.New()
		err := m.whole(ctx, from, &o, io.MultiWriter(w.f, h), p)
		m.give()
		if err != nil {
			return res, err
		}
		sum = hex.EncodeToString(h.Sum(nil))
	} else {
		if !o.asked { // a listing does not say whether its ETag is an MD5
			size := o.size
			if o, err = look(ctx, from, nil); err != nil {
				return res, err
			}
			if o.size != size || o.etag != w.state.ETag {
				return res, fmt.Errorf("%v: %w", from, ErrChanged)
			}
		}
		if err := w.f.Truncate(o.size); err != nil { // better to know now that it does not fit
			return res, err
		}
		for i, done := range w.state.done {
			if done {
				_, length := piece(i, w.state.Part, o.size)
				res.Reused += length
				p.add(length)
			}
		}
		err := m.each(ctx, len(w.state.done), func(ctx context.Context, i int) error {
			if w.has(i) {
				return nil
			}
			offset, length := piece(i, w.state.Part, o.size)
			if err := m.fetch(ctx, from, &o, nil, offset, length, io.NewOffsetWriter(w.f, offset), p); err != nil {
				return err
			}
			return w.got(i)
		})
		if err != nil {
			return res, err
		}
		if o.sum != "" {
			if sum, err = sumOf(ctx, w.f, 0, o.size); err != nil {
				return res, err
			}
		}
	}
	if o.sum != "" && sum != o.sum {
		return res, fmt.Errorf("%v: %w", from, ErrDamaged)
	}
	res.Size, res.ETag, res.Checked = o.size, o.etag, o.sum != ""
	return res, w.commit(path, mode, o.modified)
}

// DownloadTo reads an object into a writer, in order. What was received is checked at
// the end, when it has already been written: after an error it is not to be used.
func (m *Mover) DownloadTo(ctx context.Context, from Object, w io.Writer, opt DownloadOptions) (Result, error) {
	o, err := look(ctx, from, opt.Listed)
	if err != nil {
		return Result{}, err
	}
	if err := m.take(ctx); err != nil {
		return Result{}, err
	}
	defer m.give()
	if opt.Offset != 0 || opt.Length != 0 {
		offset := opt.Offset
		if offset < 0 {
			offset += o.size
		}
		offset = min(max(offset, 0), o.size)
		length := o.size - offset
		if opt.Length > 0 {
			length = min(length, opt.Length)
		}
		if length > 0 {
			err = m.fetch(ctx, from, &o, nil, offset, length, w, &meter{tell: opt.Progress, total: length})
		}
		return Result{Size: length, ETag: o.etag}, err
	}
	h := md5.New()
	if err := m.whole(ctx, from, &o, io.MultiWriter(w, h), &meter{tell: opt.Progress, total: o.size}); err != nil {
		return Result{}, err
	}
	if o.sum != "" && hex.EncodeToString(h.Sum(nil)) != o.sum {
		return Result{}, fmt.Errorf("%v: %w", from, ErrDamaged)
	}
	return Result{Size: o.size, ETag: o.etag, Checked: o.sum != ""}, nil
}

// partial is a file that is not whole yet, under a name that says so. The ones that can
// be resumed have another one by their side that says which parts they have.
type partial struct {
	f     *os.File
	path  string
	notes string // where the state is written down; empty if it is not

	mu    sync.Mutex
	state state
	saved time.Time
	named bool // it is no longer partial
}

// state is what a partial file is of, and how much of it there is.
type state struct {
	ETag string `json:"etag"`
	Size int64  `json:"size"`
	Part int64  `json:"part"`
	Done string `json:"done"` // a bit for each part, in hexadecimal

	done []bool
}

// create opens the file an object is going to be read into, next to the one it will be.
func create(path string, o meta, part int64, resume bool) (*partial, error) {
	w := &partial{state: state{ETag: o.etag, Size: o.size, Part: part, done: make([]bool, pieces(part, o.size))}}
	if !resume {
		for {
			var err error
			w.path = beside(path, fmt.Sprintf(".%08x.jas3tmp", rand.Uint32()))
			w.f, err = os.OpenFile(w.path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
			if !errors.Is(err, os.ErrExist) {
				return w, err
			}
		}
	}
	w.path = beside(path, ".jas3part")
	w.notes = w.path + ".json"
	var err error
	if w.f, err = os.OpenFile(w.path, os.O_RDWR|os.O_CREATE, 0o666); err != nil {
		return nil, err
	}
	err = lock.File(w.f)
	if errors.Is(err, lock.ErrTaken) {
		err = ErrBusy
	} else {
		// Whoever had it until now may have given it its final name: then this is
		// no longer a partial file, and is not to be touched.
		mine, e1 := w.f.Stat()
		there, e2 := os.Stat(w.path)
		if e1 != nil || e2 != nil || !os.SameFile(mine, there) {
			err = ErrBusy
		}
	}
	if err != nil {
		w.f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if old, ok := w.remember(); ok && old.ETag == o.etag && old.Size == o.size {
		w.state = old
	}
	return w, nil
}

// DiscardDownload deletes what a download with Resume that was interrupted left next to a
// file, if it left anything and nobody is going on with it.
func DiscardDownload(path string) error {
	w := partial{path: beside(path, ".jas3part")}
	w.notes = w.path + ".json"
	f, err := os.OpenFile(w.path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	err = lock.File(f)
	f.Close() // what is open cannot be deleted everywhere
	if errors.Is(err, lock.ErrTaken) {
		return fmt.Errorf("%s: %w", path, ErrBusy)
	}
	os.Remove(w.notes)
	return os.Remove(w.path)
}

// remember reads the state that was written down the last time. If it cannot be
// trusted there is none.
func (w *partial) remember() (state, bool) {
	var old state
	raw, err := os.ReadFile(w.notes)
	if err != nil || json.Unmarshal(raw, &old) != nil || old.Size <= 0 || old.Part < s3client.MinPart {
		return old, false
	}
	count := pieces(old.Part, old.Size)
	bits, err := hex.DecodeString(old.Done)
	if fi, serr := w.f.Stat(); err != nil || serr != nil || fi.Size() != old.Size || len(bits) != (count+7)/8 {
		return old, false
	}
	old.done = make([]bool, count)
	for i := range old.done {
		old.done[i] = bits[i/8]>>(i%8)&1 == 1
	}
	return old, true
}

// beside is the path of a file next to another, named after it. A name that is too
// long is cut, and something that depends on all of it goes instead.
func beside(path, ext string) string {
	dir, name := filepath.Split(path)
	if len(name) > 200 {
		h := fnv.New64a()
		h.Write([]byte(name))
		cut := 160
		for cut > 0 && name[cut]&0xc0 == 0x80 { // not in the middle of a character
			cut--
		}
		name = fmt.Sprintf("%s~%016x", name[:cut], h.Sum64())
	}
	return filepath.Join(dir, name+ext)
}

func (w *partial) has(i int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state.done[i]
}

// got takes note of a part that is already in the file. It is written down now and
// then, not every time.
func (w *partial) got(i int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state.done[i] = true
	if w.notes == "" || time.Since(w.saved) < time.Second {
		return nil
	}
	return w.save()
}

// save writes down which parts the file has, once they really are in it: if the machine
// goes off, what is written down has to be true.
func (w *partial) save() error {
	if err := w.f.Sync(); err != nil {
		return err
	}
	bits := make([]byte, (len(w.state.done)+7)/8)
	for i, done := range w.state.done {
		if done {
			bits[i/8] |= 1 << (i % 8)
		}
	}
	w.state.Done = hex.EncodeToString(bits)
	raw, err := json.Marshal(w.state)
	if err != nil {
		return err
	}
	if err := os.WriteFile(w.notes+".new", raw, 0o666); err != nil {
		return err
	}
	w.saved = time.Now()
	return os.Rename(w.notes+".new", w.notes)
}

// commit gives the file its date, its permissions and its name. If the name cannot be
// given, because somebody has the old file open, it can be tried another time with no
// need to read anything.
func (w *partial) commit(path string, mode os.FileMode, modified time.Time) error {
	if w.notes != "" {
		if err := w.save(); err != nil {
			return err
		}
	}
	if mode != 0 {
		w.f.Chmod(mode) // where that means nothing it does nothing
	}
	if err := w.f.Close(); err != nil {
		return err
	}
	if !modified.IsZero() {
		os.Chtimes(w.path, time.Time{}, modified) // some file systems cannot, and it is there all the same
	}
	if err := os.Rename(w.path, path); err != nil {
		return err
	}
	w.named = true
	if w.notes != "" {
		os.Remove(w.notes)
	}
	return nil
}

// close leaves things as they have to be when the file did not get its name: kept for
// another time, if it can be and there is something worth keeping, or deleted.
func (w *partial) close(keep bool) error {
	if w.named {
		return nil
	}
	var err error
	if keep = keep && w.notes != "" && slices.Contains(w.state.done, true); keep {
		if err = w.save(); errors.Is(err, os.ErrClosed) { // commit had already saved it
			err = nil
		}
	}
	w.f.Close()
	if keep {
		return err
	}
	err = os.Remove(w.path)
	if w.notes != "" {
		os.Remove(w.notes)
	}
	return err
}
