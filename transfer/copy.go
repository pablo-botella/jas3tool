package transfer

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"

	"github.com/pablo-botella/jas3tool/s3client"
)

// CopyOptions goes with an object that is being copied or moved.
type CopyOptions struct {
	// Headers replaces what the object says of itself; nil keeps it. With it, an
	// object can be copied onto itself, as it can if what is copied is an old version.
	Headers *s3client.Headers
	// Progress is told how much has been copied so far, and of how much. When the store
	// makes the copy by itself it knows nothing until the end.
	Progress func(done, total int64)
	// Listed is the object as a listing showed it, if there was one. It saves asking.
	Listed *s3client.Object
}

// ErrSame is why nothing is copied or moved onto itself.
var ErrSame = errors.New("it is the same object")

// copyPart is how large the parts are that the store copies by itself.
const copyPart = 512 << 20

// Copy makes a copy of an object, replacing what there is of that name. If both are in
// the same store it is the store that makes it, and the data does not come out of it;
// if not, or if the store says that it does not copy between those two buckets, it goes
// through here.
func (m *Mover) Copy(ctx context.Context, from, to Object, opt CopyOptions) (Result, error) {
	res, _, err := m.copy(ctx, from, to, opt)
	return res, err
}

// Move copies an object and deletes the original, once it is known that the copy is
// there and whole. If it fails, the original is where it was.
func (m *Mover) Move(ctx context.Context, from, to Object, opt CopyOptions) (Result, error) {
	if from.Is(to) {
		return Result{}, fmt.Errorf("%v: %w", from, ErrSame)
	}
	if from.Version != "" {
		return Result{}, fmt.Errorf("%v: a version can be copied, and not moved", from)
	}
	res, o, err := m.copy(ctx, from, to, opt)
	if err != nil {
		return res, err
	}
	if err = verify(ctx, from, to, o, res); err == nil {
		err = from.Client.Delete(ctx, from.Bucket, from.Key)
	}
	if err != nil {
		err = fmt.Errorf("%v was copied and not deleted: %w", from, err)
	}
	return res, err
}

// verify makes sure that the original is no longer needed.
func verify(ctx context.Context, from, to Object, o meta, res Result) error {
	if res.InStore && res.ETag != "" && res.ETag == o.etag {
		return nil // the store itself says that it is the same
	}
	copied, err := look(ctx, to, nil)
	if err != nil {
		return err
	}
	if copied.size != o.size || res.ETag != "" && copied.etag != res.ETag {
		return fmt.Errorf("%v is not what was copied there", to)
	}
	if res.InStore {
		return nil
	}
	// Two stores that look different can be the same one under two names, and then the
	// copy was written over the original and is the only one there is. In that case, or
	// if somebody else wrote there meanwhile, the original is not the one it was.
	now, err := look(ctx, from, nil)
	if err != nil {
		return err
	}
	if now.etag != o.etag || !now.modified.Equal(o.modified) {
		return ErrChanged
	}
	return nil
}

// wall is a pair of buckets the store does not copy between.
type wall struct{ endpoint, from, to string }

// copy makes the copy, and returns what the original was when it was made.
func (m *Mover) copy(ctx context.Context, from, to Object, opt CopyOptions) (Result, meta, error) {
	if from.Is(to) && opt.Headers == nil && from.Version == "" {
		return Result{}, meta{}, fmt.Errorf("%v: %w", from, ErrSame)
	}
	if err := to.writable(); err != nil {
		return Result{}, meta{}, err
	}
	var copied meta
	res, err := steady(ctx, from, opt.Listed, func(o meta) (res Result, err error) {
		defer func() { copied = o }()
		between := wall{from.Client.Endpoint(), from.Bucket, to.Bucket}
		if _, refused := m.walls.Load(between); refused || !from.Client.SameStore(to.Client) {
			return m.copyThrough(ctx, from, to, &o, opt)
		}
		res, err = m.copyInStore(ctx, from, to, &o, opt)
		var e *s3client.Error
		if err == nil || from.Bucket == to.Bucket || !errors.As(err, &e) || e.Status == http.StatusNotFound || e.Status == http.StatusPreconditionFailed {
			return res, copyError(from, err)
		}
		// Each store has its own way of saying that it does not copy between buckets,
		// and some of them look like something else. If the data gets there through
		// here, that is what it was.
		res, err = m.copyThrough(ctx, from, to, &o, opt)
		if err == nil {
			m.walls.Store(between, true)
		}
		return res, err
	})
	return res, copied, err
}

// copyError recognizes that the original is no longer what it was.
func copyError(from Object, err error) error {
	var e *s3client.Error
	if errors.As(err, &e) && e.Status == http.StatusPreconditionFailed {
		return fmt.Errorf("%v: %w", from, ErrChanged)
	}
	return err
}

// copyInStore asks the store for the copy.
func (m *Mover) copyInStore(ctx context.Context, from, to Object, o *meta, opt CopyOptions) (Result, error) {
	p := &meter{tell: opt.Progress, total: o.size}
	res := Result{Size: o.size, InStore: true}
	source := s3client.Source{Bucket: from.Bucket, Key: from.Key, Version: from.Version, IfMatch: o.etag}
	if o.size <= m.maxCopy {
		if err := m.take(ctx); err != nil {
			return res, err
		}
		defer m.give()
		var err error
		res.ETag, err = to.Client.Copy(ctx, source, to.Bucket, to.Key, opt.Headers)
		if err == nil {
			p.add(o.size)
		}
		return res, err
	}
	etag, err := m.inParts(ctx, from, to, o, opt, partSize(o.size, min(copyPart, m.maxCopy)), func(ctx context.Context, id string, n int, offset, length int64) (s3client.Part, error) {
		done, err := to.Client.CopyPart(ctx, source, offset, length, to.Bucket, to.Key, id, n)
		if err == nil {
			p.add(length)
		}
		return done, err
	})
	res.ETag = etag
	return res, err
}

// copyThrough reads the object and stores it again, part by part, in memory.
func (m *Mover) copyThrough(ctx context.Context, from, to Object, o *meta, opt CopyOptions) (Result, error) {
	p, quiet := &meter{tell: opt.Progress, total: o.size}, new(meter)
	res := Result{Size: o.size}
	if o.size <= m.part {
		if err := m.take(ctx); err != nil {
			return res, err
		}
		defer m.give()
		data := bytes.NewBuffer(make([]byte, 0, o.size))
		if err := m.whole(ctx, from, o, data, quiet); err != nil {
			return res, err
		}
		if sum := md5.Sum(data.Bytes()); o.sum != "" && hex.EncodeToString(sum[:]) != o.sum {
			return res, fmt.Errorf("%v: %w", from, ErrDamaged)
		}
		headers := o.headers
		if opt.Headers != nil {
			headers = *opt.Headers
		}
		var err error
		res.ETag, err = to.Client.Put(ctx, to.Bucket, to.Key, bytes.NewReader(data.Bytes()), o.size, s3client.PutOptions{Headers: headers, Sent: m.counter(ctx, p)})
		res.Checked = err == nil && o.sum != ""
		return res, err
	}
	etag, err := m.inParts(ctx, from, to, o, opt, partSize(o.size, m.part), func(ctx context.Context, id string, n int, offset, length int64) (s3client.Part, error) {
		data := bytes.NewBuffer(make([]byte, 0, length))
		if err := m.fetch(ctx, from, o, nil, offset, length, data, quiet); err != nil {
			return s3client.Part{}, err
		}
		return to.Client.UploadPart(ctx, to.Bucket, to.Key, id, n, bytes.NewReader(data.Bytes()), length, m.counter(ctx, p))
	})
	res.ETag = etag
	return res, err
}

// inParts stores a copy made of parts, each of them by the function given.
func (m *Mover) inParts(ctx context.Context, from, to Object, o *meta, opt CopyOptions, part int64, one func(ctx context.Context, id string, n int, offset, length int64) (s3client.Part, error)) (etag string, err error) {
	if !o.asked { // what it says of itself has to be copied too
		now, err := look(ctx, from, nil)
		if err != nil {
			return "", err
		}
		if now.size != o.size || now.etag != o.etag {
			return "", fmt.Errorf("%v: %w", from, ErrChanged)
		}
		*o = now
	}
	headers := o.headers
	if opt.Headers != nil {
		headers = *opt.Headers
	}
	id, err := to.Client.Create(ctx, to.Bucket, to.Key, headers)
	if err != nil {
		return "", err
	}
	parts := make([]s3client.Part, pieces(part, o.size))
	err = m.each(ctx, len(parts), func(ctx context.Context, i int) error {
		offset, length := piece(i, part, o.size)
		var err error
		parts[i], err = one(ctx, id, i+1, offset, length)
		return err
	})
	if err == nil {
		etag, err = complete(ctx, to, id, parts, o.size)
	}
	if err != nil {
		err = errors.Join(err, abort(ctx, to, id))
	}
	return etag, err
}
