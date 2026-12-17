package s3client

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// emptySHA256 is the hash of a body that is not there.
	emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	// unsignedPayload goes in its place where the body cannot be known beforehand.
	unsignedPayload = "UNSIGNED-PAYLOAD"

	algorithm = "AWS4-HMAC-SHA256"
	stampForm = "20060102T150405Z"
)

// unsigned are the headers left out of the signature: the ones something on the way to
// the store may change or take away.
var unsigned = []string{"accept-encoding", "authorization", "connection", "content-length", "expect", "transfer-encoding", "user-agent"}

// sign adds AWS Signature Version 4 to a request, given the sha256 of its body. Every
// header already set is signed, but for the unsigned ones.
func (c *Client) sign(req *http.Request, bodyHash string, now time.Time) {
	stamp := now.UTC().Format(stampForm)
	req.Header.Set("X-Amz-Date", stamp)
	req.Header.Set("X-Amz-Content-Sha256", bodyHash)
	if c.cfg.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", c.cfg.SessionToken)
	}
	headers := map[string]string{"host": req.URL.Host}
	for name, values := range req.Header {
		if lower := strings.ToLower(name); !slices.Contains(unsigned, lower) {
			headers[lower] = strings.TrimSpace(strings.Join(values, ","))
		}
	}
	signed, signature := c.signature(req.Method, req.URL, headers, bodyHash, stamp)
	req.Header.Set("Authorization", algorithm+" Credential="+c.cfg.AccessKey+"/"+c.scope(stamp)+
		",SignedHeaders="+signed+",Signature="+signature)
}

// scope is what a signature is good for: a day, a region and a service.
func (c *Client) scope(stamp string) string {
	return stamp[:8] + "/" + c.cfg.Region + "/s3/aws4_request"
}

// signature works out the signature of a request, and the list of headers it covers.
func (c *Client) signature(method string, u *url.URL, headers map[string]string, bodyHash, stamp string) (signed, signature string) {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	slices.Sort(names)
	var canonical strings.Builder
	canonical.WriteString(method + "\n" + u.EscapedPath() + "\n" + u.RawQuery + "\n")
	for _, name := range names {
		canonical.WriteString(name + ":" + headers[name] + "\n")
	}
	signed = strings.Join(names, ";")
	canonical.WriteString("\n" + signed + "\n" + bodyHash)

	hash := sha256.Sum256([]byte(canonical.String()))
	toSign := algorithm + "\n" + stamp + "\n" + c.scope(stamp) + "\n" + hex.EncodeToString(hash[:])

	key := []byte("AWS4" + c.cfg.SecretKey)
	for _, part := range []string{stamp[:8], c.cfg.Region, "s3", "aws4_request"} {
		key = mac(key, part)
	}
	return signed, hex.EncodeToString(mac(key, toSign))
}

func mac(key []byte, s string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(s))
	return h.Sum(nil)
}

// MaxExpiry is how long a link may last: the protocol allows no more.
const MaxExpiry = 7 * 24 * time.Hour

// LinkOptions are what a link asks for, besides the object.
type LinkOptions struct {
	// Method is http.MethodGet, the one by default, to read an object, or
	// http.MethodPut to store one.
	Method string
	// Filename makes a browser save the object under that name instead of showing it.
	Filename string
	// ContentType is what the store will say the object is, whatever it has written.
	// With MethodPut it is the type the upload has to come with.
	ContentType string
	// Version is one of the versions of the object, in a bucket that keeps them, to
	// read that one and not the latest.
	Version string
}

// Link returns an address that lets whoever has it read an object, or store it, until
// it expires, with no keys. It is made here: the store is not asked, nor is it known
// whether the object exists.
func (c *Client) Link(bucket, key string, expires time.Duration, opt LinkOptions) (string, error) {
	if c.Anonymous() {
		return "", errors.New("there are no keys to sign a link with")
	}
	if err := object(bucket, key); err != nil {
		return "", err
	}
	if expires < time.Second || expires > MaxExpiry {
		return "", errors.New("a link lasts between a second and seven days")
	}
	u, err := c.address(bucket, key)
	if err != nil {
		return "", err
	}
	method := opt.Method
	if method == "" {
		method = http.MethodGet
	}
	stamp := c.now().Add(time.Duration(c.skew.Load())).UTC().Format(stampForm)
	headers := map[string]string{"host": u.Host}
	q := url.Values{}
	switch method {
	case http.MethodGet:
		if opt.Filename != "" {
			q.Set("response-content-disposition", "attachment; filename*=UTF-8''"+escape(opt.Filename, false))
		}
		if opt.ContentType != "" {
			q.Set("response-content-type", opt.ContentType)
		}
		if opt.Version != "" {
			q.Set("versionId", opt.Version)
		}
	case http.MethodPut:
		if opt.Version != "" {
			return "", errors.New("a version cannot be written to")
		}
		if opt.ContentType != "" {
			headers["content-type"] = opt.ContentType
		}
	default:
		return "", errors.New("a link is to GET or to PUT, not to " + method)
	}
	names := "host"
	if _, ok := headers["content-type"]; ok {
		names = "content-type;host"
	}
	q.Set("X-Amz-Algorithm", algorithm)
	q.Set("X-Amz-Credential", c.cfg.AccessKey+"/"+c.scope(stamp))
	q.Set("X-Amz-Date", stamp)
	q.Set("X-Amz-Expires", strconv.Itoa(int(expires/time.Second)))
	q.Set("X-Amz-SignedHeaders", names)
	if c.cfg.SessionToken != "" {
		q.Set("X-Amz-Security-Token", c.cfg.SessionToken)
	}
	u.RawQuery = canonicalQuery(q)
	_, signature := c.signature(method, u, headers, unsignedPayload, stamp)
	u.RawQuery += "&X-Amz-Signature=" + signature
	return u.String(), nil
}

// URL is the plain address of an object, with no signature: what a browser would ask
// for if the object were public.
func (c *Client) URL(bucket, key string) (string, error) {
	u, err := c.address(bucket, key)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// canonicalQuery writes a query the way the signature wants it, which is also how it
// is sent: in order, and with a value for every name.
func canonicalQuery(q url.Values) string {
	pairs := make([]string, 0, len(q))
	for name, values := range q {
		for _, v := range values {
			pairs = append(pairs, escape(name, false)+"="+escape(v, false))
		}
	}
	slices.Sort(pairs)
	return strings.Join(pairs, "&")
}

// escape percent-encodes the way the signature wants it: everything but the unreserved
// characters, and the slash in a path, byte by byte. net/url leaves more as is.
func escape(s string, path bool) string {
	const hexdigits = "0123456789ABCDEF"
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case 'a' <= ch && ch <= 'z', 'A' <= ch && ch <= 'Z', '0' <= ch && ch <= '9',
			strings.IndexByte("-._~", ch) >= 0, ch == '/' && path:
			sb.WriteByte(ch)
		default:
			sb.WriteByte('%')
			sb.WriteByte(hexdigits[ch>>4])
			sb.WriteByte(hexdigits[ch&15])
		}
	}
	return sb.String()
}
