package main

import (
	"flag"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pablo-botella/jas3tool/s3client"
)

// options are the flags of all the commands. Each one takes the groups it needs, so the
// same flag is the same thing in all of them.
type options struct {
	profile, credentials string
	verbose              bool

	json, quiet, human bool

	recursive        bool
	version          string
	versions         bool
	from             string
	include, exclude list
	dryRun           bool
	skipExisting     bool
	force            bool

	jobs            int
	partSize, limit size
	resume          bool

	set     headers
	names   bool
	depth   int
	piece   span
	expires age
	put     bool
	save    string
	public  bool
	abort   bool
	older   age
	check   bool
}

func (o *options) store(fs *flag.FlagSet) {
	fs.StringVar(&o.profile, "profile", "", "the `name` of the profile to use where an address does not say another")
	fs.StringVar(&o.credentials, "credentials", "", "the credentials `file`; see jas3tool help credentials")
	fs.BoolVar(&o.verbose, "v", false, "say every request that is made, as it is answered")
}

func (o *options) output(fs *flag.FlagSet) {
	fs.BoolVar(&o.json, "json", false, "write a JSON object on each line; see jas3tool help json")
}

func (o *options) sizes(fs *flag.FlagSet) {
	fs.BoolVar(&o.human, "h", false, "write sizes for people, 1.5 MiB, and not in bytes")
}

func (o *options) list(fs *flag.FlagSet) {
	fs.StringVar(&o.from, "from", "", "read more arguments from a `file`, one on each line; - is the standard\ninput. What ls writes with -names or with -json is fine")
}

func (o *options) oneVersion(fs *flag.FlagSet) {
	fs.StringVar(&o.version, "version", "", "the `id` of one of the versions of the object, and not the last one;\nsee jas3tool help versions")
}

func (o *options) many(fs *flag.FlagSet) {
	o.list(fs)
	fs.BoolVar(&o.recursive, "r", false, "a folder, with all there is under it")
	fs.Var(&o.include, "include", "with -r, only what matches a `pattern`; it can be repeated")
	fs.Var(&o.exclude, "exclude", "with -r, except what matches a `pattern`; it can be repeated.\nSee jas3tool help patterns")
	fs.BoolVar(&o.dryRun, "dry-run", false, "say what would be done, and do nothing")
	fs.BoolVar(&o.quiet, "q", false, "say only what fails")
}

func (o *options) transfers(fs *flag.FlagSet) {
	fs.BoolVar(&o.skipExisting, "skip-existing", false, "leave alone what is already there with the same size")
	fs.IntVar(&o.jobs, "jobs", 0, "how many `things` go at once (default 8)")
	fs.Var(&o.partSize, "part-size", "`size` of the parts of what is large: 64M (default 16M)")
	fs.Var(&o.limit, "limit", "how much goes each second, at most: a `size`, 2M")
}

func (o *options) resumes(fs *flag.FlagSet) {
	fs.BoolVar(&o.resume, "resume", false, "if it is interrupted leave what is done, and go on from there the\nnext time. It is for what goes in parts")
}

func (o *options) headers(fs *flag.FlagSet) {
	h := &o.set
	for _, f := range []struct {
		to          *string
		name, about string
	}{
		{&h.ContentType, "type", "what it is: a content `type`, text/plain"},
		{&h.CacheControl, "cache-control", "how long it can be kept: max-age=3600, for browsers (a `value`)"},
		{&h.ContentDisposition, "disposition", "what browsers do with it: a `value`, attachment"},
		{&h.ContentEncoding, "encoding", "how it is compressed: a `value`, gzip"},
		{&h.ContentLanguage, "language", "the `language` it is in: es"},
		{&h.Expires, "expires-header", "until when it is good: an HTTP `date`"},
	} {
		fs.StringVar(f.to, f.name, "", f.about)
	}
	fs.Var((*pairs)(&h.Metadata), "meta", "a piece of metadata, `name=value`; it can be repeated")
}

// headers is what is to be said of an object, where it is asked for.
type headers s3client.Headers

func (h headers) any() bool {
	return h.ContentType != "" || h.CacheControl != "" || h.ContentDisposition != "" || h.ContentEncoding != "" ||
		h.ContentLanguage != "" || h.Expires != "" || h.Metadata != nil
}

// over returns what an object said of itself, changed by what is asked for. A piece of
// metadata with no value is taken out.
func (h headers) over(old s3client.Headers) s3client.Headers {
	for _, f := range []struct {
		to   *string
		from string
	}{
		{&old.ContentType, h.ContentType}, {&old.CacheControl, h.CacheControl}, {&old.ContentDisposition, h.ContentDisposition},
		{&old.ContentEncoding, h.ContentEncoding}, {&old.ContentLanguage, h.ContentLanguage}, {&old.Expires, h.Expires},
	} {
		if f.from != "" {
			*f.to = f.from
		}
	}
	meta := maps.Clone(old.Metadata)
	for name, v := range h.Metadata {
		if meta == nil {
			meta = map[string]string{}
		}
		if meta[name] = v; v == "" {
			delete(meta, name)
		}
	}
	old.Metadata = meta
	return old
}

type list []string

func (l *list) String() string     { return strings.Join(*l, " ") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

type pairs map[string]string

func (p *pairs) String() string {
	if p == nil {
		return ""
	}
	return strings.Join(slices.Sorted(maps.Keys(*p)), " ")
}

func (p *pairs) Set(s string) error {
	name, value, ok := strings.Cut(s, "=")
	if !ok || name == "" {
		return fmt.Errorf("it has to be like name=value")
	}
	if *p == nil {
		*p = pairs{}
	}
	(*p)[strings.ToLower(name)] = value
	return nil
}

// size is an amount of bytes written like 64M, 1.5GiB or 1048576.
type size int64

func (n *size) String() string {
	if n == nil || *n == 0 {
		return ""
	}
	return human(int64(*n))
}

func (n *size) Set(s string) error {
	digits := strings.TrimRight(strings.ToLower(strings.ReplaceAll(s, " ", "")), "ib")
	unit := 1.0
	if i := strings.IndexAny(digits, "kmgt"); i >= 0 && i == len(digits)-1 {
		unit = math.Pow(1024, float64(strings.IndexByte("kmgt", digits[i])+1))
		digits = digits[:i]
	}
	v, err := strconv.ParseFloat(digits, 64)
	if err != nil || !(v*unit >= 1) || v*unit > math.MaxInt64/2 { // NaN is not >= either
		return fmt.Errorf("a size is like 64M, 1.5G or 1048576")
	}
	*n = size(v * unit)
	return nil
}

// human writes an amount of bytes for people.
func human(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	v, unit := float64(n)/1024, 0
	for v >= 999.95 && unit < 4 {
		v, unit = v/1024, unit+1
	}
	return fmt.Sprintf("%.1f %ciB", v, "KMGTP"[unit])
}

// age is a duration that can also be in days: 7d, 12h, 1h30m.
type age time.Duration

func (d *age) String() string {
	if d == nil || *d == 0 {
		return ""
	}
	return time.Duration(*d).String()
}

func (d *age) Set(s string) error {
	days, rest := 0.0, s
	if n, after, ok := strings.Cut(s, "d"); ok {
		v, err := strconv.ParseFloat(n, 64)
		if err != nil {
			return fmt.Errorf("a duration is like 7d, 12h or 30m")
		}
		days, rest = v, after
	}
	v := time.Duration(0)
	if rest != "" {
		var err error
		if v, err = time.ParseDuration(rest); err != nil {
			return fmt.Errorf("a duration is like 7d, 12h or 30m")
		}
	}
	if v += time.Duration(days * 24 * float64(time.Hour)); v <= 0 {
		return fmt.Errorf("a duration is more than nothing")
	}
	*d = age(v)
	return nil
}

// span is a piece of something: 0-99 are its first hundred bytes, 100- all but them and
// -100 the last hundred.
type span struct{ offset, length int64 }

func (p *span) String() string { return "" }

func (p *span) Set(s string) error {
	wrong := fmt.Errorf("a piece is like 0-99, 100- or -100")
	from, to, ok := strings.Cut(s, "-")
	if !ok {
		return wrong
	}
	if from == "" {
		n, err := strconv.ParseInt(to, 10, 64)
		if err != nil || n <= 0 {
			return wrong
		}
		p.offset = -n
		return nil
	}
	first, err := strconv.ParseInt(from, 10, 64)
	if err != nil || first < 0 {
		return wrong
	}
	p.offset, p.length = first, 0
	if to != "" {
		last, err := strconv.ParseInt(to, 10, 64)
		if err != nil || last < first {
			return wrong
		}
		p.length = last - first + 1
	}
	return nil
}
