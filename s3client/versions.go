package s3client

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// What Versioning answers.
const (
	// VersionsNever is a bucket that never kept versions: what is replaced or deleted
	// is gone.
	VersionsNever = ""
	// VersionsEnabled is one that keeps what is replaced or deleted.
	VersionsEnabled = "Enabled"
	// VersionsSuspended is one that has the versions it kept and adds no more.
	VersionsSuspended = "Suspended"
)

// Versioning tells what a bucket does with what is replaced or deleted. In one that
// keeps versions, what is deleted is still there, and the store charges for it, until
// its versions are deleted.
func (c *Client) Versioning(ctx context.Context, bucket string) (string, error) {
	if bucket == "" {
		return "", errors.New("there is no bucket name")
	}
	resp, err := c.do(ctx, &request{method: http.MethodGet, bucket: bucket, query: url.Values{"versioning": {""}}})
	if err != nil {
		return "", err
	}
	var doc struct{ Status string }
	if err := decode(resp, &doc); err != nil {
		return "", err
	}
	return doc.Status, nil
}

// Version is one of the things a bucket that keeps versions has under a key: an object,
// as it was stored once, or the mark of having been deleted.
type Version struct {
	Object
	ID string // "null" is what was stored when the bucket kept no versions
	// Latest tells that it is what there is now, the one that is read when no version
	// is named.
	Latest bool
	// Deleted tells that it is not an object, but the mark of having been deleted. If
	// it is the latest one there is no object to read, and deleting the mark brings
	// back the one before.
	Deleted bool
}

// VersionPage is a piece of a listing of versions, in the order of the bytes of the
// keys and, of the same key, with the newest first.
type VersionPage struct {
	Versions []Version
	Prefixes []string // what Delimiter grouped, each ending in it
	Next     string   // the token of the next page; empty in the last one
}

// ListVersions returns one page of the versions in a bucket. In one that never kept
// them, each object has one.
func (c *Client) ListVersions(ctx context.Context, bucket string, opt ListOptions) (*VersionPage, error) {
	if bucket == "" {
		return nil, errors.New("there is no bucket name")
	}
	q := url.Values{"versions": {""}, "encoding-type": {"url"}, "prefix": {opt.Prefix}}
	if opt.Delimiter != "" {
		q.Set("delimiter", opt.Delimiter)
	}
	if opt.StartAfter != "" {
		q.Set("key-marker", opt.StartAfter)
	}
	if opt.Token != "" {
		key, id := cutLast(opt.Token)
		q.Set("key-marker", key)
		if id != "" {
			q.Set("version-id-marker", id)
		}
	}
	if opt.Max > 0 {
		q.Set("max-keys", strconv.Itoa(opt.Max))
	}
	resp, err := c.do(ctx, &request{method: http.MethodGet, bucket: bucket, query: q})
	if err != nil {
		return nil, err
	}
	var doc struct {
		EncodingType   string
		IsTruncated    bool
		CommonPrefixes []struct{ Prefix string }
		// Versions and marks come mixed, and how they are mixed matters.
		Entries []struct {
			XMLName      xml.Name
			Key          string
			VersionId    string
			IsLatest     bool
			LastModified time.Time
			ETag         string
			Size         int64
			StorageClass string
		} `xml:",any"`
	}
	if err := decode(resp, &doc); err != nil {
		return nil, err
	}
	plain := func(s string) (string, error) { return s, nil }
	if strings.EqualFold(doc.EncodingType, "url") {
		plain = url.QueryUnescape
	}
	page := new(VersionPage)
	for _, p := range doc.CommonPrefixes {
		prefix, err := plain(p.Prefix)
		if err != nil {
			return nil, fmt.Errorf("the store sent a prefix that cannot be decoded, %q: %w", p.Prefix, err)
		}
		page.Prefixes = append(page.Prefixes, prefix)
	}
	for _, e := range doc.Entries {
		deleted := e.XMLName.Local == "DeleteMarker"
		if !deleted && e.XMLName.Local != "Version" {
			continue
		}
		key, err := plain(e.Key)
		if err != nil {
			return nil, fmt.Errorf("the store sent a key that cannot be decoded, %q: %w", e.Key, err)
		}
		id := e.VersionId
		if id == "" {
			id = "null"
		}
		page.Versions = append(page.Versions, Version{
			Object: Object{Key: key, Size: e.Size, Modified: e.LastModified, ETag: unquote(e.ETag), StorageClass: e.StorageClass},
			ID:     id, Latest: e.IsLatest, Deleted: deleted,
		})
	}
	if doc.IsTruncated {
		// The next page begins after the last thing of this one, be it a version or a
		// prefix. The store also says where, but stores do not agree on whether that
		// comes encoded like the rest.
		last := ""
		if n := len(page.Versions); n > 0 {
			last = page.Versions[n-1].Key + "\x00" + page.Versions[n-1].ID
		}
		if n := len(page.Prefixes); n > 0 && page.Prefixes[n-1]+"\x00" > last {
			last = page.Prefixes[n-1] + "\x00"
		}
		if last == "" {
			return nil, errors.New("the store says there is more to list, and sent nothing")
		}
		page.Next = last
	}
	return page, nil
}

func cutLast(token string) (key, id string) {
	i := strings.LastIndexByte(token, 0)
	if i < 0 {
		return token, ""
	}
	return token[:i], token[i+1:]
}

// VersionPages lists versions page by page until the end. After an error there are no
// more.
func (c *Client) VersionPages(ctx context.Context, bucket string, opt ListOptions) iter.Seq2[*VersionPage, error] {
	return func(yield func(*VersionPage, error) bool) {
		for {
			page, err := c.ListVersions(ctx, bucket, opt)
			if err != nil {
				yield(nil, err)
				return
			}
			if !yield(page, nil) || page.Next == "" {
				return
			}
			if page.Next == opt.Token { // or it would never end
				yield(nil, errors.New("the store does not go on listing: it sends the same again"))
				return
			}
			opt.Token = page.Next
		}
	}
}

// Versions lists versions one by one until the end. After an error there are no more.
// What a Delimiter groups is left out.
func (c *Client) Versions(ctx context.Context, bucket string, opt ListOptions) iter.Seq2[Version, error] {
	return func(yield func(Version, error) bool) {
		for page, err := range c.VersionPages(ctx, bucket, opt) {
			if err != nil {
				yield(Version{}, err)
				return
			}
			for _, v := range page.Versions {
				if !yield(v, nil) {
					return
				}
			}
		}
	}
}

// DeleteVersion deletes one version of an object for good, or the mark of having been
// deleted. If it is the latest one, what there is from then on is the one before.
func (c *Client) DeleteVersion(ctx context.Context, bucket, key, version string) error {
	if version == "" {
		return errors.New("there is no version to delete")
	}
	return c.delete(ctx, bucket, key, version)
}

// DeleteVersions is DeleteMany for versions, which only need their Key and their ID.
// What could not be deleted is told by its place in the slice.
func (c *Client) DeleteVersions(ctx context.Context, bucket string, versions []Version) (failed map[int]error, err error) {
	place := make(map[target]int, len(versions))
	targets := make([]target, len(versions))
	for i, v := range versions {
		if v.ID == "" {
			return nil, fmt.Errorf("there is no version of %q to delete", v.Key)
		}
		targets[i] = target{v.Key, v.ID}
		place[targets[i]] = i
	}
	bad, err := c.deleteAll(ctx, bucket, targets)
	failed = make(map[int]error, len(bad))
	for t, err := range bad {
		failed[place[t]] = err
	}
	return failed, err
}
