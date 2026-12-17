package transfer

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pablo-botella/jas3tool/s3client"
)

// UploadOptions goes with something that is being stored.
type UploadOptions struct {
	// Headers is what the object will say of itself. Without a ContentType, it is
	// worked out by [TypeOf].
	Headers s3client.Headers
	// Progress is told how much is stored so far, and of how much, which is -1 when it
	// is not known. It can go back, when something has to be sent again. It is called
	// by one goroutine at a time and should be quick.
	Progress func(done, total int64)
	// Resume goes on with an upload of the same object that was interrupted, if the
	// store has one, sending only the parts that are missing or are no longer the same
	// in the file. And if this one is interrupted, it leaves the parts in the store for
	// the next time. It only matters to what goes in parts.
	Resume bool
}

// ErrFileChanged is why an upload fails when somebody writes to the file meanwhile:
// what was sent would be neither the old one nor the new one.
var ErrFileChanged = errors.New("the file changed while it was being read")

// Upload stores a file as an object, replacing the one of that name if there is one.
func (m *Mover) Upload(ctx context.Context, path string, to Object, opt UploadOptions) (Result, error) {
	if err := to.writable(); err != nil {
		return Result{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return Result{}, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return Result{}, err
	}
	if !before.Mode().IsRegular() {
		return Result{}, fmt.Errorf("%s is not a file", path)
	}
	size := before.Size()
	if opt.Headers.ContentType == "" {
		head := make([]byte, min(size, lookAt))
		n, err := f.ReadAt(head, 0)
		if err != nil && err != io.EOF {
			return Result{}, err
		}
		opt.Headers.ContentType = TypeOf(head[:n], to.Key, path)
	}
	same := func() error {
		after, err := f.Stat()
		if err == nil && (after.Size() != size || !after.ModTime().Equal(before.ModTime())) {
			err = fmt.Errorf("%s: %w", path, ErrFileChanged)
		}
		return err
	}
	res, err := m.upload(ctx, f, size, to, opt, same)
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrFileChanged) {
		// A file that came out short, or a store that received something other than
		// what had been signed, are often the same thing seen from elsewhere.
		if why := same(); errors.Is(why, ErrFileChanged) {
			err = why
		}
	}
	return res, err
}

func (m *Mover) upload(ctx context.Context, r io.ReaderAt, size int64, to Object, opt UploadOptions, same func() error) (Result, error) {
	p := &meter{tell: opt.Progress, total: size}
	res := Result{Size: size}
	if size <= m.part {
		if err := m.take(ctx); err != nil {
			return res, err
		}
		defer m.give()
		var err error
		res.ETag, err = to.Client.Put(ctx, to.Bucket, to.Key, r, size, s3client.PutOptions{Headers: opt.Headers, Sent: m.counter(ctx, p)})
		return res, err
	}

	part := partSize(size, m.part)
	var id string
	var there map[int]s3client.Part
	var err error
	if opt.Resume {
		if id, there, err = unfinished(ctx, to); err != nil {
			return res, err
		}
		part = sizeOfParts(part, size, there)
	}
	if id == "" {
		if id, err = to.Client.Create(ctx, to.Bucket, to.Key, opt.Headers); err != nil {
			return res, err
		}
	}
	var reused atomic.Int64
	parts := make([]s3client.Part, pieces(part, size))
	err = m.each(ctx, len(parts), func(ctx context.Context, i int) error {
		offset, length := piece(i, part, size)
		if t, ok := there[i+1]; ok && t.Size == length {
			sum, err := sumOf(ctx, r, offset, length)
			if err != nil {
				return err
			}
			if sum == t.ETag {
				parts[i] = t
				reused.Add(length)
				p.add(length)
				return nil
			}
		}
		var err error
		parts[i], err = to.Client.UploadPart(ctx, to.Bucket, to.Key, id, i+1, io.NewSectionReader(r, offset, length), length, m.counter(ctx, p))
		return err
	})
	res.Reused = reused.Load()
	if err == nil {
		err = same()
	}
	if err == nil {
		res.ETag, err = complete(ctx, to, id, parts, size)
	}
	if err != nil && !opt.Resume {
		err = errors.Join(err, abort(ctx, to, id))
	}
	return res, err
}

// sizeOfParts is how large the parts of an upload that goes on are, after the ones the
// store already has: the size wanted if those are where it puts them, or else the size
// that puts the most of them where they are. The store does not say where a part began,
// so a part is where a size puts it if a part of that size and with its number would be
// as long. The last one, which is shorter, tells the size of the others too. Of two sizes
// that do as well the one wanted stays, or else the larger, which takes fewer requests.
func sizeOfParts(wanted, size int64, there map[int]s3client.Part) int64 {
	numbers := slices.Sorted(maps.Keys(there))
	fit := func(part int64) (n int) {
		if part < min(wanted, s3client.MinPart) || part > s3client.MaxPart || pieces(part, size) > s3client.MaxParts {
			return -1
		}
		for _, number := range numbers {
			if number >= 1 && number <= pieces(part, size) {
				if _, length := piece(number-1, part, size); length == there[number].Size {
					n++
				}
			}
		}
		return n
	}
	best, most := wanted, fit(wanted)
	for _, number := range numbers {
		if most == len(there) {
			break
		}
		t := there[number]
		guesses := []int64{t.Size}
		if number > 1 && t.Size < size && (size-t.Size)%int64(number-1) == 0 { // the last one
			guesses = append(guesses, (size-t.Size)/int64(number-1))
		}
		for _, g := range guesses {
			if n := fit(g); n > most || n == most && best != wanted && g > best {
				best, most = g, n
			}
		}
	}
	return best
}

// unfinished looks for the last upload of an object that was left half way, and for
// the parts of it the store has.
func unfinished(ctx context.Context, to Object) (id string, parts map[int]s3client.Part, err error) {
	var refused *s3client.Error // by a store that cannot say: for us, it has none
	var last time.Time
	for u, err := range to.Client.Uploads(ctx, to.Bucket, to.Key) {
		if errors.As(err, &refused) {
			break
		}
		if err != nil {
			return "", nil, err
		}
		if u.Key == to.Key && (id == "" || u.Started.After(last)) {
			id, last = u.ID, u.Started
		}
	}
	if id == "" {
		return "", nil, nil
	}
	have, err := to.Client.Parts(ctx, to.Bucket, to.Key, id)
	if errors.As(err, &refused) {
		return "", nil, nil
	}
	parts = make(map[int]s3client.Part, len(have))
	for _, p := range have {
		parts[p.Number] = p
	}
	return id, parts, err
}

// DiscardUpload gives up the uploads of an object that were left half way, whoever began
// them, and so deletes the parts the store has of them.
func DiscardUpload(ctx context.Context, to Object) error {
	for u, err := range to.Client.Uploads(ctx, to.Bucket, to.Key) {
		if err != nil {
			return err
		}
		if u.Key != to.Key {
			continue
		}
		if err := to.Client.Abort(ctx, to.Bucket, to.Key, u.ID); err != nil {
			return err
		}
	}
	return nil
}

// complete puts the parts of an object together.
func complete(ctx context.Context, to Object, id string, parts []s3client.Part, size int64) (etag string, err error) {
	etag, err = to.Client.Complete(ctx, to.Bucket, to.Key, id, parts)
	var e *s3client.Error
	if errors.As(err, &e) && e.Code == "NoSuchUpload" {
		// Either somebody aborted it, or it was done the first time it was asked for
		// and the answer got lost on the way. The object says which of the two.
		want := etagOf(parts)
		if info, herr := to.Client.Head(ctx, to.Bucket, to.Key); herr == nil && info.Size == size && info.ETag == want {
			return want, nil
		}
	}
	return etag, err
}

// etagOf is the ETag stores give to an object made of these parts: the MD5 of their
// MD5s, and how many they were.
func etagOf(parts []s3client.Part) string {
	h := md5.New()
	for _, p := range parts {
		sum, err := hex.DecodeString(p.ETag)
		if err != nil {
			return ""
		}
		h.Write(sum)
	}
	return fmt.Sprintf("%x-%d", h.Sum(nil), len(parts))
}

// abort gives up an upload, also when the reason is that everything has been canceled.
// An error of its own only tells that the store keeps parts nobody will use.
func abort(ctx context.Context, to Object, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := to.Client.Abort(ctx, to.Bucket, to.Key, id); err != nil {
		return fmt.Errorf("the parts already sent are still in the store: %w", err)
	}
	return nil
}

// UploadFrom stores as an object all that a reader gives until its end. How much that
// is need not be known, so it is kept in memory until it is sent: as many parts as
// there are streams, and one more. They cannot be more than the protocol allows, 10,000:
// for more than 160 GB the Mover needs larger parts. Resume does nothing here, because
// what was read is gone.
func (m *Mover) UploadFrom(ctx context.Context, r io.Reader, to Object, opt UploadOptions) (Result, error) {
	if err := to.writable(); err != nil {
		return Result{}, err
	}
	data, last, err := next(ctx, r, m.part)
	if err != nil {
		return Result{}, err
	}
	if opt.Headers.ContentType == "" {
		opt.Headers.ContentType = TypeOf(data[:min(len(data), lookAt)], to.Key)
	}
	if last {
		opt.Resume = false
		return m.upload(ctx, bytes.NewReader(data), int64(len(data)), to, opt, nil)
	}

	id, err := to.Client.Create(ctx, to.Bucket, to.Key, opt.Headers)
	if err != nil {
		return Result{}, err
	}
	var res Result
	var mu sync.Mutex
	var parts []s3client.Part
	p := &meter{tell: opt.Progress, total: -1}
	working, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for n := 1; err == nil && len(data) > 0; n++ {
		if n > s3client.MaxParts {
			err = fmt.Errorf("it does not fit in %d parts of %d bytes: it takes larger parts", s3client.MaxParts, m.part)
			break
		}
		if err = m.take(working); err != nil {
			break
		}
		sending := data
		res.Size += int64(len(sending))
		wg.Go(func() {
			defer m.give()
			done, err := to.Client.UploadPart(working, to.Bucket, to.Key, id, n, bytes.NewReader(sending), int64(len(sending)), m.counter(working, p))
			if err != nil {
				cancel(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for len(parts) < n { // they do not end in order
				parts = append(parts, s3client.Part{})
			}
			parts[n-1] = done
		})
		if data = nil; !last {
			data, last, err = next(working, r, m.part)
		}
	}
	if err != nil {
		cancel(err) // the first one to fail is the one that counts
	}
	wg.Wait()
	if err = context.Cause(working); err == nil {
		res.ETag, err = complete(ctx, to, id, parts, res.Size)
	}
	if err != nil {
		err = errors.Join(err, abort(ctx, to, id))
	}
	return res, err
}

// next reads up to size bytes, and tells whether they are the last ones. It does not
// wait for a reader that gives nothing once the context is over.
func next(ctx context.Context, r io.Reader, size int64) (data []byte, last bool, err error) {
	type answer struct {
		n   int
		err error
	}
	buf := make([]byte, size)
	done := make(chan answer, 1)
	go func() {
		n, err := io.ReadFull(r, buf)
		done <- answer{n, err}
	}()
	select {
	case <-ctx.Done():
		return nil, false, context.Cause(ctx)
	case a := <-done:
		if a.err == io.EOF || a.err == io.ErrUnexpectedEOF {
			return buf[:a.n], true, nil
		}
		return buf[:a.n], false, a.err
	}
}
