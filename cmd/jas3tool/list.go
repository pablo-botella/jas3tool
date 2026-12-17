package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/profiles"
	"github.com/pablo-botella/jas3tool/s3client"
)

// entry is something that is in a store, as programs read it.
type entry struct {
	Type     string            `json:"type"` // bucket, folder, object, version or upload
	Address  string            `json:"address"`
	Bucket   string            `json:"bucket"`
	Key      string            `json:"key,omitempty"`
	Size     *int64            `json:"size,omitempty"`
	Modified *time.Time        `json:"modified,omitempty"`
	Created  *time.Time        `json:"created,omitempty"`
	ETag     string            `json:"etag,omitempty"`
	Class    string            `json:"storage_class,omitempty"`
	Kind     string            `json:"content_type,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
	Version  string            `json:"version_id,omitempty"`
	Latest   bool              `json:"latest,omitempty"`
	Deleted  bool              `json:"deleted,omitempty"`
	Crypt    string            `json:"encryption,omitempty"`
	MD5      string            `json:"md5,omitempty"`
	UploadID string            `json:"upload_id,omitempty"`
	Error    string            `json:"error,omitempty"`
}

func utc(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

func local(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func (a *app) amount(n int64) string {
	if a.opt.human {
		return text.Size(n)
	}
	return fmt.Sprint(n)
}

// row writes one line of a listing: when, how much and what.
func (a *app) row(when, size, name string) error {
	return a.out.text("%-19s  %12s  %s\n", when, size, text.Visible(name))
}

var cmdList = &command{
	name: "ls", args: "[address...]", about: "list buckets, folders and objects",
	more: `
With no address, or with s3://, it lists the buckets the keys can see. With one, what
there is whose name begins like that: s3://photos/2026/ is what is in that folder, and
s3://photos/2026 also shows the folder itself, and a 2026.zip. With -r, all there is
under it, with no folders.`,
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.sizes(fs)
		o.list(fs)
		fs.BoolVar(&o.recursive, "r", false, "everything, and not just one level")
		fs.BoolVar(&o.names, "names", false, "only the addresses of the objects, one on each line, for other commands")
		fs.BoolVar(&o.versions, "versions", false, "all the versions there are, and what was deleted; see jas3tool help\nversions")
		fs.Var(&o.include, "include", "only what matches a `pattern`; it can be repeated")
		fs.Var(&o.exclude, "exclude", "except what matches a `pattern`; it can be repeated.\nSee jas3tool help patterns")
	},
	run: func(a *app, args []string) error {
		if a.opt.names && a.opt.versions {
			return usagef("a name does not say which version it is of: it takes -json")
		}
		if len(args) == 0 {
			args = []string{scheme}
		}
		for _, arg := range args {
			d, err := parseAddress(arg)
			switch {
			case err != nil:
			case d.bucket == "":
				err = a.listBuckets(d)
			case a.opt.versions:
				err = a.listVersions(d)
			default:
				err = a.listObjects(d)
			}
			if err != nil {
				return err
			}
		}
		return nil
	},
}

func (a *app) listBuckets(d address) error {
	c, err := a.client(d.profile)
	if err != nil {
		return err
	}
	buckets, err := c.Buckets(a.ctx)
	if onlyDenied(err) {
		return fmt.Errorf("%w. The keys may not list the buckets, but may be good for one whose name is known: s3://bucket", err)
	}
	if err != nil {
		return err
	}
	for _, b := range buckets {
		d.bucket = b.Name
		switch {
		case a.opt.json:
			err = a.out.record(entry{Type: "bucket", Address: d.String(), Bucket: b.Name, Created: utc(b.Created)})
		case a.opt.names:
			err = a.out.text("%v\n", d)
		default:
			err = a.out.text("%-19s  %v\n", local(b.Created), d)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *app) listObjects(d address) error {
	c, err := a.client(d.profile)
	if err != nil {
		return err
	}
	opt := s3client.ListOptions{Prefix: d.key}
	if !a.opt.recursive {
		opt.Delimiter = "/"
	}
	inside := d.key[:strings.LastIndexByte(d.key, '/')+1] // what the patterns are about
	failed := false
	for page, err := range c.Pages(a.ctx, d.bucket, opt) {
		if err != nil {
			return err
		}
		// Folders and objects come apart, each in order, and are shown as one list.
		folders, objects := page.Prefixes, page.Objects
		for len(folders)+len(objects) > 0 {
			if len(objects) == 0 || len(folders) > 0 && folders[0] < objects[0].Key {
				name := folders[0]
				folders = folders[1:]
				if !a.match.Match(strings.TrimPrefix(name, inside)) || a.opt.names {
					continue
				}
				at := d.with(name)
				if a.opt.json {
					err = a.out.record(entry{Type: "folder", Address: at.String(), Bucket: at.bucket, Key: name})
				} else {
					err = a.row("", "DIR", name)
				}
			} else {
				o := objects[0]
				objects = objects[1:]
				if !a.match.Match(strings.TrimPrefix(o.Key, inside)) {
					continue
				}
				at := d.with(o.Key)
				switch {
				case a.opt.json:
					err = a.out.record(entry{Type: "object", Address: at.String(), Bucket: at.bucket, Key: o.Key, Size: &o.Size, Modified: utc(o.Modified), ETag: o.ETag, Class: o.StorageClass})
				case a.opt.names && strings.ContainsAny(o.Key, "\r\n"):
					a.out.note("jas3tool: %v does not fit on a line: it takes -json", at)
					failed = true
				case a.opt.names:
					err = a.out.text("%v\n", at)
				default:
					err = a.row(local(o.Modified), a.amount(o.Size), o.Key)
				}
			}
			if err != nil {
				return err
			}
		}
		if err := a.out.flush(); err != nil {
			return err
		}
	}
	if failed {
		return errReported
	}
	return nil
}

// listVersions is listObjects for all there was, and not only what there is.
func (a *app) listVersions(d address) error {
	c, err := a.client(d.profile)
	if err != nil {
		return err
	}
	opt := s3client.ListOptions{Prefix: d.key}
	if !a.opt.recursive {
		opt.Delimiter = "/"
	}
	inside := d.key[:strings.LastIndexByte(d.key, '/')+1]
	for page, err := range c.VersionPages(a.ctx, d.bucket, opt) {
		if err != nil {
			return err
		}
		folders, versions := page.Prefixes, page.Versions
		for len(folders)+len(versions) > 0 {
			if len(versions) == 0 || len(folders) > 0 && folders[0] < versions[0].Key {
				name := folders[0]
				folders = folders[1:]
				if !a.match.Match(strings.TrimPrefix(name, inside)) {
					continue
				}
				if at := d.with(name); a.opt.json {
					err = a.out.record(entry{Type: "folder", Address: at.String(), Bucket: at.bucket, Key: name})
				} else {
					err = a.row("", "DIR", name)
				}
			} else {
				v := versions[0]
				versions = versions[1:]
				if !a.match.Match(strings.TrimPrefix(v.Key, inside)) {
					continue
				}
				size := a.amount(v.Size)
				if v.Deleted {
					size = "DELETED"
				}
				if at := d.with(v.Key); a.opt.json {
					e := entry{Type: "version", Address: at.String(), Bucket: at.bucket, Key: v.Key, Modified: utc(v.Modified), ETag: v.ETag, Class: v.StorageClass,
						Version: v.ID, Latest: v.Latest, Deleted: v.Deleted}
					if !v.Deleted {
						e.Size = &v.Size
					}
					err = a.out.record(e)
				} else {
					err = a.out.text("%-19s  %12s  %s%s\n", local(v.Modified), size, text.Visible(v.Key), versionName(v.ID))
				}
			}
			if err != nil {
				return err
			}
		}
		if err := a.out.flush(); err != nil {
			return err
		}
	}
	return nil
}

var cmdStat = &command{
	name: "stat", args: "address...", about: "say all that is known of some objects",
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.sizes(fs)
		o.list(fs)
		o.oneVersion(fs)
	},
	run: func(a *app, args []string) error {
		if len(args) == 0 {
			return usagef("there is no address")
		}
		failed := false
		for _, arg := range args {
			d, o, err := a.one(arg)
			if err != nil {
				return err
			}
			info, err := o.Client.HeadVersion(a.ctx, o.Bucket, o.Key, o.Version)
			switch {
			case err != nil && a.ctx.Err() != nil:
				return err
			case err != nil && a.opt.json:
				failed = true
				err = a.out.record(entry{Type: "object", Address: d.String(), Bucket: o.Bucket, Key: o.Key, Error: err.Error()})
			case err != nil:
				failed = true
				a.out.note("jas3tool: %v", err)
				err = nil
			case a.opt.json:
				sum, _ := info.MD5()
				err = a.out.record(entry{Type: "object", Address: d.String(), Bucket: o.Bucket, Key: o.Key, Size: &info.Size, Modified: utc(info.Modified),
					ETag: info.ETag, MD5: sum, Class: info.StorageClass, Kind: info.ContentType, Headers: said(info.Headers), Metadata: info.Metadata,
					Version: info.VersionID, Crypt: info.Encryption})
			default:
				err = a.describe(d, info)
			}
			if err != nil {
				return err
			}
		}
		if failed {
			return errReported
		}
		return nil
	},
}

// said are the headers of an object that few have.
func said(h s3client.Headers) map[string]string {
	out := map[string]string{}
	for name, v := range map[string]string{
		"cache-control": h.CacheControl, "content-disposition": h.ContentDisposition, "content-encoding": h.ContentEncoding,
		"content-language": h.ContentLanguage, "expires": h.Expires,
	} {
		if v != "" {
			out[name] = v
		}
	}
	return out
}

func (a *app) describe(d address, info *s3client.Info) error {
	var sb strings.Builder
	line := func(name, v string) {
		if v != "" {
			fmt.Fprintf(&sb, "  %-20s  %s\n", name, text.Visible(v))
		}
	}
	fmt.Fprintf(&sb, "%s\n", text.Visible(d.String()))
	line("size", a.amount(info.Size))
	line("modified", local(info.Modified))
	line("content-type", info.ContentType)
	others := said(info.Headers)
	for _, name := range slices.Sorted(maps.Keys(others)) {
		line(name, others[name])
	}
	for _, name := range slices.Sorted(maps.Keys(info.Metadata)) {
		line("meta "+name, info.Metadata[name])
	}
	line("etag", info.ETag)
	line("storage class", info.StorageClass)
	line("version", info.VersionID)
	line("encryption", info.Encryption)
	return a.out.text("%s", sb.String())
}

var cmdDu = &command{
	name: "du", args: "address...", about: "say how much there is under some addresses",
	more: `
It counts the objects whose names begin like the address. With -depth it also says how
much there is in each folder, down to that many levels.`,
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.sizes(fs)
		o.list(fs)
		fs.IntVar(&o.depth, "depth", 0, "how many `levels` of folders to tell apart")
		fs.BoolVar(&o.versions, "versions", false, "count all the versions there are, which is what takes up space;\nsee jas3tool help versions")
	},
	run: func(a *app, args []string) error {
		if len(args) == 0 {
			return usagef("there is no address")
		}
		for _, arg := range args {
			d, err := place(arg)
			if err != nil {
				return err
			}
			if err := a.usage(d); err != nil {
				return err
			}
		}
		return nil
	},
}

// total is how much there is in a place.
type total struct{ objects, bytes int64 }

func (a *app) usage(d address) error {
	c, err := a.client(d.profile)
	if err != nil {
		return err
	}
	opt := s3client.ListOptions{Prefix: d.key}
	all := c.Objects(a.ctx, d.bucket, opt)
	if a.opt.versions {
		all = func(yield func(s3client.Object, error) bool) {
			for v, err := range c.Versions(a.ctx, d.bucket, opt) {
				if !v.Deleted && !yield(v.Object, err) {
					return
				}
			}
		}
	}
	sums := map[string]*total{d.key: {}}
	for o, err := range all {
		if err != nil {
			return err
		}
		add := func(key string) {
			if sums[key] == nil {
				sums[key] = new(total)
			}
			sums[key].objects++
			sums[key].bytes += o.Size
		}
		add(d.key)
		at := len(d.key)
		for range a.opt.depth {
			i := strings.IndexByte(o.Key[at:], '/')
			if i < 0 {
				break
			}
			at += i + 1
			add(o.Key[:at])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(sums)) {
		at, sum := d.with(key), sums[key]
		if a.opt.json {
			err = a.out.record(struct {
				Type    string `json:"type"`
				Address string `json:"address"`
				Bucket  string `json:"bucket"`
				Key     string `json:"key"`
				Objects int64  `json:"objects"`
				Size    int64  `json:"size"`
			}{"usage", at.String(), at.bucket, key, sum.objects, sum.bytes})
		} else {
			err = a.out.text("%14s  %9d  %s\n", a.amount(sum.bytes), sum.objects, text.Visible(at.String()))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var cmdUploads = &command{
	name: "uploads", args: "address...", about: "list the uploads that were left half way, or give them up",
	more: `
What is large is stored in parts, and the store keeps the parts, and charges for them,
until somebody puts them together or gives them up. If a program dies in the middle
nobody does. This is for a bucket, or for what begins like an address.`,
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		fs.BoolVar(&o.abort, "abort", false, "give them up: the store deletes their parts")
		fs.Var(&o.older, "older", "only the ones that began longer ago than a `duration`: 7d, 12h")
	},
	run: func(a *app, args []string) error {
		if len(args) == 0 {
			return usagef("there is no address")
		}
		failed := false
		for _, arg := range args {
			d, err := place(arg)
			if err != nil {
				return err
			}
			c, err := a.client(d.profile)
			if err != nil {
				return err
			}
			// All of them first: giving one up while they are listed could make the
			// store skip others.
			var found []s3client.Upload
			for u, err := range c.Uploads(a.ctx, d.bucket, d.key) {
				if err != nil {
					return err
				}
				if a.opt.older == 0 || time.Since(u.Started) > time.Duration(a.opt.older) {
					found = append(found, u)
				}
			}
			for _, u := range found {
				at := d.with(u.Key)
				e := entry{Type: "upload", Address: at.String(), Bucket: d.bucket, Key: u.Key, Created: utc(u.Started), UploadID: u.ID}
				state := ""
				if a.opt.abort {
					if err := c.Abort(a.ctx, d.bucket, u.Key, u.ID); err != nil {
						failed, e.Error = true, err.Error()
						if !a.opt.json {
							a.out.note("jas3tool: %v", err)
							continue
						}
					}
					state = "  given up"
				}
				if a.opt.json {
					err = a.out.record(e)
				} else {
					err = a.out.text("%-19s  %s%s\n", local(u.Started), text.Visible(at.String()), state)
				}
				if err != nil {
					return err
				}
			}
		}
		if failed {
			return errReported
		}
		return nil
	},
}

// onlyDenied tells the answer to who may not do something, when it is not because of
// the keys themselves.
func onlyDenied(err error) bool {
	var e *s3client.Error
	return errors.As(err, &e) && e.Status == http.StatusForbidden && e.Code != "InvalidAccessKeyId" && e.Code != "SignatureDoesNotMatch"
}

var cmdProfiles = &command{
	name: "profiles", about: "list the profiles of the credentials file",
	more: `
It never shows a key, only where each one comes from. With -check it asks each store
something, to know whether it is there and takes the keys.`,
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		fs.BoolVar(&o.check, "check", false, "ask each store whether the keys are good")
	},
	run: func(a *app, args []string) error {
		if len(args) > 0 {
			return usagef("profiles takes no arguments")
		}
		f, err := a.credentials()
		if err != nil {
			return err
		}
		failed := false
		for _, name := range f.Names() {
			if a.opt.profile != "" && name != a.opt.profile {
				continue
			}
			p, _ := f.Get(name)
			r := struct {
				Type      string `json:"type"`
				Name      string `json:"name"`
				Endpoint  string `json:"endpoint"`
				Region    string `json:"region,omitempty"`
				PathStyle bool   `json:"path_style"`
				Keys      string `json:"keys"`
				Check     string `json:"check,omitempty"`
				Error     string `json:"error,omitempty"`
			}{Type: "profile", Name: name, Endpoint: p.Endpoint, Region: p.Region, PathStyle: p.PathStyle, Keys: origin(p)}
			if a.opt.check {
				r.Check = "good"
				if err := a.try(name); onlyDenied(err) {
					r.Check = "good, but not for listing buckets"
				} else if a.ctx.Err() != nil {
					return err
				} else if err != nil {
					failed, r.Check, r.Error = true, "bad", err.Error()
				}
			}
			if a.opt.json {
				err = a.out.record(r)
			} else {
				err = a.out.text("%-16s  %-40s  %-12s  %s", text.Visible(name), text.Visible(p.Endpoint), text.Visible(cmp.Or(p.Region, "-")), text.Visible(r.Keys))
				if a.opt.check {
					a.out.text("  %s", text.Visible(r.Check))
				}
				if r.Error != "" {
					a.out.text(": %s", text.Visible(r.Error))
				}
				a.out.text("\n")
			}
			if err != nil {
				return err
			}
			a.out.flush()
		}
		if failed {
			return errReported
		}
		return nil
	},
}

// origin says where the keys of a profile come from.
func origin(p profiles.Profile) string {
	var from []string
	for _, k := range []struct{ plain, b64, env, envB64 string }{
		{p.AccessKey, p.AccessKeyB64, p.AccessKeyEnv, p.AccessKeyEnvB64}, {p.SecretKey, p.SecretKeyB64, p.SecretKeyEnv, p.SecretKeyEnvB64},
	} {
		switch {
		case k.plain != "" || k.b64 != "":
			from = append(from, "the file")
		case k.env != "" || k.envB64 != "":
			from = append(from, "the variable "+k.env+k.envB64)
		}
	}
	if len(from) == 0 {
		return "no keys"
	}
	return "keys in " + strings.Join(slices.Compact(from), " and ")
}

// try asks a store something that needs good keys, if there are any.
func (a *app) try(name string) error {
	c, err := a.client(name)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
	defer cancel()
	_, err = c.Buckets(ctx)
	return err
}
