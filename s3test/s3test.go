// Package s3test is an S3 store in memory, for the tests of programs that use one. It is
// to a store what net/http/httptest is to a web server.
//
//	srv := s3test.New("photos")
//	defer srv.Close()
//	c, err := s3client.New(s3client.Config{
//		Endpoint: srv.URL, Region: srv.Region, PathStyle: true,
//		AccessKey: srv.AccessKey, SecretKey: srv.SecretKey,
//	})
//
// It is strict where stores are: it checks the signature of every request against what
// was really received, the hash of every body, the size of the parts and the clock. And
// it can misbehave on purpose, the way stores and networks do: see [Server.Misbehave] and
// the fields that take abilities away.
//
// It shares no code with the s3client package, so that a mistake in one is not repeated
// in the other. It is not for storing anything: the objects live in memory.
package s3test

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Server is a store that is running.
type Server struct {
	URL       string // where it is, to be asked in path style
	Region    string
	AccessKey string
	SecretKey string

	// What follows may be changed before the first request, and the functions must be
	// safe to call from several goroutines.

	// Now is the clock of the store.
	Now func() time.Time
	// PageSize is the most entries a page of a listing has. The default is 1000.
	PageSize int
	// MinPart is the least a part can measure, but for the last one. The default is 5 MiB.
	MinPart int64
	// NoCopyAcross makes the store refuse to copy from one bucket to another.
	NoCopyAcross bool
	// NoBatchDelete makes the store refuse to delete many objects in one request.
	NoBatchDelete bool
	// NoURLEncoding makes listings ignore encoding-type, as some stores do.
	NoURLEncoding bool
	// Public lists the buckets whose objects can be read with no signature.
	Public []string
	// Versioned makes the buckets keep what is replaced or deleted.
	Versioned bool

	http  *httptest.Server
	fault atomic.Pointer[func(*http.Request) *Fault]

	mu       sync.Mutex
	buckets  map[string]*bucket
	requests []string
	nextID   int
}

// Fault is something that goes wrong with a request.
type Fault struct {
	// Delay is waited before anything else.
	Delay time.Duration
	// Status, Code and Message are an answer instead of the one it should have had.
	Status        int
	Code, Message string
	RetryAfter    string
	// Inside sends the error inside an answer with status 200, as stores do when they
	// had already begun to answer.
	Inside bool
	// Hang cuts the connection with no answer at all.
	Hang bool
	// Cut serves the request, and cuts the connection after that many bytes of the body
	// of its answer. Zero does not cut.
	Cut int64
	// After serves the request before failing: the work is done and the answer is lost.
	After bool
}

type bucket struct {
	created time.Time
	objects map[string]*Object   // what there is now
	history map[string][]*Object // and, in a versioned store, all there was, the last one at the end
	uploads map[string]*upload
}

// Object is an object as the store keeps it.
type Object struct {
	Data     []byte
	Header   http.Header // what it was stored with: Content-Type, X-Amz-Meta-...
	ETag     string      // without the quotes
	Modified time.Time
	Version  string // its name among its versions, in a versioned store

	deleted bool // it is the mark of having been deleted
}

// put makes an object the one there is under a key.
func (s *Server) put(b *bucket, key string, o *Object) {
	if s.Versioned {
		s.nextID++
		o.Version = fmt.Sprintf("v%d.x/+=", s.nextID)
		b.history[key] = append(b.history[key], o)
	}
	if b.objects[key] = o; o.deleted {
		delete(b.objects, key)
	}
}

// remove deletes an object, or one of its versions, and returns what it left: the mark,
// or the version that is gone.
func (s *Server) remove(b *bucket, key, version string) *Object {
	if !s.Versioned {
		delete(b.objects, key)
		return nil
	}
	if version == "" {
		mark := &Object{Modified: s.Now().UTC().Truncate(time.Second), deleted: true}
		s.put(b, key, mark)
		return mark
	}
	all := b.history[key]
	i := slices.IndexFunc(all, func(o *Object) bool { return o.Version == version })
	if i < 0 {
		return nil
	}
	gone := all[i]
	all = slices.Delete(slices.Clone(all), i, i+1)
	delete(b.history, key)
	delete(b.objects, key)
	if len(all) > 0 {
		b.history[key] = all
		if last := all[len(all)-1]; !last.deleted {
			b.objects[key] = last
		}
	}
	return gone
}

// find returns an object, or one of its versions.
func (s *Server) find(b *bucket, key, version string) (*Object, *problem) {
	if version == "" || version == "null" && !s.Versioned {
		if o := b.objects[key]; o != nil {
			return o, nil
		}
		return nil, noKey
	}
	for _, o := range b.history[key] {
		if o.Version == version && o.deleted {
			return nil, &problem{http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource."}
		} else if o.Version == version {
			return o, nil
		}
	}
	return nil, &problem{http.StatusNotFound, "NoSuchVersion", "The specified version does not exist."}
}

type upload struct {
	key     string
	header  http.Header
	started time.Time
	parts   map[int]*Object
}

// New starts a store with the buckets given, all of them empty.
func New(buckets ...string) *Server {
	s := &Server{
		Region: "test-region-1", AccessKey: "TESTACCESSKEY", SecretKey: "test/secret+key",
		Now: time.Now, PageSize: 1000, MinPart: 5 << 20, buckets: map[string]*bucket{},
	}
	for _, name := range buckets {
		s.buckets[name] = &bucket{created: time.Now(), objects: map[string]*Object{}, history: map[string][]*Object{}, uploads: map[string]*upload{}}
	}
	s.http = httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL = s.http.URL
	return s
}

// Close stops the store.
func (s *Server) Close() {
	s.http.CloseClientConnections()
	s.http.Close()
}

// Client returns an HTTP client for which every host is this store, so that it can be
// asked under any name and as bucket.name, which no real address allows here.
func (s *Server) Client() *http.Client {
	addr := s.http.Listener.Addr().String()
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, addr)
		},
	}}
}

// Set stores an object without a request. header may be nil.
func (s *Server) Set(bucketName, key string, data []byte, header http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.put(s.buckets[bucketName], key, s.object(data, header))
}

func (s *Server) object(data []byte, header http.Header) *Object {
	sum := md5.Sum(data)
	if header == nil {
		header = http.Header{"Content-Type": {"application/octet-stream"}}
	}
	return &Object{Data: data, Header: header, ETag: hex.EncodeToString(sum[:]), Modified: s.Now().UTC().Truncate(time.Second)}
}

// Get returns an object without a request, or nil if it is not there.
func (s *Server) Get(bucketName, key string) *Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buckets[bucketName].objects[key]
}

// Mark deletes an object without a request.
func (s *Server) Mark(bucketName, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remove(s.buckets[bucketName], key, "")
}

// Keys returns the keys of a bucket, in order.
func (s *Server) Keys(bucketName string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(maps.Keys(s.buckets[bucketName].objects))
}

// Versions returns how many versions a bucket has, counting the marks of what was
// deleted.
func (s *Server) Versions(bucketName string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, all := range s.buckets[bucketName].history {
		n += len(all)
	}
	return n
}

// Uploads returns how many uploads in parts of a bucket are not finished.
func (s *Server) Uploads(bucketName string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.buckets[bucketName].uploads)
}

// Misbehave sets what is asked before each request is served: the [Fault] it answers is
// how the request goes wrong, and a nil one is to serve it. Nil serves every request. It
// can be changed at any moment, while requests are being served, and it must be safe to
// call from several goroutines.
func (s *Server) Misbehave(fault func(*http.Request) *Fault) {
	if fault == nil {
		s.fault.Store(nil)
		return
	}
	s.fault.Store(&fault)
}

// Parts returns how many parts the unfinished uploads of a bucket have.
func (s *Server) Parts(bucketName string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, u := range s.buckets[bucketName].uploads {
		n += len(u.parts)
	}
	return n
}

// Requests returns the requests received so far, as "GET /bucket/key?query", and
// forgets them.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.requests
	s.requests = nil
	return out
}

// problem is an answer that is an error.
type problem struct {
	status        int
	code, message string
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+r.RequestURI)
	s.mu.Unlock()
	w.Header().Set("Date", s.Now().UTC().Format(http.TimeFormat))
	w.Header().Set("X-Amz-Request-Id", "TEST-REQUEST")

	if fault := s.fault.Load(); fault != nil {
		if f := (*fault)(r); f != nil {
			time.Sleep(f.Delay)
			switch {
			case f.After:
				s.answer(httptest.NewRecorder(), r)
				panic(http.ErrAbortHandler)
			case f.Hang:
				panic(http.ErrAbortHandler)
			case f.Cut > 0:
				w = &cutter{ResponseWriter: w, left: f.Cut}
			case f.Status != 0 || f.Code != "":
				io.Copy(io.Discard, r.Body)
				if f.RetryAfter != "" {
					w.Header().Set("Retry-After", f.RetryAfter)
				}
				status := cmp.Or(f.Status, http.StatusInternalServerError)
				if f.Inside {
					status = http.StatusOK
				}
				s.refuse(w, r, &problem{status, f.Code, f.Message})
				return
			}
		}
	}
	s.answer(w, r)
}

// cutter sends some bytes of an answer and drops the connection.
type cutter struct {
	http.ResponseWriter
	left int64
}

func (c *cutter) Write(p []byte) (int, error) {
	if int64(len(p)) < c.left {
		c.left -= int64(len(p))
		return c.ResponseWriter.Write(p)
	}
	c.ResponseWriter.Write(p[:c.left])
	c.ResponseWriter.(http.Flusher).Flush()
	panic(http.ErrAbortHandler)
}

func (s *Server) refuse(w http.ResponseWriter, r *http.Request, p *problem) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(p.status)
	if r.Method == http.MethodHead {
		return
	}
	fmt.Fprint(w, xml.Header+"<Error><Code>")
	xml.EscapeText(w, []byte(p.code))
	fmt.Fprint(w, "</Code><Message>")
	xml.EscapeText(w, []byte(p.message))
	fmt.Fprint(w, "</Message><RequestId>TEST-REQUEST</RequestId></Error>")
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return // the connection was lost: there is nobody to tell
	}
	name, key := s.locate(r)
	if p := s.authorize(r, body, name); p != nil {
		s.refuse(w, r, p)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.operate(w, r, name, key, body); p != nil {
		s.refuse(w, r, p)
	}
}

// locate finds the bucket and the key of a request, in either of the two styles.
func (s *Server) locate(r *http.Request) (bucketName, key string) {
	raw, _, _ := strings.Cut(r.RequestURI, "?")
	path, err := url.PathUnescape(strings.TrimPrefix(raw, "/"))
	if err != nil {
		path = strings.TrimPrefix(raw, "/")
	}
	host, _, _ := strings.Cut(r.Host, ":")
	if net.ParseIP(host) == nil {
		if first, _, ok := strings.Cut(host, "."); ok {
			s.mu.Lock()
			_, there := s.buckets[first]
			s.mu.Unlock()
			if there {
				return first, path
			}
		}
	}
	bucketName, key, _ = strings.Cut(path, "/")
	return bucketName, key
}

func (s *Server) operate(w http.ResponseWriter, r *http.Request, name, key string, body []byte) *problem {
	q := r.URL.Query()
	if name == "" {
		if r.Method != http.MethodGet {
			return &problem{http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource."}
		}
		s.listBuckets(w)
		return nil
	}
	b := s.buckets[name]
	if b == nil {
		return &problem{http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist"}
	}
	switch {
	case key == "" && r.Method == http.MethodHead:
		return nil
	case key == "" && r.Method == http.MethodGet && q.Has("uploads"):
		s.listUploads(w, b, q)
		return nil
	case key == "" && r.Method == http.MethodGet && q.Has("versioning"):
		doc := struct {
			XMLName xml.Name `xml:"VersioningConfiguration"`
			Status  string   `xml:",omitempty"`
		}{}
		if s.Versioned {
			doc.Status = "Enabled"
		}
		reply(w, doc)
		return nil
	case key == "" && r.Method == http.MethodGet && q.Has("versions"):
		s.listVersions(w, b, q)
		return nil
	case key == "" && r.Method == http.MethodGet:
		return s.list(w, name, b, q)
	case key == "" && r.Method == http.MethodPost && q.Has("delete"):
		return s.deleteMany(w, r, b, body)
	case key == "":
		return &problem{http.StatusNotImplemented, "NotImplemented", "A header you provided implies functionality that is not implemented"}
	case r.Method == http.MethodGet && q.Has("uploadId"):
		return s.listParts(w, b, key, q)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		return s.read(w, r, b, key, q)
	case r.Method == http.MethodPost && q.Has("uploads"):
		s.nextID++
		id := fmt.Sprintf("upload-%d~/+=", s.nextID) // ids are opaque and not always pretty
		b.uploads[id] = &upload{key: key, header: kept(r.Header), started: s.Now().UTC(), parts: map[int]*Object{}}
		reply(w, struct {
			XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
			UploadId string
		}{UploadId: id})
		return nil
	case r.Method == http.MethodPost && q.Has("uploadId"):
		return s.complete(w, b, key, q.Get("uploadId"), body)
	case r.Method == http.MethodPut && q.Has("uploadId"):
		return s.putPart(w, r, name, b, key, q, body)
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		return s.copy(w, r, name, b, key)
	case r.Method == http.MethodPut:
		o := s.object(body, kept(r.Header))
		s.put(b, key, o)
		w.Header().Set("ETag", `"`+o.ETag+`"`)
		named(w, o)
		return nil
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		if u := b.uploads[q.Get("uploadId")]; u == nil || u.key != key {
			return noUpload
		}
		delete(b.uploads, q.Get("uploadId"))
		w.WriteHeader(http.StatusNoContent)
		return nil
	case r.Method == http.MethodDelete:
		named(w, s.remove(b, key, q.Get("versionId")))
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return &problem{http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource."}
}

var (
	noUpload = &problem{http.StatusNotFound, "NoSuchUpload", "The specified multipart upload does not exist. The upload ID may be invalid, or the upload may have been aborted or completed."}
	noKey    = &problem{http.StatusNotFound, "NoSuchKey", "The specified key does not exist."}
	changed  = &problem{http.StatusPreconditionFailed, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold"}
)

// kept are the headers of a request the store keeps with the object.
func kept(h http.Header) http.Header {
	out := http.Header{"Content-Type": {"binary/octet-stream"}}
	for name, v := range h {
		switch {
		case strings.HasPrefix(name, "X-Amz-Meta-"), slices.Contains([]string{"Content-Type", "Cache-Control",
			"Content-Disposition", "Content-Encoding", "Content-Language", "Expires"}, name):
			out[name] = v
		}
	}
	return out
}

// named says in an answer which version it is about.
func named(w http.ResponseWriter, o *Object) {
	if o != nil && o.Version != "" {
		w.Header().Set("X-Amz-Version-Id", o.Version)
		if o.deleted {
			w.Header().Set("X-Amz-Delete-Marker", "true")
		}
	}
}

func reply(w http.ResponseWriter, doc any) {
	w.Header().Set("Content-Type", "application/xml")
	io.WriteString(w, xml.Header)
	xml.NewEncoder(w).Encode(doc)
}

func (s *Server) listBuckets(w http.ResponseWriter) {
	type entry struct {
		Name         string
		CreationDate time.Time
	}
	doc := struct {
		XMLName xml.Name `xml:"ListAllMyBucketsResult"`
		Buckets []entry  `xml:"Buckets>Bucket"`
	}{}
	for _, name := range slices.Sorted(maps.Keys(s.buckets)) {
		doc.Buckets = append(doc.Buckets, entry{name, s.buckets[name].created.UTC()})
	}
	reply(w, doc)
}

func (s *Server) list(w http.ResponseWriter, name string, b *bucket, q url.Values) *problem {
	if q.Get("list-type") != "2" {
		return &problem{http.StatusNotImplemented, "NotImplemented", "Only the second version of listings is here."}
	}
	prefix, delimiter := q.Get("prefix"), q.Get("delimiter")
	after := q.Get("start-after")
	if t := q.Get("continuation-token"); t != "" {
		raw, err := base64.URLEncoding.DecodeString(t)
		if err != nil {
			return &problem{http.StatusBadRequest, "InvalidArgument", "The continuation token provided is incorrect"}
		}
		after = string(raw)
	}
	limit := s.PageSize
	if m := q.Get("max-keys"); m != "" {
		n, err := strconv.Atoi(m)
		if err != nil || n < 0 {
			return &problem{http.StatusBadRequest, "InvalidArgument", "Provided max-keys not an integer or within integer range"}
		}
		limit = min(limit, n)
	}
	type contents struct {
		Key          string
		LastModified time.Time
		ETag         string
		Size         int
		StorageClass string
	}
	type common struct{ Prefix string }
	doc := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		Name                  string
		Prefix                string
		EncodingType          string `xml:",omitempty"`
		KeyCount              int
		IsTruncated           bool
		NextContinuationToken string `xml:",omitempty"`
		Contents              []contents
		CommonPrefixes        []common
	}{Name: name}
	code := func(v string) string { return v }
	if q.Get("encoding-type") == "url" && !s.NoURLEncoding {
		doc.EncodingType = "url"
		code = func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "%2F", "/") }
	}
	doc.Prefix = code(prefix)
	last := ""
	for _, key := range slices.Sorted(maps.Keys(b.objects)) {
		if !strings.HasPrefix(key, prefix) || key <= after {
			continue
		}
		group := ""
		if delimiter != "" {
			if i := strings.Index(key[len(prefix):], delimiter); i >= 0 {
				group = key[:len(prefix)+i+len(delimiter)]
			}
		}
		if group != "" && (group <= after || group == last) {
			continue // counted already
		}
		if doc.KeyCount == limit {
			doc.IsTruncated = limit > 0
			break
		}
		doc.KeyCount++
		if last = cmp.Or(group, key); group != "" {
			doc.CommonPrefixes = append(doc.CommonPrefixes, common{code(group)})
			continue
		}
		o := b.objects[key]
		doc.Contents = append(doc.Contents, contents{code(key), o.Modified, `"` + o.ETag + `"`, len(o.Data), "STANDARD"})
	}
	if doc.IsTruncated {
		doc.NextContinuationToken = base64.URLEncoding.EncodeToString([]byte(last))
	}
	reply(w, doc)
	return nil
}

// listVersions lists what there is and what there was, by key and from the last one to
// the first.
func (s *Server) listVersions(w http.ResponseWriter, b *bucket, q url.Values) {
	type entry struct {
		XMLName      xml.Name
		Key          string
		VersionId    string
		IsLatest     bool
		LastModified time.Time
		ETag         string `xml:",omitempty"`
		Size         *int   `xml:",omitempty"`
		StorageClass string `xml:",omitempty"`
	}
	type common struct{ Prefix string }
	doc := struct {
		XMLName             xml.Name `xml:"ListVersionsResult"`
		EncodingType        string   `xml:",omitempty"`
		IsTruncated         bool
		NextKeyMarker       string `xml:",omitempty"`
		NextVersionIdMarker string `xml:",omitempty"`
		Entries             []entry
		CommonPrefixes      []common
	}{}
	code := func(v string) string { return v }
	if q.Get("encoding-type") == "url" && !s.NoURLEncoding {
		doc.EncodingType, code = "url", func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "%2F", "/") }
	}
	prefix, delimiter := q.Get("prefix"), q.Get("delimiter")
	after, afterID := q.Get("key-marker"), q.Get("version-id-marker")
	limit := s.PageSize
	if n, err := strconv.Atoi(q.Get("max-keys")); err == nil {
		limit = min(limit, n)
	}
	keys := b.objects
	if s.Versioned {
		keys = map[string]*Object{}
		for key := range b.history {
			keys[key] = nil
		}
	}
	count, last := 0, ""
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if !strings.HasPrefix(key, prefix) || key < after || key == after && afterID == "" {
			continue
		}
		if i := strings.Index(key[len(prefix):], delimiter); delimiter != "" && i >= 0 {
			group := key[:len(prefix)+i+len(delimiter)]
			if group == last || group <= after {
				continue
			}
			if count == limit {
				doc.IsTruncated = true
				break
			}
			count++
			last = group
			doc.CommonPrefixes = append(doc.CommonPrefixes, common{code(group)})
			doc.NextKeyMarker, doc.NextVersionIdMarker = group, ""
			continue
		}
		all := b.history[key]
		if !s.Versioned {
			all = []*Object{b.objects[key]}
		}
		skip := key == after
		for i, o := range slices.Backward(all) {
			if skip {
				skip = o.Version != afterID
				continue
			}
			if count == limit {
				doc.IsTruncated = true
				break
			}
			count++
			e := entry{XMLName: xml.Name{Local: "Version"}, Key: code(key), VersionId: cmp.Or(o.Version, "null"), IsLatest: i == len(all)-1, LastModified: o.Modified}
			if o.deleted {
				e.XMLName.Local = "DeleteMarker"
			} else {
				size := len(o.Data)
				e.ETag, e.Size, e.StorageClass = `"`+o.ETag+`"`, &size, "STANDARD"
			}
			doc.Entries = append(doc.Entries, e)
			doc.NextKeyMarker, doc.NextVersionIdMarker = key, e.VersionId
		}
		if doc.IsTruncated {
			break
		}
	}
	if !doc.IsTruncated {
		doc.NextKeyMarker, doc.NextVersionIdMarker = "", ""
	}
	reply(w, doc)
}

func (s *Server) read(w http.ResponseWriter, r *http.Request, b *bucket, key string, q url.Values) *problem {
	o, p := s.find(b, key, q.Get("versionId"))
	if p != nil {
		return p
	}
	named(w, o)
	if m := r.Header.Get("If-Match"); m != "" && m != `"`+o.ETag+`"` {
		return changed
	}
	h := w.Header()
	maps.Copy(h, o.Header)
	h.Set("ETag", `"`+o.ETag+`"`)
	h.Set("Last-Modified", o.Modified.Format(http.TimeFormat))
	h.Set("Accept-Ranges", "bytes")
	if v := q.Get("response-content-disposition"); v != "" {
		h.Set("Content-Disposition", v)
	}
	if v := q.Get("response-content-type"); v != "" {
		h.Set("Content-Type", v)
	}
	data, status := o.Data, http.StatusOK
	if span, ok := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ok {
		from, to, _ := strings.Cut(span, "-")
		first, err := strconv.Atoi(from)
		last := len(data) - 1
		if n, err := strconv.Atoi(to); err == nil {
			last = min(last, n)
		}
		if err != nil || first > last {
			return &problem{http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "The requested range is not satisfiable"}
		}
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, last, len(data)))
		data, status = data[first:last+1], http.StatusPartialContent
	}
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	if r.Method == http.MethodGet {
		w.Write(data)
	}
	return nil
}

// source finds the object a copy is made from.
func (s *Server) source(r *http.Request, into string) (*Object, string, *problem) {
	raw, query, _ := strings.Cut(r.Header.Get("X-Amz-Copy-Source"), "?")
	version, isVersion := strings.CutPrefix(query, "versionId=")
	if isVersion {
		version, _ = url.QueryUnescape(version)
	}
	path, err := url.PathUnescape(raw)
	if err != nil {
		return nil, "", &problem{http.StatusBadRequest, "InvalidArgument", "Copy Source must mention the source bucket and key: sourcebucket/sourcekey"}
	}
	name, key, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if s.NoCopyAcross && name != into {
		return nil, "", &problem{http.StatusNotImplemented, "NotImplemented", "Copying between buckets is not supported"}
	}
	b := s.buckets[name]
	if b == nil {
		return nil, "", &problem{http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist"}
	}
	o, p := s.find(b, key, version)
	if p != nil {
		return nil, "", p
	}
	if m := r.Header.Get("X-Amz-Copy-Source-If-Match"); m != "" && m != `"`+o.ETag+`"` {
		return nil, "", changed
	}
	if path = name + "/" + key; version != "" { // what is copied is not what there is
		path = ""
	}
	return o, path, nil
}

func (s *Server) copy(w http.ResponseWriter, r *http.Request, name string, b *bucket, key string) *problem {
	from, path, p := s.source(r, name)
	if p != nil {
		return p
	}
	replace := r.Header.Get("X-Amz-Metadata-Directive") == "REPLACE"
	if path == name+"/"+key && !replace {
		return &problem{http.StatusBadRequest, "InvalidRequest", "This copy request is illegal because it is trying to copy an object to itself without changing the object's metadata, storage class, website redirect location or encryption attributes."}
	}
	if len(from.Data) > 5<<30 {
		return &problem{http.StatusBadRequest, "InvalidRequest", "The specified copy source is larger than the maximum allowable size for a copy source: 5368709120"}
	}
	header := from.Header
	if replace {
		header = kept(r.Header)
	}
	o := s.object(from.Data, header)
	s.put(b, key, o)
	named(w, o)
	reply(w, struct {
		XMLName      xml.Name `xml:"CopyObjectResult"`
		ETag         string
		LastModified time.Time
	}{ETag: `"` + o.ETag + `"`, LastModified: o.Modified})
	return nil
}

func (s *Server) putPart(w http.ResponseWriter, r *http.Request, name string, b *bucket, key string, q url.Values, body []byte) *problem {
	u := b.uploads[q.Get("uploadId")]
	if u == nil || u.key != key {
		return noUpload
	}
	n, err := strconv.Atoi(q.Get("partNumber"))
	if err != nil || n < 1 || n > 10000 {
		return &problem{http.StatusBadRequest, "InvalidArgument", "Part number must be an integer between 1 and 10000, inclusive"}
	}
	if r.Header.Get("X-Amz-Copy-Source") == "" {
		u.parts[n] = s.object(body, nil)
		w.Header().Set("ETag", `"`+u.parts[n].ETag+`"`)
		return nil
	}
	from, _, p := s.source(r, name)
	if p != nil {
		return p
	}
	var first, last int
	if _, err := fmt.Sscanf(r.Header.Get("X-Amz-Copy-Source-Range"), "bytes=%d-%d", &first, &last); err != nil || first > last || last >= len(from.Data) {
		return &problem{http.StatusBadRequest, "InvalidArgument", "The x-amz-copy-source-range value must be of the form bytes=first-last"}
	}
	u.parts[n] = s.object(slices.Clone(from.Data[first:last+1]), nil)
	reply(w, struct {
		XMLName xml.Name `xml:"CopyPartResult"`
		ETag    string
	}{ETag: `"` + u.parts[n].ETag + `"`})
	return nil
}

func (s *Server) complete(w http.ResponseWriter, b *bucket, key, id string, body []byte) *problem {
	u := b.uploads[id]
	if u == nil || u.key != key {
		return noUpload
	}
	var doc struct {
		Part []struct {
			PartNumber int
			ETag       string
		}
	}
	if err := xml.Unmarshal(body, &doc); err != nil || len(doc.Part) == 0 {
		return &problem{http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema"}
	}
	var data []byte
	sums := md5.New()
	for i, p := range doc.Part {
		if i > 0 && p.PartNumber <= doc.Part[i-1].PartNumber {
			return &problem{http.StatusBadRequest, "InvalidPartOrder", "The list of parts was not in ascending order."}
		}
		o := u.parts[p.PartNumber]
		if o == nil || strings.Trim(p.ETag, `"`) != o.ETag {
			return &problem{http.StatusBadRequest, "InvalidPart", "One or more of the specified parts could not be found."}
		}
		if i < len(doc.Part)-1 && int64(len(o.Data)) < s.MinPart {
			return &problem{http.StatusBadRequest, "EntityTooSmall", "Your proposed upload is smaller than the minimum allowed size"}
		}
		data = append(data, o.Data...)
		sum, _ := hex.DecodeString(o.ETag)
		sums.Write(sum)
	}
	o := s.object(data, u.header)
	o.ETag = fmt.Sprintf("%x-%d", sums.Sum(nil), len(doc.Part))
	s.put(b, key, o)
	named(w, o)
	delete(b.uploads, id)
	reply(w, struct {
		XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
		ETag    string
	}{ETag: `"` + o.ETag + `"`})
	return nil
}

func (s *Server) listParts(w http.ResponseWriter, b *bucket, key string, q url.Values) *problem {
	u := b.uploads[q.Get("uploadId")]
	if u == nil || u.key != key {
		return noUpload
	}
	type entry struct {
		PartNumber int
		ETag       string
		Size       int
	}
	doc := struct {
		XMLName              xml.Name `xml:"ListPartsResult"`
		IsTruncated          bool
		NextPartNumberMarker int
		Part                 []entry
	}{}
	marker, _ := strconv.Atoi(q.Get("part-number-marker"))
	for _, n := range slices.Sorted(maps.Keys(u.parts)) {
		if n <= marker {
			continue
		}
		if len(doc.Part) == s.PageSize {
			doc.IsTruncated = true
			break
		}
		doc.Part = append(doc.Part, entry{n, `"` + u.parts[n].ETag + `"`, len(u.parts[n].Data)})
		doc.NextPartNumberMarker = n
	}
	reply(w, doc)
	return nil
}

func (s *Server) listUploads(w http.ResponseWriter, b *bucket, q url.Values) {
	type entry struct {
		Key, UploadId string
		Initiated     time.Time
	}
	doc := struct {
		XMLName            xml.Name `xml:"ListMultipartUploadsResult"`
		EncodingType       string   `xml:",omitempty"`
		IsTruncated        bool
		NextKeyMarker      string
		NextUploadIdMarker string
		Upload             []entry
	}{}
	code := func(v string) string { return v }
	if q.Get("encoding-type") == "url" && !s.NoURLEncoding {
		doc.EncodingType, code = "url", func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "%2F", "/") }
	}
	order := func(x, y string) int { // by key, then by id
		return cmp.Or(cmp.Compare(b.uploads[x].key, b.uploads[y].key), cmp.Compare(x, y))
	}
	key, id := q.Get("key-marker"), q.Get("upload-id-marker")
	for _, i := range slices.SortedFunc(maps.Keys(b.uploads), order) {
		u := b.uploads[i]
		if !strings.HasPrefix(u.key, q.Get("prefix")) || key != "" && cmp.Or(cmp.Compare(u.key, key), cmp.Compare(i, id)) <= 0 {
			continue
		}
		if len(doc.Upload) == s.PageSize {
			doc.IsTruncated = true
			break
		}
		doc.Upload = append(doc.Upload, entry{code(u.key), i, u.started})
		doc.NextKeyMarker, doc.NextUploadIdMarker = code(u.key), i
	}
	reply(w, doc)
}

func (s *Server) deleteMany(w http.ResponseWriter, r *http.Request, b *bucket, body []byte) *problem {
	if s.NoBatchDelete {
		return &problem{http.StatusNotImplemented, "NotImplemented", "Deleting many objects at once is not supported"}
	}
	sum := md5.Sum(body)
	if r.Header.Get("Content-Md5") != base64.StdEncoding.EncodeToString(sum[:]) {
		return &problem{http.StatusBadRequest, "InvalidRequest", "Missing required header for this request: Content-MD5"}
	}
	var doc struct {
		Quiet  bool
		Object []struct{ Key, VersionId string }
	}
	if err := xml.Unmarshal(body, &doc); err != nil || len(doc.Object) == 0 || len(doc.Object) > 1000 {
		return &problem{http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema"}
	}
	type entry struct {
		Key           string
		VersionId     string `xml:",omitempty"`
		Code, Message string
	}
	out := struct {
		XMLName xml.Name `xml:"DeleteResult"`
		Error   []entry
	}{}
	for _, o := range doc.Object {
		if strings.HasPrefix(o.Key, "locked/") { // what the store will not let go of
			out.Error = append(out.Error, entry{o.Key, o.VersionId, "AccessDenied", "Access Denied"})
			continue
		}
		s.remove(b, o.Key, o.VersionId)
	}
	reply(w, out)
	return nil
}

// authorize checks who signed a request, and that what was signed is what arrived.
func (s *Server) authorize(r *http.Request, body []byte, name string) *problem {
	q := r.URL.Query()
	auth := r.Header.Get("Authorization")
	if auth == "" && !q.Has("X-Amz-Signature") {
		if slices.Contains(s.Public, name) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			return nil
		}
		return &problem{http.StatusForbidden, "AccessDenied", "Access Denied"}
	}
	var credential, signedHeaders, signature, stamp, hash string
	link := auth == ""
	if link {
		credential, signedHeaders, signature = q.Get("X-Amz-Credential"), q.Get("X-Amz-SignedHeaders"), q.Get("X-Amz-Signature")
		stamp, hash = q.Get("X-Amz-Date"), "UNSIGNED-PAYLOAD"
	} else {
		rest, ok := strings.CutPrefix(auth, "AWS4-HMAC-SHA256 ")
		if !ok {
			return &problem{http.StatusBadRequest, "InvalidArgument", "Unsupported Authorization Type"}
		}
		for _, field := range strings.Split(rest, ",") {
			k, v, _ := strings.Cut(strings.TrimSpace(field), "=")
			switch k {
			case "Credential":
				credential = v
			case "SignedHeaders":
				signedHeaders = v
			case "Signature":
				signature = v
			}
		}
		stamp, hash = r.Header.Get("X-Amz-Date"), r.Header.Get("X-Amz-Content-Sha256")
		if hash != "UNSIGNED-PAYLOAD" {
			if sum := sha256.Sum256(body); hash != hex.EncodeToString(sum[:]) {
				return &problem{http.StatusBadRequest, "XAmzContentSHA256Mismatch", "The provided 'x-amz-content-sha256' header does not match what was computed."}
			}
		}
		for header := range r.Header { // the protocol wants all of these signed
			if l := strings.ToLower(header); strings.HasPrefix(l, "x-amz-") && !slices.Contains(strings.Split(signedHeaders, ";"), l) {
				return &problem{http.StatusForbidden, "AccessDenied", "There were headers present in the request which were not signed: " + l}
			}
		}
	}
	at, err := time.Parse("20060102T150405Z", stamp)
	if err != nil {
		return &problem{http.StatusForbidden, "AccessDenied", "AWS authentication requires a valid Date or x-amz-date header"}
	}
	if link {
		seconds, _ := strconv.Atoi(q.Get("X-Amz-Expires"))
		if s.Now().After(at.Add(time.Duration(seconds) * time.Second)) {
			return &problem{http.StatusForbidden, "AccessDenied", "Request has expired"}
		}
	} else if s.Now().Sub(at).Abs() > 15*time.Minute {
		return &problem{http.StatusForbidden, "RequestTimeTooSkewed", "The difference between the request time and the current time is too large."}
	}
	scope := stamp[:8] + "/" + s.Region + "/s3/aws4_request"
	if who, rest, _ := strings.Cut(credential, "/"); who != s.AccessKey {
		return &problem{http.StatusForbidden, "InvalidAccessKeyId", "The AWS Access Key Id you provided does not exist in our records."}
	} else if rest != scope {
		return &problem{http.StatusBadRequest, "AuthorizationHeaderMalformed", "The authorization header is malformed; the region is wrong; expecting '" + s.Region + "'"}
	}

	// From here on, the request as the wire brought it.
	path, rawQuery, _ := strings.Cut(r.RequestURI, "?")
	var pairs []string
	for _, pair := range strings.Split(rawQuery, "&") {
		if k, _, _ := strings.Cut(pair, "="); pair == "" || k == "X-Amz-Signature" {
			continue
		} else if !strings.Contains(pair, "=") {
			pair += "="
		}
		pairs = append(pairs, pair)
	}
	slices.Sort(pairs)
	var headers string
	for _, h := range strings.Split(signedHeaders, ";") {
		v := strings.Join(r.Header.Values(h), ",")
		if h == "host" {
			v = r.Host
		}
		headers += h + ":" + strings.TrimSpace(v) + "\n"
	}
	canonical := sha256.Sum256([]byte(strings.Join([]string{r.Method, path, strings.Join(pairs, "&"), headers, signedHeaders, hash}, "\n")))
	secret := []byte("AWS4" + s.SecretKey)
	for _, v := range append(strings.Split(scope, "/"), "AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+hex.EncodeToString(canonical[:])) {
		m := hmac.New(sha256.New, secret)
		io.WriteString(m, v)
		secret = m.Sum(nil)
	}
	if hex.EncodeToString(secret) != signature {
		return &problem{http.StatusForbidden, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided. Check your key and signing method."}
	}
	return nil
}
