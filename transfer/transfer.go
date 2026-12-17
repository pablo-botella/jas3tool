// Package transfer moves whole objects: from files to a store and back, and from one
// place to another, be it in the same store or in two that know nothing of each other.
//
//	m, err := transfer.New(transfer.Options{})
//	to := transfer.Object{Client: c, Bucket: "photos", Key: "2026/beach.jpg"}
//	res, err := m.Upload(ctx, "beach.jpg", to, transfer.UploadOptions{})
//
// What is large goes in parts, several at once. A connection that breaks goes on where
// it was, and with Resume so does a program that was stopped. What is being written is
// never seen half done: a file takes its name once it is whole, as an object does in
// the store. And nothing that moves is deleted until its copy is known to be there.
//
// It is built on the s3client package, which makes the requests and tries them again.
package transfer

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/pablo-botella/jas3tool/s3client"
)

const (
	DefaultStreams  = 8
	DefaultPartSize = 16 << 20

	// slowest is what a stream should get at least when there is a limit: with less,
	// the store takes it for a dead connection.
	slowest = 64 << 10
)

// Options are common to all that a Mover moves. The zero value is fine.
type Options struct {
	// Streams is how many requests with data go at once, among all the transfers of
	// the Mover, however many there are; 0 is DefaultStreams.
	Streams int
	// PartSize is how much goes in one request. What is larger goes in parts of this
	// size, or of a larger one if it takes more than the protocol allows; 0 is
	// DefaultPartSize.
	PartSize int64
	// Limit is how many bytes a second go at most, all together; 0 is as many as
	// there can be.
	Limit int64
}

// Mover moves objects. It is safe for concurrent use: the transfers of one Mover share
// its streams and its limit.
type Mover struct {
	part    int64
	maxCopy int64 // what the store copies in one request
	slots   chan struct{}
	limit   *limiter

	// walls are the pairs of buckets the store said it does not copy between.
	walls sync.Map
}

// New returns a Mover.
func New(opt Options) (*Mover, error) {
	if opt.PartSize == 0 {
		opt.PartSize = DefaultPartSize
	}
	if opt.PartSize < s3client.MinPart || opt.PartSize > s3client.MaxPart {
		return nil, fmt.Errorf("parts of %d bytes are not possible: the protocol allows from 5 MiB to 5 GiB", opt.PartSize)
	}
	if opt.Limit < 0 || opt.Limit > 0 && opt.Limit < slowest {
		return nil, fmt.Errorf("a limit of %d bytes a second is too low: the least is %d", opt.Limit, slowest)
	}
	if opt.Streams <= 0 {
		opt.Streams = DefaultStreams
	}
	m := &Mover{part: opt.PartSize, maxCopy: s3client.MaxPut}
	if opt.Limit > 0 {
		m.limit = &limiter{rate: float64(opt.Limit)}
		opt.Streams = int(min(int64(opt.Streams), opt.Limit/slowest))
	}
	m.slots = make(chan struct{}, opt.Streams)
	return m, nil
}

// Streams is how many requests with data go at once.
func (m *Mover) Streams() int { return cap(m.slots) }

// Object is one object of a store, or the place for one.
type Object struct {
	Client      *s3client.Client
	Bucket, Key string
	// Version is one of the versions of the object, to read it, in a bucket that keeps
	// them. Empty is the latest, and the only one that can be written.
	Version string
}

func (o Object) String() string {
	name := "s3://" + o.Bucket + "/" + o.Key
	if o.Version != "" {
		name += " (version " + o.Version + ")"
	}
	return name
}

// Is tells whether two are the same object, whoever the two clients ask as and
// whichever the versions.
func (o Object) Is(other Object) bool {
	return o.Bucket == other.Bucket && o.Key == other.Key && sameEndpoint(o.Client, other.Client)
}

func sameEndpoint(a, b *s3client.Client) bool { return a == b || a.Endpoint() == b.Endpoint() }

// Result is how a transfer went.
type Result struct {
	Size int64
	ETag string // of the object stored or read
	// Reused is how much of it was there already, from a time it was interrupted.
	Reused int64
	// InStore tells that the store made the copy by itself: the data did not go
	// through here.
	InStore bool
	// Checked tells that what was written is what the store has, by its MD5. Not
	// every object has one.
	Checked bool
}

// writable tells whether something can be stored there.
func (o Object) writable() error {
	if o.Version != "" {
		return fmt.Errorf("%v: what is stored is always a new version", o)
	}
	return nil
}

// ErrDamaged is why something fails when what was received is not what the store has.
var ErrDamaged = errors.New("what was received does not have the MD5 the store says")

// ErrChanged is why something fails when the object is replaced by another one while it
// is being read, every time it is tried.
var ErrChanged = errors.New("the object changed while it was being read")

// meta is what has to be known of an object to read it.
type meta struct {
	size     int64
	etag     string
	modified time.Time

	// What follows is not in a listing, but in any answer about the object.
	asked   bool
	sum     string // the MD5 of its data, if there is one
	headers s3client.Headers
}

func (o *meta) learn(info *s3client.Info) {
	o.asked, o.etag, o.modified, o.headers = true, info.ETag, info.Modified, info.Headers
	o.sum, _ = info.MD5()
}

// look finds out what an object is, unless a listing has already said it.
func look(ctx context.Context, from Object, listed *s3client.Object) (meta, error) {
	if listed != nil {
		return meta{size: listed.Size, etag: listed.ETag, modified: listed.Modified}, nil
	}
	info, err := from.Client.HeadVersion(ctx, from.Bucket, from.Key, from.Version)
	if err != nil {
		return meta{}, err
	}
	if info.Size < 0 {
		return meta{}, fmt.Errorf("the store does not say how large %v is", from)
	}
	o := meta{size: info.Size}
	o.learn(info)
	return o, nil
}

// steady does something with an object, and does it again if somebody replaced it
// since it was looked at: what counts is what there is now.
func steady(ctx context.Context, from Object, listed *s3client.Object, do func(meta) (Result, error)) (Result, error) {
	for try := 1; ; try++ {
		o, err := look(ctx, from, listed)
		if err != nil {
			return Result{}, err
		}
		res, err := do(o)
		if err == nil || !errors.Is(err, ErrChanged) || try == 3 {
			return res, err
		}
		listed = nil
	}
}

// take waits for a free stream and takes it.
func (m *Mover) take(ctx context.Context) error {
	if ctx.Err() != nil { // select would pick one of the two at random
		return context.Cause(ctx)
	}
	select {
	case m.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (m *Mover) give() { <-m.slots }

// each does n pieces of work, as many at once as there are streams. It returns the
// first error, when none of them is running any more; the others are not started.
func (m *Mover) each(ctx context.Context, n int, work func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for i := range n {
		if m.take(ctx) != nil {
			break
		}
		wg.Go(func() {
			defer m.give()
			if err := work(ctx, i); err != nil {
				cancel(err)
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx) // nil if nobody canceled
}

// partSize is how large the parts of something have to be so that there are not more
// than the protocol allows.
func partSize(size, wanted int64) int64 {
	least := (size + s3client.MaxParts - 1) / s3client.MaxParts
	if least <= wanted {
		return wanted
	}
	const mib = 1 << 20
	return (least + mib - 1) / mib * mib
}

// piece is where part i, from 0, of something begins and how long it is.
func piece(i int, part, size int64) (offset, length int64) {
	offset = int64(i) * part
	return offset, min(part, size-offset)
}

func pieces(part, size int64) int { return int((size + part - 1) / part) }

// meter adds up how the streams of one transfer go.
type meter struct {
	tell func(done, total int64)

	mu          sync.Mutex
	done, total int64
}

func (p *meter) add(n int64) {
	if p.tell == nil || n == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.done += n
	p.tell(p.done, p.total)
}

// counter returns what one request tells its progress to. When the request is made
// again, what it had sent no longer counts.
func (m *Mover) counter(ctx context.Context, p *meter) func(total int64) {
	var last int64
	return func(total int64) {
		moved := total - last
		last = total
		p.add(moved)
		if moved < 0 {
			moved = total
		}
		m.limit.wait(ctx, moved)
	}
}

// limiter spreads what moves over time.
type limiter struct {
	rate float64 // bytes a second

	mu   sync.Mutex
	free time.Time // when all that has gone so far is paid for
}

func (l *limiter) wait(ctx context.Context, n int64) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if now := time.Now(); l.free.Before(now) {
		l.free = now
	}
	l.free = l.free.Add(time.Duration(float64(n) / l.rate * float64(time.Second)))
	wait := time.Until(l.free)
	l.mu.Unlock()
	select {
	case <-time.After(wait):
	case <-ctx.Done():
	}
}

// get starts reading an object, or a piece of it, as long as it is the one that was
// looked at.
func get(ctx context.Context, from Object, o *meta, offset, length int64) (*s3client.Data, error) {
	opt := s3client.GetOptions{Version: from.Version, IfMatch: o.etag}
	if length < o.size { // all of it is asked for with no more ado
		opt.Offset, opt.Length = offset, length
	}
	d, err := from.Client.Get(ctx, from.Bucket, from.Key, opt)
	var e *s3client.Error
	if errors.As(err, &e) && (e.Status == http.StatusPreconditionFailed || e.Status == http.StatusRequestedRangeNotSatisfiable) {
		return nil, fmt.Errorf("%v: %w", from, ErrChanged)
	}
	if err != nil {
		return nil, err
	}
	if d.Size >= 0 && d.Size != o.size {
		d.Close()
		return nil, fmt.Errorf("%v: %w", from, ErrChanged)
	}
	return d, nil
}

// whole reads an object from beginning to end. Its first answer says of it what a
// listing does not.
func (m *Mover) whole(ctx context.Context, from Object, o *meta, w io.Writer, p *meter) error {
	d, err := get(ctx, from, o, 0, o.size)
	if err != nil {
		return err
	}
	o.learn(&d.Info)
	return m.fetch(ctx, from, o, d, 0, o.size, w, p)
}

// fetch reads length bytes of an object from offset on and writes them to w. d is what
// has already been asked for, if anything was. When the connection breaks it goes on
// where it was, as long as it gets somewhere.
func (m *Mover) fetch(ctx context.Context, from Object, o *meta, d *s3client.Data, offset, length int64, w io.Writer, p *meter) error {
	for idle := 0; ; {
		if d == nil {
			var err error
			if d, err = get(ctx, from, o, offset, length); err != nil {
				return err
			}
		}
		got, err := m.drain(ctx, w, d, length, p)
		d.Close()
		d = nil
		offset, length = offset+got, length-got
		var here *writeError
		switch {
		case errors.As(err, &here):
			return here.err
		case length == 0:
			return nil
		case ctx.Err() != nil:
			return context.Cause(ctx)
		case got > 0:
			idle = 0
			continue
		}
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		if idle++; idle == 5 {
			return fmt.Errorf("%v stopped coming with %d bytes to go: %w", from, length, err)
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Duration(idle) * 500 * time.Millisecond):
		}
	}
}

// writeError is what went wrong on this side: asking again would not help.
type writeError struct{ err error }

func (e *writeError) Error() string { return e.err.Error() }

var buffers = sync.Pool{New: func() any { return new([64 << 10]byte) }}

// drain copies what comes, and no more than was asked for.
func (m *Mover) drain(ctx context.Context, w io.Writer, r io.Reader, length int64, p *meter) (got int64, err error) {
	buf := buffers.Get().(*[64 << 10]byte)
	defer buffers.Put(buf)
	for {
		n, err := r.Read(buf[:])
		if n = int(min(int64(n), length-got)); n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return got, &writeError{err}
			}
			got += int64(n)
			p.add(int64(n))
			m.limit.wait(ctx, int64(n))
		}
		if err == io.EOF {
			return got, nil
		}
		if err != nil {
			return got, err
		}
	}
}

// sumOf works out the MD5 of a piece of something, in hexadecimal.
func sumOf(ctx context.Context, r io.ReaderAt, offset, length int64) (string, error) {
	h := md5.New()
	buf := buffers.Get().(*[64 << 10]byte)
	defer buffers.Put(buf)
	s := io.NewSectionReader(r, offset, length)
	for {
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		n, err := s.Read(buf[:])
		h.Write(buf[:n])
		if err == io.EOF {
			return hex.EncodeToString(h.Sum(nil)), nil
		}
		if err != nil {
			return "", err
		}
	}
}
