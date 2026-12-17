package s3client

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// MaxPut is the protocol's limit for an object sent, or copied, in a single request.
const MaxPut = 5 << 30

// Bucket is one of the buckets of the store.
type Bucket struct {
	Name    string
	Created time.Time
}

// Buckets lists the buckets the keys can see. Many keys are not allowed to ask.
func (c *Client) Buckets(ctx context.Context) ([]Bucket, error) {
	resp, err := c.do(ctx, &request{method: http.MethodGet})
	if err != nil {
		return nil, err
	}
	var doc struct {
		Buckets []struct {
			Name         string
			CreationDate time.Time
		} `xml:"Buckets>Bucket"`
	}
	if err := decode(resp, &doc); err != nil {
		return nil, err
	}
	out := make([]Bucket, len(doc.Buckets))
	for i, b := range doc.Buckets {
		out[i] = Bucket{Name: b.Name, Created: b.CreationDate}
	}
	return out, nil
}

// HeadBucket tells whether a bucket is there and can be asked for, with a nil error.
func (c *Client) HeadBucket(ctx context.Context, bucket string) error {
	if bucket == "" {
		return errors.New("there is no bucket name")
	}
	resp, err := c.do(ctx, &request{method: http.MethodHead, bucket: bucket})
	if err != nil {
		return err
	}
	drop(resp)
	return nil
}

// Object is an object as a listing shows it.
type Object struct {
	Key          string
	Size         int64
	Modified     time.Time
	ETag         string // without the quotes
	StorageClass string
}

// ListOptions says what to list of a bucket.
type ListOptions struct {
	// Prefix keeps the keys that begin with it.
	Prefix string
	// Delimiter groups the keys that have it after the prefix: they come as one
	// entry of Page.Prefixes. With "/" a listing looks like a folder.
	Delimiter string
	// StartAfter leaves out this key and the ones before it.
	StartAfter string
	// Token goes on from a page: its Next.
	Token string
	// Max is how many entries a page has at most; 0 is what the store gives, 1000.
	Max int
}

// Page is a piece of a listing, in the order of the bytes of the keys.
type Page struct {
	Objects  []Object
	Prefixes []string // what Delimiter grouped, each ending in it
	Next     string   // the token of the next page; empty in the last one
}

// List returns one page of a listing.
func (c *Client) List(ctx context.Context, bucket string, opt ListOptions) (*Page, error) {
	if bucket == "" {
		return nil, errors.New("there is no bucket name")
	}
	q := url.Values{"list-type": {"2"}, "encoding-type": {"url"}, "prefix": {opt.Prefix}}
	if opt.Delimiter != "" {
		q.Set("delimiter", opt.Delimiter)
	}
	if opt.StartAfter != "" {
		q.Set("start-after", opt.StartAfter)
	}
	if opt.Token != "" {
		q.Set("continuation-token", opt.Token)
	}
	if opt.Max > 0 {
		q.Set("max-keys", strconv.Itoa(opt.Max))
	}
	resp, err := c.do(ctx, &request{method: http.MethodGet, bucket: bucket, query: q})
	if err != nil {
		return nil, err
	}
	var doc struct {
		EncodingType          string
		IsTruncated           bool
		NextContinuationToken string
		Contents              []struct {
			Key          string
			Size         int64
			LastModified time.Time
			ETag         string
			StorageClass string
		}
		CommonPrefixes []struct{ Prefix string }
	}
	if err := decode(resp, &doc); err != nil {
		return nil, err
	}
	// Keys come encoded because XML cannot carry every character a key may have. A
	// store that does not know how to says so by not repeating encoding-type.
	plain := func(s string) (string, error) { return s, nil }
	if strings.EqualFold(doc.EncodingType, "url") {
		plain = url.QueryUnescape
	}
	page := &Page{Objects: make([]Object, len(doc.Contents)), Prefixes: make([]string, len(doc.CommonPrefixes))}
	for i, o := range doc.Contents {
		key, err := plain(o.Key)
		if err != nil {
			return nil, fmt.Errorf("the store sent a key that cannot be decoded, %q: %w", o.Key, err)
		}
		page.Objects[i] = Object{Key: key, Size: o.Size, Modified: o.LastModified, ETag: unquote(o.ETag), StorageClass: o.StorageClass}
	}
	for i, p := range doc.CommonPrefixes {
		if page.Prefixes[i], err = plain(p.Prefix); err != nil {
			return nil, fmt.Errorf("the store sent a prefix that cannot be decoded, %q: %w", p.Prefix, err)
		}
	}
	if doc.IsTruncated {
		if page.Next = doc.NextContinuationToken; page.Next == "" {
			return nil, errors.New("the store says there is more to list and not how to ask for it")
		}
	}
	return page, nil
}

// Pages lists page by page until the end. After an error there are no more.
func (c *Client) Pages(ctx context.Context, bucket string, opt ListOptions) iter.Seq2[*Page, error] {
	return func(yield func(*Page, error) bool) {
		for {
			page, err := c.List(ctx, bucket, opt)
			if err != nil {
				yield(nil, err)
				return
			}
			if !yield(page, nil) || page.Next == "" {
				return
			}
			opt.Token, opt.StartAfter = page.Next, ""
		}
	}
}

// Objects lists the objects one by one until the end. After an error there are no
// more. What a Delimiter groups is left out.
func (c *Client) Objects(ctx context.Context, bucket string, opt ListOptions) iter.Seq2[Object, error] {
	return func(yield func(Object, error) bool) {
		for page, err := range c.Pages(ctx, bucket, opt) {
			if err != nil {
				yield(Object{}, err)
				return
			}
			for _, o := range page.Objects {
				if !yield(o, nil) {
					return
				}
			}
		}
	}
}

// Headers are what an object says of itself, besides its data. A store gives them back
// as they were given to it, and browsers act on them.
type Headers struct {
	ContentType        string
	CacheControl       string
	ContentDisposition string
	ContentEncoding    string
	ContentLanguage    string
	Expires            string
	// Metadata are the names and values of whoever stored it, with names in lower case.
	Metadata map[string]string
}

const metaPrefix = "X-Amz-Meta-"

func (h Headers) set(to http.Header) error {
	for name, v := range map[string]string{
		"Content-Type": h.ContentType, "Cache-Control": h.CacheControl, "Content-Disposition": h.ContentDisposition,
		"Content-Encoding": h.ContentEncoding, "Content-Language": h.ContentLanguage, "Expires": h.Expires,
	} {
		if v != "" {
			to.Set(name, v)
		}
	}
	for name, v := range h.Metadata {
		if name == "" || strings.Trim(strings.ToLower(name), "abcdefghijklmnopqrstuvwxyz0123456789-_.") != "" {
			return fmt.Errorf("%q cannot be the name of a piece of metadata: letters, digits, - _ and . only", name)
		}
		if strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("the metadata %q cannot have several lines", name)
		}
		to.Set(metaPrefix+name, v)
	}
	return nil
}

func headersOf(from http.Header) Headers {
	h := Headers{
		ContentType: from.Get("Content-Type"), CacheControl: from.Get("Cache-Control"),
		ContentDisposition: from.Get("Content-Disposition"), ContentEncoding: from.Get("Content-Encoding"),
		ContentLanguage: from.Get("Content-Language"), Expires: from.Get("Expires"),
	}
	for name, values := range from {
		if rest, ok := strings.CutPrefix(name, metaPrefix); ok {
			if h.Metadata == nil {
				h.Metadata = map[string]string{}
			}
			h.Metadata[strings.ToLower(rest)] = strings.Join(values, ",")
		}
	}
	return h
}

// Info is all a store says of an object.
type Info struct {
	Headers
	Size         int64
	Modified     time.Time
	ETag         string // without the quotes
	StorageClass string // empty is the standard one
	VersionID    string // where the bucket keeps versions
	Encryption   string // how the store keeps it, "AES256" or "aws:kms"; may be empty
}

func infoOf(resp *http.Response) *Info {
	h := resp.Header
	modified, _ := http.ParseTime(h.Get("Last-Modified"))
	return &Info{
		Headers: headersOf(h), Size: resp.ContentLength, Modified: modified, ETag: unquote(h.Get("ETag")),
		StorageClass: h.Get("X-Amz-Storage-Class"), VersionID: h.Get("X-Amz-Version-Id"),
		Encryption: h.Get("X-Amz-Server-Side-Encryption"),
	}
}

// MD5 returns the MD5 of the data of the object, in hexadecimal, if its ETag is one:
// it is not when the object was stored in parts, or is encrypted with keys of its own.
func (i *Info) MD5() (sum string, ok bool) {
	raw, err := hex.DecodeString(i.ETag)
	if err != nil || len(raw) != md5.Size || strings.HasPrefix(i.Encryption, "aws:kms") {
		return "", false
	}
	return hex.EncodeToString(raw), true
}

// Head returns what the store says of an object, without its data.
func (c *Client) Head(ctx context.Context, bucket, key string) (*Info, error) {
	return c.HeadVersion(ctx, bucket, key, "")
}

// HeadVersion is Head for one of the versions of an object; an empty one is the latest.
func (c *Client) HeadVersion(ctx context.Context, bucket, key, version string) (*Info, error) {
	if err := object(bucket, key); err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, &request{method: http.MethodHead, bucket: bucket, key: key, query: ofVersion(version)})
	if err != nil {
		return nil, err
	}
	defer drop(resp)
	return infoOf(resp), nil
}

// ofVersion is the query that names a version, if there is one to name.
func ofVersion(version string) url.Values {
	if version == "" {
		return nil
	}
	return url.Values{"versionId": {version}}
}

// GetOptions says what to read of an object.
type GetOptions struct {
	// Version is one of the versions of the object, in a bucket that keeps them. Empty
	// is the latest.
	Version string
	// Offset and Length ask for a piece; a Length of 0 is up to the end.
	Offset, Length int64
	// IfMatch is the ETag the object must still have: if it was replaced the answer
	// is an Error with status 412.
	IfMatch string
}

// Data is an object, or a piece of one, on its way. It has to be closed. A read that
// fails has not been tried again: that is up to whoever knows how much was read.
type Data struct {
	io.ReadCloser
	Info         // of the whole object, Size included
	Length int64 // how much there is to read
}

// Get starts reading an object.
func (c *Client) Get(ctx context.Context, bucket, key string, opt GetOptions) (*Data, error) {
	if err := object(bucket, key); err != nil {
		return nil, err
	}
	h := http.Header{}
	piece := opt.Offset > 0 || opt.Length > 0
	if opt.Offset < 0 || opt.Length < 0 {
		return nil, errors.New("a piece of an object cannot begin or measure less than zero")
	}
	if piece {
		r := "bytes=" + strconv.FormatInt(opt.Offset, 10) + "-"
		if opt.Length > 0 {
			r += strconv.FormatInt(opt.Offset+opt.Length-1, 10)
		}
		h.Set("Range", r)
	}
	if opt.IfMatch != "" && !strings.HasPrefix(opt.IfMatch, "W/") { // a weak tag never matches
		h.Set("If-Match", quote(opt.IfMatch))
	}
	resp, err := c.do(ctx, &request{method: http.MethodGet, bucket: bucket, key: key, query: ofVersion(opt.Version), header: h})
	if err != nil {
		return nil, err
	}
	d := &Data{ReadCloser: resp.Body, Info: *infoOf(resp), Length: resp.ContentLength}
	if opt.IfMatch != "" && d.ETag != "" && d.ETag != unquote(opt.IfMatch) { // a store that does not look at If-Match
		d.Close()
		return nil, &Error{Method: http.MethodGet, Bucket: bucket, Key: key, Status: http.StatusPreconditionFailed,
			Code: "PreconditionFailed", Message: "the object changed"}
	}
	if !piece {
		return d, nil
	}
	first, last, size, ok := contentRange(resp.Header.Get("Content-Range"))
	if resp.StatusCode != http.StatusPartialContent || !ok || first != opt.Offset {
		d.Close()
		return nil, errors.New("the store was asked for a piece of the object and sent something else")
	}
	d.Size, d.Length = size, last-first+1
	return d, nil
}

// contentRange reads "bytes first-last/size".
func contentRange(s string) (first, last, size int64, ok bool) {
	span, total, ok1 := strings.Cut(strings.TrimPrefix(s, "bytes "), "/")
	from, to, ok2 := strings.Cut(span, "-")
	first, err1 := strconv.ParseInt(from, 10, 64)
	last, err2 := strconv.ParseInt(to, 10, 64)
	size, err3 := strconv.ParseInt(total, 10, 64)
	ok = ok1 && ok2 && err1 == nil && err2 == nil && err3 == nil && first >= 0 && last >= first && size > last
	return first, last, size, ok
}

// PutOptions goes with an object that is being stored.
type PutOptions struct {
	Headers // what it says of itself
	// Sent is told how much of the data is gone, as it goes. It starts again from
	// nothing when the data has to be sent again. While it does not return, nothing
	// else is sent.
	Sent func(total int64)
}

// Put stores size bytes of r as an object, replacing the one of that name if there is
// one, and returns its ETag. The store shows the object whole or not at all: an upload
// that fails leaves what was there before.
//
// r is read twice, first to work out the hash the store checks what it receives
// against, and again for every try; after an error it may still be read for a moment.
// It goes in a single request, which the protocol limits to MaxPut; for more there are
// Create, UploadPart and Complete.
func (c *Client) Put(ctx context.Context, bucket, key string, r io.ReaderAt, size int64, opt PutOptions) (etag string, err error) {
	if err := object(bucket, key); err != nil {
		return "", err
	}
	if size < 0 || size > MaxPut {
		return "", fmt.Errorf("%d bytes cannot be stored in one request: the limit is %d", size, int64(MaxPut))
	}
	h := http.Header{}
	if err := opt.Headers.set(h); err != nil {
		return "", err
	}
	hash, err := hashOf(ctx, r, size)
	if err != nil {
		return "", err
	}
	resp, err := c.do(ctx, &request{method: http.MethodPut, bucket: bucket, key: key, header: h, body: r, size: size, hash: hash, sent: opt.Sent})
	if err != nil {
		return "", err
	}
	defer drop(resp)
	return unquote(resp.Header.Get("ETag")), nil
}

// hashOf works out the sha256 of size bytes of r, in hexadecimal.
func hashOf(ctx context.Context, r io.ReaderAt, size int64) (string, error) {
	h := sha256.New()
	n, err := io.Copy(h, &until{ctx, io.NewSectionReader(r, 0, size)})
	if err != nil {
		return "", err
	}
	if n != size {
		return "", fmt.Errorf("there are %d bytes to send where there should be %d: %w", n, size, io.ErrUnexpectedEOF)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// until is a reader that gives up with its context.
type until struct {
	ctx context.Context
	io.Reader
}

func (u *until) Read(p []byte) (int, error) {
	if u.ctx.Err() != nil {
		return 0, context.Cause(u.ctx)
	}
	return u.Reader.Read(p)
}

// Source is what a copy is made from.
type Source struct {
	Bucket, Key string
	// Version is one of the versions of the object, in a bucket that keeps them. Empty
	// is the latest.
	Version string
	// IfMatch is the ETag the object must still have; empty is any.
	IfMatch string
}

func (s Source) set(to http.Header) error {
	if err := object(s.Bucket, s.Key); err != nil {
		return err
	}
	name := "/" + s.Bucket + "/" + escape(s.Key, true)
	if s.Version != "" {
		name += "?versionId=" + escape(s.Version, false)
	}
	to.Set("X-Amz-Copy-Source", name)
	if s.IfMatch != "" {
		to.Set("X-Amz-Copy-Source-If-Match", quote(s.IfMatch))
	}
	return nil
}

// Copy makes a copy of an object without its data leaving the store. With headers, the
// copy says that of itself, and not what the original does. An object can be copied onto
// itself if that changes something: its headers, or which version is the latest.
//
// The limit is MaxPut; for more there are Create, CopyPart and Complete. Not every store
// copies from one bucket to another.
func (c *Client) Copy(ctx context.Context, from Source, bucket, key string, headers *Headers) (etag string, err error) {
	h := http.Header{}
	if err := errors.Join(from.set(h), object(bucket, key)); err != nil {
		return "", err
	}
	h.Set("X-Amz-Metadata-Directive", "COPY")
	if headers != nil {
		h.Set("X-Amz-Metadata-Directive", "REPLACE")
		if err := headers.set(h); err != nil {
			return "", err
		}
	}
	resp, err := c.do(ctx, &request{method: http.MethodPut, bucket: bucket, key: key, header: h, slow: true, inBody: true})
	if err != nil {
		return "", err
	}
	var doc struct{ ETag string }
	if err := decode(resp, &doc); err != nil {
		return "", err
	}
	return unquote(doc.ETag), nil
}

// Delete deletes an object. One that is not there is not an error: it is gone. In a
// bucket that keeps versions what it does is to mark it as deleted.
func (c *Client) Delete(ctx context.Context, bucket, key string) error {
	return c.delete(ctx, bucket, key, "")
}

func (c *Client) delete(ctx context.Context, bucket, key, version string) error {
	if err := object(bucket, key); err != nil {
		return err
	}
	resp, err := c.do(ctx, &request{method: http.MethodDelete, bucket: bucket, key: key, query: ofVersion(version)})
	if err != nil {
		return err
	}
	drop(resp)
	return nil
}

// MaxDelete is how many objects the protocol deletes in one request.
const MaxDelete = 1000

// DeleteMany deletes any number of objects, MaxDelete to a request. It returns the ones
// that could not be deleted, each with its reason, and an error if it could not go on:
// then what is not in either may or may not be deleted.
func (c *Client) DeleteMany(ctx context.Context, bucket string, keys []string) (failed map[string]error, err error) {
	targets := make([]target, len(keys))
	for i, key := range keys {
		targets[i] = target{key: key}
	}
	bad, err := c.deleteAll(ctx, bucket, targets)
	failed = make(map[string]error, len(bad))
	for t, err := range bad {
		failed[t.key] = err
	}
	return failed, err
}

// target is something to delete: an object, or one of its versions.
type target struct{ key, version string }

func (c *Client) deleteAll(ctx context.Context, bucket string, targets []target) (failed map[target]error, err error) {
	failed = map[target]error{}
	var batch, alone []target
	for _, t := range targets {
		switch {
		case t.key == "":
			return failed, errors.New("there is an empty key among the ones to delete")
		case xmlSafe(t.key):
			batch = append(batch, t)
		default: // XML cannot say its name
			alone = append(alone, t)
		}
	}
	for len(batch) > 0 {
		n := min(len(batch), MaxDelete)
		if c.noBatchDelete.Load() {
			alone = append(alone, batch...)
			break
		}
		bad, err := c.deleteBatch(ctx, bucket, batch[:n])
		var answer *Error
		if errors.As(err, &answer) && (answer.Status == http.StatusNotImplemented || answer.Status == http.StatusMethodNotAllowed) {
			c.noBatchDelete.Store(true)
			continue
		}
		if err != nil {
			return failed, err
		}
		maps.Copy(failed, bad)
		batch = batch[n:]
	}
	if len(alone) == 0 {
		return failed, nil
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 16)
	for _, t := range alone {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return failed, context.Cause(ctx)
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := c.delete(ctx, bucket, t.key, t.version); err != nil {
				mu.Lock()
				failed[t] = err
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return failed, context.Cause(ctx)
	}
	return failed, nil
}

func (c *Client) deleteBatch(ctx context.Context, bucket string, targets []target) (map[target]error, error) {
	if bucket == "" {
		return nil, errors.New("there is no bucket name")
	}
	var body bytes.Buffer
	body.WriteString(`<Delete xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Quiet>true</Quiet>`)
	for _, t := range targets {
		body.WriteString("<Object><Key>")
		xml.EscapeText(&body, []byte(t.key))
		body.WriteString("</Key>")
		if t.version != "" {
			body.WriteString("<VersionId>")
			xml.EscapeText(&body, []byte(t.version))
			body.WriteString("</VersionId>")
		}
		body.WriteString("</Object>")
	}
	body.WriteString("</Delete>")
	sum := md5.Sum(body.Bytes())
	hash := sha256.Sum256(body.Bytes())
	h := http.Header{}
	h.Set("Content-Type", "application/xml")
	h.Set("Content-Md5", base64.StdEncoding.EncodeToString(sum[:])) // the protocol demands it here
	resp, err := c.do(ctx, &request{method: http.MethodPost, bucket: bucket, query: url.Values{"delete": {""}},
		header: h, body: bytes.NewReader(body.Bytes()), size: int64(body.Len()), hash: hex.EncodeToString(hash[:]), slow: true, inBody: true})
	if err != nil {
		return nil, err
	}
	var doc struct {
		Error []struct{ Key, VersionId, Code, Message string }
	}
	if err := decode(resp, &doc); err != nil {
		return nil, err
	}
	failed := map[target]error{}
	for _, e := range doc.Error {
		why := &Error{Method: http.MethodDelete, Bucket: bucket, Key: e.Key, Status: statusOf(e.Code), Code: e.Code, Message: e.Message}
		found := false
		for _, t := range targets { // not every store repeats the version
			if t.key == e.Key && (t.version == e.VersionId || e.VersionId == "") {
				failed[t], found = why, true
			}
		}
		if !found { // it is about something, and there is no telling what
			return failed, why
		}
	}
	return failed, nil
}

// statusOf is the status a code would have come with, had it had an answer of its own.
func statusOf(code string) int {
	switch code {
	case "AccessDenied":
		return http.StatusForbidden
	case "NoSuchKey", "NoSuchVersion":
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

// xmlSafe tells whether XML can carry a key as it is.
func xmlSafe(key string) bool {
	if !utf8.ValidString(key) {
		return false
	}
	for _, r := range key {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xfffe || r == 0xffff {
			return false
		}
	}
	return true
}

func object(bucket, key string) error {
	switch {
	case bucket == "":
		return errors.New("there is no bucket name")
	case key == "":
		return errors.New("there is no object key")
	case len(key) > 1024:
		return fmt.Errorf("the key has %d bytes, and the protocol allows 1024", len(key))
	}
	return nil
}

func quote(etag string) string {
	return `"` + unquote(etag) + `"`
}

func unquote(etag string) string { return strings.Trim(etag, `"`) }
