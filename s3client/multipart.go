package s3client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// The limits of the protocol for an object stored in parts.
const (
	MinPart  = 5 << 20 // every part but the last one
	MaxPart  = 5 << 30
	MaxParts = 10_000
)

// Part is a part of an object that is being stored, as the store has it.
type Part struct {
	Number int // from 1
	ETag   string
	Size   int64
}

// Create begins to store an object in parts and returns the name of the upload. Until
// Complete the object is not there, and until Complete or Abort the store keeps the
// parts, and charges for them.
func (c *Client) Create(ctx context.Context, bucket, key string, headers Headers) (uploadID string, err error) {
	if err := object(bucket, key); err != nil {
		return "", err
	}
	h := http.Header{}
	if err := headers.set(h); err != nil {
		return "", err
	}
	resp, err := c.do(ctx, &request{method: http.MethodPost, bucket: bucket, key: key, query: url.Values{"uploads": {""}}, header: h})
	if err != nil {
		return "", err
	}
	var doc struct{ UploadId string }
	if err := decode(resp, &doc); err != nil {
		return "", err
	}
	if doc.UploadId == "" {
		return "", errors.New("the store began an upload and did not say its name")
	}
	return doc.UploadId, nil
}

// UploadPart stores one part. Sent again with the same number it replaces the one that
// was there. As in Put, r is read twice, the store checks what it receives, and sent,
// which may be nil, is told how much is gone.
func (c *Client) UploadPart(ctx context.Context, bucket, key, uploadID string, number int, r io.ReaderAt, size int64, sent func(total int64)) (Part, error) {
	if err := part(bucket, key, uploadID, number); err != nil {
		return Part{}, err
	}
	if size < 0 || size > MaxPart {
		return Part{}, fmt.Errorf("a part cannot have %d bytes", size)
	}
	hash, err := hashOf(ctx, r, size)
	if err != nil {
		return Part{}, err
	}
	resp, err := c.do(ctx, &request{method: http.MethodPut, bucket: bucket, key: key, query: partQuery(uploadID, number), body: r, size: size, hash: hash, sent: sent})
	if err != nil {
		return Part{}, err
	}
	defer drop(resp)
	etag := unquote(resp.Header.Get("ETag"))
	if etag == "" {
		return Part{}, errors.New("the store took a part and sent no ETag for it")
	}
	return Part{Number: number, ETag: etag, Size: size}, nil
}

// CopyPart makes one part out of length bytes of another object, without its data
// leaving the store.
func (c *Client) CopyPart(ctx context.Context, from Source, offset, length int64, bucket, key, uploadID string, number int) (Part, error) {
	h := http.Header{}
	if err := errors.Join(from.set(h), part(bucket, key, uploadID, number)); err != nil {
		return Part{}, err
	}
	h.Set("X-Amz-Copy-Source-Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	resp, err := c.do(ctx, &request{method: http.MethodPut, bucket: bucket, key: key, query: partQuery(uploadID, number), header: h, slow: true, inBody: true})
	if err != nil {
		return Part{}, err
	}
	var doc struct{ ETag string }
	if err := decode(resp, &doc); err != nil {
		return Part{}, err
	}
	if doc.ETag == "" {
		return Part{}, errors.New("the store copied a part and sent no ETag for it")
	}
	return Part{Number: number, ETag: unquote(doc.ETag), Size: length}, nil
}

// Complete puts the parts together, in the order given, which has to be that of their
// numbers: from then on the object is there. It returns its ETag.
//
// When the answer to a Complete that worked gets lost, the next try finds no upload and
// fails with code NoSuchUpload: whoever calls can look for the object.
func (c *Client) Complete(ctx context.Context, bucket, key, uploadID string, parts []Part) (etag string, err error) {
	if err := part(bucket, key, uploadID, 1); err != nil {
		return "", err
	}
	if len(parts) == 0 {
		return "", errors.New("there are no parts to put together")
	}
	var body bytes.Buffer
	body.WriteString(`<CompleteMultipartUpload xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for _, p := range parts {
		fmt.Fprintf(&body, "<Part><PartNumber>%d</PartNumber><ETag>&quot;%s&quot;</ETag></Part>", p.Number, p.ETag)
	}
	body.WriteString("</CompleteMultipartUpload>")
	hash := sha256.Sum256(body.Bytes())
	h := http.Header{}
	h.Set("Content-Type", "application/xml")
	resp, err := c.do(ctx, &request{method: http.MethodPost, bucket: bucket, key: key, query: url.Values{"uploadId": {uploadID}},
		header: h, body: bytes.NewReader(body.Bytes()), size: int64(body.Len()), hash: hex.EncodeToString(hash[:]), slow: true, inBody: true})
	if err != nil {
		return "", err
	}
	var doc struct{ ETag string }
	if err := decode(resp, &doc); err != nil {
		return "", err
	}
	return unquote(doc.ETag), nil
}

// Abort gives up an upload and deletes its parts. One that is not there is not an
// error: it is gone.
func (c *Client) Abort(ctx context.Context, bucket, key, uploadID string) error {
	if err := part(bucket, key, uploadID, 1); err != nil {
		return err
	}
	resp, err := c.do(ctx, &request{method: http.MethodDelete, bucket: bucket, key: key, query: url.Values{"uploadId": {uploadID}}})
	var answer *Error
	if errors.As(err, &answer) && answer.Status == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return err
	}
	drop(resp)
	return nil
}

// Parts returns the parts the store has of an upload, in order.
func (c *Client) Parts(ctx context.Context, bucket, key, uploadID string) ([]Part, error) {
	if err := part(bucket, key, uploadID, 1); err != nil {
		return nil, err
	}
	var out []Part
	marker := ""
	for {
		q := url.Values{"uploadId": {uploadID}}
		if marker != "" {
			q.Set("part-number-marker", marker)
		}
		resp, err := c.do(ctx, &request{method: http.MethodGet, bucket: bucket, key: key, query: q})
		if err != nil {
			return nil, err
		}
		var doc struct {
			IsTruncated          bool
			NextPartNumberMarker string
			Part                 []struct {
				PartNumber int
				ETag       string
				Size       int64
			}
		}
		if err := decode(resp, &doc); err != nil {
			return nil, err
		}
		for _, p := range doc.Part {
			out = append(out, Part{Number: p.PartNumber, ETag: unquote(p.ETag), Size: p.Size})
		}
		if !doc.IsTruncated || len(doc.Part) == 0 {
			return out, nil
		}
		if marker = doc.NextPartNumberMarker; marker == "" {
			marker = strconv.Itoa(out[len(out)-1].Number)
		}
	}
}

// Upload is an object somebody began to store in parts and has not finished.
type Upload struct {
	Key     string
	ID      string
	Started time.Time
}

// Uploads lists the uploads that were begun and neither completed nor aborted, of the
// keys that begin with prefix. After an error there are no more.
func (c *Client) Uploads(ctx context.Context, bucket, prefix string) iter.Seq2[Upload, error] {
	return func(yield func(Upload, error) bool) {
		if bucket == "" {
			yield(Upload{}, errors.New("there is no bucket name"))
			return
		}
		// The keys are not asked to come encoded, as in List: some stores do it here
		// and do not say so, and then there is no telling.
		q := url.Values{"uploads": {""}, "prefix": {prefix}}
		for {
			resp, err := c.do(ctx, &request{method: http.MethodGet, bucket: bucket, query: q})
			if err != nil {
				yield(Upload{}, err)
				return
			}
			var doc struct {
				IsTruncated        bool
				NextKeyMarker      string
				NextUploadIdMarker string
				Upload             []struct {
					Key       string
					UploadId  string
					Initiated time.Time
				}
			}
			if err := decode(resp, &doc); err != nil {
				yield(Upload{}, err)
				return
			}
			for _, u := range doc.Upload {
				if !yield(Upload{Key: u.Key, ID: u.UploadId, Started: u.Initiated}, nil) {
					return
				}
			}
			if !doc.IsTruncated || doc.NextKeyMarker == "" && doc.NextUploadIdMarker == "" {
				return
			}
			q.Set("key-marker", doc.NextKeyMarker)
			q.Set("upload-id-marker", doc.NextUploadIdMarker)
		}
	}
}

func partQuery(uploadID string, number int) url.Values {
	return url.Values{"uploadId": {uploadID}, "partNumber": {strconv.Itoa(number)}}
}

func part(bucket, key, uploadID string, number int) error {
	if err := object(bucket, key); err != nil {
		return err
	}
	if uploadID == "" {
		return errors.New("there is no upload to put parts in")
	}
	if number < 1 || number > MaxParts {
		return fmt.Errorf("a part is numbered from 1 to %d, not %d", MaxParts, number)
	}
	return nil
}
