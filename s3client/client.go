// Package s3client speaks the S3 protocol to any store that implements it, over the
// standard library alone.
//
//	c, err := s3client.New(s3client.Config{
//		Endpoint:  "https://s3.example.com", // always named: no provider is assumed
//		Region:    "auto",
//		AccessKey: access,
//		SecretKey: secret,
//	})
//	for page, err := range c.Pages(ctx, "bucket", s3client.ListOptions{Prefix: "photos/"}) {
//		...
//	}
//
// A [Client] is one store and who is asking. Each method is one operation of the
// protocol, with what every caller would otherwise have to write around it: the
// signature (AWS Signature Version 4), another try when a failure may pass, giving up
// on a connection that stopped moving, and an [Error] that says what the store said.
// Moving whole files, in parts and in parallel, is the business of the transfer
// package, which is built on this one.
package s3client

import (
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultAttempts = 5
	firstDelay      = 250 * time.Millisecond
	maxDelay        = 10 * time.Second
	maxRetryAfter   = 30 * time.Second // a store that asks for more is not waited for that long

	// defaultIdle is how long a request may go without a byte moving either way. The
	// slow part is the store thinking after it has the whole request.
	defaultIdle = 90 * time.Second
	// slowIdle is the same for what a store may take minutes to answer: putting the
	// parts of a large object together, or copying one.
	slowIdle = 10 * time.Minute
)

// Config says where the store is and who is asking. The credentials are the caller's
// business: this package never looks for them anywhere.
type Config struct {
	Endpoint string // scheme and host, "https://s3.example.com"; required
	Region   string // the store's region name; required to sign

	// PathStyle asks for endpoint/bucket/key instead of bucket.endpoint/key. Which
	// of the two works depends on the store.
	PathStyle bool

	// The key pair. Both empty means unsigned requests, for public objects.
	AccessKey string
	SecretKey string
	// SessionToken goes with keys that are temporary. Empty with the others.
	SessionToken string

	// HTTPClient makes the requests; nil is one of its own, set for transfers. Its
	// redirects are never followed.
	HTTPClient *http.Client
	// UserAgent is how the requests introduce themselves; empty is the package.
	UserAgent string
	// Attempts is how many times a request is made before its failure is given up
	// on, counting the first; 0 is 5 and 1 is no second try.
	Attempts int
	// IdleTimeout is how long a request may go with nothing moving; 0 is 90 seconds.
	IdleTimeout time.Duration
}

// Client is one store and who is asking. It is safe for concurrent use and holds
// nothing that has to be closed.
type Client struct {
	cfg  Config
	base url.URL
	http http.Client

	now  func() time.Time // the clock, for tests
	skew atomic.Int64     // how far the clock of the store is from this one

	noBatchDelete atomic.Bool // the store said it cannot delete many at once
}

// New checks a config and returns its client. It makes no request: whether the store
// is there, and takes the keys, is known with the first operation.
func New(cfg Config) (*Client, error) {
	if (cfg.AccessKey == "") != (cfg.SecretKey == "") {
		return nil, errors.New("access key and secret key go together: one of them is empty")
	}
	if cfg.AccessKey != "" && cfg.Region == "" {
		return nil, errors.New("a region is needed to sign requests")
	}
	if cfg.Endpoint == "" {
		return nil, errors.New("there is no endpoint")
	}
	u, err := url.Parse(cfg.Endpoint)
	if err == nil && u.User != nil { // without repeating what may be a password
		return nil, errors.New("the endpoint cannot carry a user or a password: the keys go apart")
	}
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("the endpoint must be like https://s3.example.com, not %q", cfg.Endpoint)
	}
	if !cfg.PathStyle && net.ParseIP(u.Hostname()) != nil {
		return nil, fmt.Errorf("the endpoint %q is an address and not a name: it can only be asked in path style", cfg.Endpoint)
	}
	// The port a scheme implies is not part of the host that gets signed.
	if p := u.Port(); p == "443" && u.Scheme == "https" || p == "80" && u.Scheme == "http" {
		u.Host = strings.TrimSuffix(u.Host, ":"+p)
	}
	if cfg.Attempts <= 0 {
		cfg.Attempts = defaultAttempts
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultIdle
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "jas3tool-s3client"
	}
	c := &Client{cfg: cfg, now: time.Now}
	c.base = url.URL{Scheme: u.Scheme, Host: strings.ToLower(u.Host), Path: strings.TrimSuffix(u.Path, "/")}
	if cfg.HTTPClient != nil {
		c.http = *cfg.HTTPClient
	} else {
		c.http.Transport = defaultTransport
	}
	// A signature is good for one host only, and a store that redirects is being
	// asked at the wrong endpoint or region: better said than followed.
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c, nil
}

// defaultTransport is shared, so clients of the same store share their connections.
var defaultTransport = NewTransport()

// NewTransport returns a transport like the one a Client uses when it is not given
// another, for whoever wants to change something of it or look at what goes through.
//
// Each request in flight has a connection: over HTTP/2 the parts of a transfer would
// share one, and its window. It is not a clone of the one of package http, which would
// go on offering HTTP/2 in the TLS handshake and then not understand the answer.
func NewTransport() *http.Transport {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       &tls.Config{NextProtos: []string{"http/1.1"}},
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
		Protocols:             p,
	}
}

// Config returns what the client was made with. It carries the keys.
func (c *Client) Config() Config { return c.cfg }

// Anonymous tells whether the requests of this client go unsigned.
func (c *Client) Anonymous() bool { return c.cfg.AccessKey == "" }

// Endpoint is the address of the store, written always in the same way: two clients
// with the same one ask the same store, be it as the same user or not.
func (c *Client) Endpoint() string { return c.base.String() }

// SameStore tells whether two clients ask the same store as the same user, so that an
// object can go from one to the other without leaving the store.
func (c *Client) SameStore(other *Client) bool {
	return c.base == other.base && c.cfg.Region == other.cfg.Region &&
		c.cfg.AccessKey == other.cfg.AccessKey && c.cfg.SecretKey == other.cfg.SecretKey &&
		c.cfg.SessionToken == other.cfg.SessionToken
}

// Error is an answer of the store that is not what was asked for. errors.Is tells two
// of them without looking at the codes, which each store words its own way:
// [fs.ErrNotExist] for what is not there and [fs.ErrPermission] for what is forbidden.
type Error struct {
	Method, Bucket, Key string // what was asked, and for what

	Status    int    // HTTP status
	Code      string // the store's own code, "NoSuchKey"; may be empty
	Message   string // the store's explanation; may be empty
	RequestID string // what the store calls this request, for its support; may be empty
}

func (e *Error) Error() string {
	var sb strings.Builder
	sb.WriteString(e.Method)
	if e.Bucket != "" {
		sb.WriteString(" s3://" + e.Bucket + "/" + e.Key)
	}
	fmt.Fprintf(&sb, ": %d %s", e.Status, http.StatusText(e.Status))
	if e.Code != "" && !strings.EqualFold(e.Code, strings.ReplaceAll(http.StatusText(e.Status), " ", "")) {
		sb.WriteString(": " + e.Code)
	}
	if e.Message != "" {
		sb.WriteString(": " + e.Message)
	}
	return sb.String()
}

// Is makes errors.Is work with fs.ErrNotExist and fs.ErrPermission.
func (e *Error) Is(target error) bool {
	switch target {
	case fs.ErrNotExist:
		return e.Status == http.StatusNotFound
	case fs.ErrPermission:
		return e.Status == http.StatusForbidden || e.Status == http.StatusUnauthorized
	}
	return false
}

// ErrStalled is why a request was given up on: nothing moved for too long.
var ErrStalled = errors.New("the connection stalled: nothing moved for too long")

// request is one operation, ready to be made as many times as it takes.
type request struct {
	method      string
	bucket, key string // no bucket is the store itself; no key, the bucket itself
	query       url.Values
	header      http.Header
	body        io.ReaderAt // nil when it has none
	size        int64       // of the body
	hash        string      // sha256 of the body, in hexadecimal
	sent        func(int64) // told how much of the body is gone; may be nil
	slow        bool        // the store may take long to answer
	inBody      bool        // a 200 may carry an error inside: the body has to be looked at
}

// do makes a request until it works, it fails for good or the attempts run out, and
// returns the answer. Closing its body is the caller's.
func (c *Client) do(ctx context.Context, r *request) (*http.Response, error) {
	u, err := c.address(r.bucket, r.key)
	if err != nil {
		return nil, err
	}
	u.RawQuery = canonicalQuery(r.query)
	for try := 1; ; try++ {
		resp, err := c.once(ctx, r, u)
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		wait, again := c.worthAnother(err, try)
		if !again || try >= c.cfg.Attempts {
			var answer *refused
			if errors.As(err, &answer) {
				err = answer.said
			}
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(wait):
		}
	}
}

// once makes a request one time. What it returns without an error is an answer with a
// good status.
func (c *Client) once(ctx context.Context, r *request, u *url.URL) (*http.Response, error) {
	idle := c.cfg.IdleTimeout
	if r.slow {
		idle = max(idle, slowIdle)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	dog := time.AfterFunc(idle, func() { cancel(ErrStalled) })
	stop := func() { dog.Stop(); cancel(nil) }
	moved := func(int) { dog.Reset(idle) }
	out := &outgoing{moved: moved, sent: r.sent}
	defer out.end()

	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), nil)
	if err != nil {
		stop()
		return nil, err
	}
	req.URL = u // as it was encoded: what is signed is what is sent
	for name, values := range r.header {
		req.Header[name] = values
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent)
	// Said out loud, or package http asks for gzip by itself and unpacks objects
	// that are stored compressed.
	req.Header.Set("Accept-Encoding", "identity")
	if r.body != nil {
		req.ContentLength = r.size
		req.Body = http.NoBody // with nothing to send, a body would go in chunks
		if r.size > 0 {
			req.Body = &watched{Reader: io.NewSectionReader(r.body, 0, r.size), moved: out.move}
		}
		if r.size > 1<<20 { // let the store refuse before everything is sent
			req.Header.Set("Expect", "100-continue")
		}
	}
	hash := r.hash
	if hash == "" {
		hash = emptySHA256
	}
	if !c.Anonymous() {
		c.sign(req, hash, c.now().Add(time.Duration(c.skew.Load())))
	}

	resp, err := c.http.Do(req)
	if err != nil {
		err = causeOf(ctx, err)
		stop()
		return nil, err
	}
	resp.Body = &watched{Reader: resp.Body, close: resp.Body, moved: moved, done: stop, ctx: ctx}
	moved(0)
	if resp.StatusCode/100 != 2 {
		defer resp.Body.Close()
		return nil, c.refusal(r, resp)
	}
	if r.inBody {
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return nil, err
		}
		if e := parseError(raw); e != nil {
			e.Method, e.Bucket, e.Key = r.method, r.bucket, r.key
			e.Status = http.StatusInternalServerError // what it would have said, had it not been too late
			return nil, e
		}
		resp.Body = io.NopCloser(strings.NewReader(string(raw)))
	}
	return resp, nil
}

// outgoing keeps count of a body on its way out. Package http may go on reading it for
// a moment after the request is over, and by then nobody wants to know.
type outgoing struct {
	moved func(int)
	sent  func(int64)

	mu   sync.Mutex
	gone int64
	over bool
}

func (o *outgoing) move(n int) {
	o.moved(n)
	if o.sent == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.over {
		o.gone += int64(n)
		o.sent(o.gone)
	}
}

func (o *outgoing) end() {
	o.mu.Lock()
	o.over = true
	o.mu.Unlock()
}

// watched is a body that tells when something of it moves.
type watched struct {
	io.Reader
	close io.Closer
	moved func(int)
	done  func()
	ctx   context.Context // to say why a read failed, not just that it was canceled
}

func (w *watched) Read(p []byte) (int, error) {
	n, err := w.Reader.Read(p)
	if n > 0 {
		w.moved(n)
	}
	if err != nil && err != io.EOF && w.ctx != nil {
		err = causeOf(w.ctx, err)
	}
	return n, err
}

func (w *watched) Close() error {
	var err error
	if w.close != nil {
		err = w.close.Close()
	}
	if w.done != nil {
		w.done()
	}
	return err
}

// causeOf is why a context ended, if that is why something failed, or err itself.
func causeOf(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

// worthAnother tells whether a failure may pass by itself, and how long to wait
// before finding out.
func (c *Client) worthAnother(err error, try int) (time.Duration, bool) {
	delay := min(firstDelay<<(try-1), maxDelay)
	delay = delay/2 + rand.N(delay/2+1) // so that many at once do not come back at once

	var answer *refused
	if errors.As(err, &answer) {
		if answer.retryAfter > 0 {
			delay = min(answer.retryAfter, maxRetryAfter)
		}
		if answer.said.Code == "RequestTimeTooSkewed" {
			return 0, c.setClock(answer.date)
		}
		return delay, answer.passing()
	}
	var inside *Error // one that came inside a good answer
	if errors.As(err, &inside) {
		return delay, true
	}
	// Anything else never got an answer.
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &dns) && dns.IsNotFound, errors.As(err, &cert):
		return 0, false
	case strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"),
		strings.Contains(err.Error(), "unsupported protocol scheme"):
		return 0, false
	}
	return delay, true
}

// setClock takes the time from an answer of the store that found ours too far off, and
// tells whether that changes anything.
func (c *Client) setClock(date string) bool {
	theirs, err := http.ParseTime(date)
	if err != nil {
		return false
	}
	skew := theirs.Sub(c.now())
	before := time.Duration(c.skew.Swap(int64(skew)))
	return (skew - before).Abs() > time.Minute
}

// refused is an answer with a bad status: the Error, with what only matters for trying
// again.
type refused struct {
	said       *Error
	retryAfter time.Duration
	date       string
}

func (e *refused) Error() string { return e.said.Error() }

func (e *refused) passing() bool {
	switch e.said.Code {
	case "RequestTimeout", "SlowDown", "InternalError", "ServiceUnavailable":
		return true
	case "NotImplemented":
		return false
	}
	switch e.said.Status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// refusal reads the XML a store explains itself with. Only its code and message are
// kept: the rest may repeat the access key and what was signed.
func (c *Client) refusal(r *request, resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e := parseError(raw)
	if e == nil {
		e = &Error{}
	}
	e.Method, e.Bucket, e.Key, e.Status = r.method, r.bucket, r.key, resp.StatusCode
	if e.RequestID == "" {
		e.RequestID = resp.Header.Get("X-Amz-Request-Id")
	}
	if resp.StatusCode/100 == 3 {
		hint := "the store wants to be asked somewhere else: check the endpoint and the region"
		if region := resp.Header.Get("X-Amz-Bucket-Region"); region != "" && region != c.cfg.Region {
			hint = fmt.Sprintf("the bucket is in the region %q", region)
		}
		e.Message = strings.TrimSpace(strings.TrimSuffix(e.Message, ".") + " (" + hint + ")")
	}
	out := &refused{said: e, date: resp.Header.Get("Date")}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
		out.retryAfter = time.Duration(s) * time.Second
	}
	return out
}

// parseError returns the error a document describes, or nil if it describes none.
func parseError(raw []byte) *Error {
	var doc struct {
		XMLName   xml.Name
		Code      string `xml:"Code"`
		Message   string `xml:"Message"`
		RequestID string `xml:"RequestId"`
	}
	if xml.Unmarshal(raw, &doc) != nil || doc.XMLName.Local != "Error" {
		return nil
	}
	return &Error{Code: doc.Code, Message: doc.Message, RequestID: doc.RequestID}
}

// address composes the address of an object, of a bucket when there is no key, or of
// the store when there is no bucket either, in the style the config asks for.
func (c *Client) address(bucket, key string) (*url.URL, error) {
	u := c.base
	path := u.Path
	switch {
	case bucket == "":
		path += "/"
	case !ValidBucket(bucket):
		return nil, fmt.Errorf("%q is not a bucket name", bucket)
	case c.cfg.PathStyle:
		path += "/" + bucket + "/" + key
	default:
		u.Host = bucket + "." + u.Host
		path += "/" + key
	}
	u.Path, u.RawPath = path, escape(path, true)
	return &u, nil
}

// ValidBucket tells whether a name could be a bucket's. Stores have rules of their
// own; this is only what keeps a name from becoming something else in an address.
func ValidBucket(name string) bool {
	return name != "" && name != "." && name != ".." &&
		strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_") == ""
}

// decode reads the XML of an answer into v and closes it.
func decode(resp *http.Response, v any) error {
	defer resp.Body.Close()
	if err := xml.NewDecoder(resp.Body).Decode(v); err != nil {
		return fmt.Errorf("the answer of the store cannot be understood: %w", err)
	}
	return nil
}

// drop reads what is left of an answer nobody wants, so its connection can be used
// again, and closes it.
func drop(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
}
