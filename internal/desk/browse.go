package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pablo-botella/jas3tool/internal/hint"
	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/s3client"
)

// wrongRequest is an error of whoever asks.
type wrongRequest string

func (e wrongRequest) Error() string { return string(e) }

func badRequest(format string, args ...any) error { return wrongRequest(fmt.Sprintf(format, args...)) }

// answer writes what a request gets: a value, or why not.
func answer(w http.ResponseWriter, v any, err error) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if err != nil {
		status := http.StatusBadGateway // of the store
		var wrong wrongRequest
		switch {
		case errors.As(err, &wrong):
			status = http.StatusBadRequest
		case errors.Is(err, fs.ErrNotExist):
			status = http.StatusNotFound
		case errors.Is(err, fs.ErrPermission):
			status = http.StatusForbidden
		}
		w.WriteHeader(status)
		v = struct {
			Error string `json:"error"`
			Hint  string `json:"hint,omitempty"` // what to look at because of it
		}{err.Error(), hint.Of(err)}
	}
	json.NewEncoder(w).Encode(v) // nobody is there to hear if it fails
}

// placeOf reads from a request which place it is about.
func placeOf(r *http.Request) (place, error) {
	q := r.URL.Query()
	p := place{Profile: q.Get("profile"), Bucket: q.Get("bucket"), Key: q.Get("key"), Version: q.Get("version")}
	return p, p.check()
}

func (p place) check() error {
	if p.Profile == "" || p.Bucket == "" {
		return badRequest("it does not say which store and bucket")
	}
	return nil
}

// lastContent looks for what an object had before it was deleted, among the versions that
// begin with the mark of that. more is that there are others that are not here.
func lastContent(ctx context.Context, c *s3client.Client, bucket string, versions []s3client.Version, more bool) (*s3client.Version, error) {
	key := versions[0].Key
	for _, v := range versions {
		if v.Key != key {
			return nil, nil
		}
		if !v.Deleted {
			return &v, nil
		}
	}
	if !more {
		return nil, nil
	}
	for v, err := range c.Versions(ctx, bucket, s3client.ListOptions{Prefix: key}) {
		if err != nil {
			return nil, err
		}
		if v.Key != key {
			break
		}
		if !v.Deleted {
			return &v, nil
		}
	}
	return nil, nil
}

// details is all there is to say of an object that its row does not say already. The page
// puts both together, so nothing here can have a name that the row has.
type details struct {
	Address   string `json:"address"`
	URL       string `json:"url"`
	Exact     string `json:"exact"`   // the size, byte by byte
	Changed   string `json:"changed"` // and the time, to the second
	Type      string `json:"type"`
	ETag      string `json:"etag"`
	MD5       string `json:"md5"`
	Version   string `json:"version"`
	Encrypted string `json:"encrypted"`
	Headers   []pair `json:"headers"` // the rest of them
	Metadata  []pair `json:"metadata"`
	Preview   string `json:"preview"`        // "picture", "text" or, if it cannot be shown, nothing
	Part      bool   `json:"part"`           // what is shown is only the beginning
	Gone      bool   `json:"gone,omitempty"` // it is not there: it may have been deleted since it was listed
}

// pair is something that an object says of itself.
type pair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// toSeconds is how a moment is written when the minute is not enough.
const toSeconds = "2006-01-02 15:04:05"

func (d *Desk) details(r *http.Request) (any, error) {
	p, err := placeOf(r)
	if err != nil {
		return nil, err
	}
	c, err := d.client(p.Profile)
	if err != nil {
		return nil, err
	}
	info, err := c.HeadVersion(r.Context(), p.Bucket, p.Key, p.Version)
	if errors.Is(err, fs.ErrNotExist) {
		return details{Address: p.String(), Headers: []pair{}, Metadata: []pair{}, Gone: true}, nil // that is an answer too
	}
	if err != nil {
		return nil, err
	}
	out := details{
		Address: p.String(), Exact: text.Count(info.Size, "byte"), Type: text.Visible(info.ContentType), ETag: info.ETag,
		Version: info.VersionID, Encrypted: info.Encryption, Headers: []pair{}, Metadata: []pair{},
		Preview: previewOf(p.Key, info),
	}
	if !info.Modified.IsZero() {
		out.Changed = info.Modified.Local().Format(toSeconds)
	}
	out.Part = out.Preview == "text" && info.Size > maxText
	out.URL, _ = c.URL(p.Bucket, p.Key)
	out.MD5, _ = info.MD5()
	for _, h := range headerFields(&info.Headers) {
		if *h.value != "" && h.value != &info.ContentType {
			out.Headers = append(out.Headers, pair{h.name, text.Visible(*h.value)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(info.Metadata)) {
		out.Metadata = append(out.Metadata, pair{text.Visible(name), text.Visible(info.Metadata[name])})
	}
	return out, nil
}

type headerField struct {
	name  string
	value *string
}

// headerFields are the headers of an object, with their names.
func headerFields(h *s3client.Headers) []headerField {
	return []headerField{
		{"Content-Type", &h.ContentType}, {"Cache-Control", &h.CacheControl}, {"Content-Disposition", &h.ContentDisposition},
		{"Content-Encoding", &h.ContentEncoding}, {"Content-Language", &h.ContentLanguage}, {"Expires", &h.Expires},
	}
}

// version is one of an object, as the page shows it.
type version struct {
	ID      string `json:"id"`
	When    string `json:"when"`
	Size    string `json:"size"`
	Bytes   int64  `json:"bytes"`
	Deleted bool   `json:"deleted"` // it is the mark of that
	Has     bool   `json:"has"`     // and if it is not, there is something in it
	Old     bool   `json:"old"`     // that is not what there is now
}

// maxVersions is how many versions of one object the page shows.
const maxVersions = 500

// keepsThem tells what a bucket does with the versions.
func (d *Desk) keepsThem(r *http.Request) (any, error) {
	p, err := placeOf(r)
	if err != nil {
		return nil, err
	}
	return map[string]string{"keeps": d.keepsVersions(r.Context(), p)}, nil
}

func (d *Desk) versions(r *http.Request) (any, error) {
	p, err := placeOf(r)
	if err != nil {
		return nil, err
	}
	out := struct {
		Versions []version `json:"versions"`
		More     bool      `json:"moreVersions"`
		Several  bool      `json:"several"` // there is something to see besides what there is now
	}{Versions: []version{}}
	if d.keepsVersions(r.Context(), p) == s3client.VersionsNever {
		return out, nil
	}
	c, err := d.client(p.Profile)
	if err != nil {
		return nil, err
	}
	for v, err := range c.Versions(r.Context(), p.Bucket, s3client.ListOptions{Prefix: p.Key}) {
		if err != nil {
			return nil, err
		}
		if v.Key != p.Key {
			break
		}
		if len(out.Versions) == maxVersions {
			out.More = true
			break
		}
		one := version{ID: v.ID, When: v.Modified.Local().Format(toSeconds), Bytes: v.Size, Deleted: v.Deleted, Has: !v.Deleted, Old: !v.Deleted && !v.Latest}
		if one.Size = "deleted"; one.Has {
			one.Size = text.Size(v.Size)
		}
		out.Versions = append(out.Versions, one)
		out.Several = out.Several || len(out.Versions) > 1 || v.Deleted
	}
	return out, nil
}

// link returns an address that lets whoever has it read an object for a while.
func (d *Desk) link(r *http.Request) (any, error) {
	p, err := placeOf(r)
	if err != nil {
		return nil, err
	}
	c, err := d.client(p.Profile)
	if err != nil {
		return nil, err
	}
	seconds, err := strconv.ParseInt(r.URL.Query().Get("seconds"), 10, 32)
	if err != nil || seconds <= 0 {
		return nil, badRequest("it does not say for how long")
	}
	opt := s3client.LinkOptions{Version: p.Version}
	if r.URL.Query().Get("save") != "" {
		opt.Filename = base(p.Key)
	}
	url, err := c.Link(p.Bucket, p.Key, time.Duration(seconds)*time.Second, opt)
	return map[string]string{"url": url}, err
}

// What is shown of an object without reading it into a file.
const (
	maxText    = 64 << 10
	maxPicture = 32 << 20
)

// previewOf tells how the page can show what an object has.
func previewOf(key string, info *s3client.Info) string {
	kind := plainType(info.ContentType)
	switch {
	case info.Size == 0 || info.ContentEncoding != "":
		return ""
	case pictures[kind]:
		if info.Size <= maxPicture {
			return "picture"
		}
		return ""
	case strings.HasPrefix(kind, "text/"), texts[strings.TrimPrefix(kind, "application/")], strings.HasSuffix(kind, "+json"), strings.HasSuffix(kind, "+xml"):
		return "text"
	case kind == "", strings.HasSuffix(kind, "/octet-stream"): // nobody said what it is
		if texts[strings.TrimPrefix(strings.ToLower(path.Ext(key)), ".")] {
			return "text"
		}
	}
	return ""
}

// plainType is the type of an object, without what comes after it.
func plainType(s string) string {
	s, _, _ = strings.Cut(strings.ToLower(s), ";")
	return strings.TrimSpace(s)
}

// texts are what is text, although its type does not begin like that, and the ends of the
// names of what is.
var texts = map[string]bool{}

func init() {
	for name := range strings.FieldsSeq("txt md json xml csv tsv log yaml yml toml ini conf cfg htm html css js mjs ts go mod c h cpp py rs rb sh bat cmd ps1 sql prg " +
		"javascript x-javascript x-yaml x-sh x-shellscript x-ndjson ld+json") {
		texts[name] = true
	}
}

// pictures are the types a page can show in an img, where nothing in them can run.
var pictures = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/avif": true,
	"image/svg+xml": true, "image/bmp": true, "image/x-icon": true, "image/vnd.microsoft.icon": true,
}

// content answers with what an object has, for the page to show it. What it has comes from
// anywhere, so it is never given as something that can do anything: pictures are for an
// img, and the rest is text.
func (d *Desk) content(w http.ResponseWriter, r *http.Request) {
	p, err := placeOf(r)
	if err != nil {
		answer(w, nil, err)
		return
	}
	c, err := d.client(p.Profile)
	if err != nil {
		answer(w, nil, err)
		return
	}
	opt := s3client.GetOptions{Version: p.Version}
	picture := r.URL.Query().Get("as") == "picture"
	if !picture {
		opt.Length = maxText
	}
	data, err := c.Get(r.Context(), p.Bucket, p.Key, opt)
	var refused *s3client.Error
	if errors.As(err, &refused) && refused.Status == http.StatusRequestedRangeNotSatisfiable { // it is empty
		answer(w, nil, nil)
		return
	}
	if err != nil {
		answer(w, nil, err)
		return
	}
	defer data.Close()
	kind := plainType(data.Info.ContentType)
	if picture && (!pictures[kind] || data.Info.Size > maxPicture) {
		answer(w, nil, badRequest("it cannot be shown"))
		return
	}
	if !picture {
		kind = "text/plain; charset=utf-8"
	}
	h := w.Header()
	h.Set("Content-Type", kind)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	if picture {
		io.Copy(w, data)
		return
	}
	some, _ := io.ReadAll(data)
	for i := range min(len(some), utf8.UTFMax-1) { // the last letter can be cut
		if last := some[len(some)-1-i:]; utf8.RuneStart(last[0]) {
			if !utf8.FullRune(last) {
				some = some[:len(some)-1-i]
			}
			break
		}
	}
	w.Write(some)
}
