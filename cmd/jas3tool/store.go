package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/profiles"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/transfer"
)

// address is where something is in a store: s3://bucket/key, or s3://profile@bucket/key
// when it is not the profile of everything else.
type address struct {
	profile, bucket, key string
	version              string // not part of what is written: see withVersion
}

const scheme = "s3://"

func isAddress(s string) bool {
	return len(s) >= len(scheme) && strings.EqualFold(s[:len(scheme)], scheme)
}

// parseAddress reads an address. The key is all there is after the first slash, as it
// is: nothing in it means anything else.
func parseAddress(s string) (address, error) {
	if !isAddress(s) {
		return address{}, usagef("%q is not the address of an object, which is like s3://bucket/key", s)
	}
	var d address
	if i := strings.LastIndexByte(s, 0); i >= 0 {
		s, d.version = s[:i], s[i+1:]
	}
	place, key, _ := strings.Cut(s[len(scheme):], "/")
	d.key = key
	if i := strings.LastIndexByte(place, '@'); i >= 0 {
		d.profile, place = place[:i], place[i+1:]
		if d.profile == "" {
			return d, usagef("there is no profile before the @ in %q", s)
		}
	}
	d.bucket = place
	if d.bucket == "" && d.key != "" || d.bucket != "" && !s3client.ValidBucket(d.bucket) {
		return d, usagef("%q is not the name of a bucket, in %q", d.bucket, s)
	}
	return d, nil
}

func (d address) String() string {
	s := scheme
	if d.profile != "" {
		s += d.profile + "@"
	}
	if s += d.bucket; d.bucket != "" {
		s += "/" + d.key
	}
	return s
}

// withVersion makes an argument be about one of the versions of an object. No argument
// of a program can have a NUL in it, and where they can, in JSON, it always goes.
func withVersion(arg, version string) string { return arg + "\x00" + version }

// name is the address, and which version it is about, for people.
func (d address) name() string { return text.Visible(d.String()) + versionName(d.version) }

func versionName(version string) string {
	if version == "" {
		return ""
	}
	return "  (version " + text.Visible(version) + ")"
}

// with is the address of another key in the same place.
func (d address) with(key string) address {
	d.key, d.version = key, ""
	return d
}

// folder is the address of all that is under a name, which then ends in a slash.
func (d address) folder() address {
	if d.key != "" && !strings.HasSuffix(d.key, "/") {
		d.key += "/"
	}
	return d
}

// base is the last element of a key.
func base(key string) string { return key[strings.LastIndexByte(key, '/')+1:] }

// place reads an address that has to be of a bucket, or of something in it: a folder or
// what begins like it.
func place(s string) (address, error) {
	d, err := parseAddress(s)
	switch {
	case err != nil:
		return d, err
	case d.bucket == "":
		return d, usagef("%v has no bucket", d)
	case d.version != "":
		return d, usagef("%s is a version of an object, and not a folder", d.name())
	}
	return d, nil
}

// one reads an address that has to be of an object.
func (a *app) one(s string) (address, transfer.Object, error) {
	d, err := parseAddress(s)
	if err != nil {
		return d, transfer.Object{}, err
	}
	if d.bucket == "" || d.key == "" {
		return d, transfer.Object{}, usagef("%v is not the address of an object", d)
	}
	o, err := a.object(d)
	return d, o, err
}

func (a *app) object(d address) (transfer.Object, error) {
	c, err := a.client(d.profile)
	return transfer.Object{Client: c, Bucket: d.bucket, Key: d.key, Version: d.version}, err
}

func (a *app) tree(d address) (transfer.Tree, error) {
	c, err := a.client(d.profile)
	return transfer.Tree{Client: c, Bucket: d.bucket, Prefix: d.key}, err
}

// client returns the client of a profile, always the same one. An empty name is the one
// that is used when nothing is said.
func (a *app) client(name string) (*s3client.Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.clients[name]; ok {
		return c, nil
	}
	cfg, err := a.config(name)
	if err != nil {
		return nil, err
	}
	cfg.UserAgent = "jas3tool/" + strings.TrimPrefix(MkskillSpec.Version, "v")
	if a.opt.verbose {
		cfg.HTTPClient = &http.Client{Transport: &told{s3client.NewTransport(), a.out}}
	}
	c, err := s3client.New(cfg)
	if err != nil {
		if name != "" {
			err = fmt.Errorf("profile %q: %w", name, err)
		}
		return nil, err
	}
	a.clients[name] = c
	return c, nil
}

// The environment can have all that a profile has, for where there are no files.
const (
	envCredentials = "JAS3TOOL_CREDENTIALS"
	envProfile     = "JAS3TOOL_PROFILE"
	envEndpoint    = "JAS3TOOL_S3_ENDPOINT"
	envRegion      = "JAS3TOOL_S3_REGION"
	envPathStyle   = "JAS3TOOL_S3_PATH_STYLE"
	envAccessKey   = "JAS3TOOL_S3_ACCESS_KEY"
	envSecretKey   = "JAS3TOOL_S3_SECRET_KEY"
	envToken       = "JAS3TOOL_S3_SESSION_TOKEN"
)

// config finds what a profile says.
func (a *app) config(name string) (s3client.Config, error) {
	name = cmp.Or(name, a.opt.profile, os.Getenv(envProfile))
	if name == "" && a.opt.credentials == "" && os.Getenv(envEndpoint) != "" {
		style, err := strconv.ParseBool(cmp.Or(os.Getenv(envPathStyle), "false"))
		if err != nil {
			return s3client.Config{}, fmt.Errorf("%s has to be true or false", envPathStyle)
		}
		return s3client.Config{
			Endpoint: os.Getenv(envEndpoint), Region: os.Getenv(envRegion), PathStyle: style,
			AccessKey: os.Getenv(envAccessKey), SecretKey: os.Getenv(envSecretKey), SessionToken: os.Getenv(envToken),
		}, nil
	}
	f, err := a.credentials()
	if err != nil {
		return s3client.Config{}, err
	}
	if names := f.Names(); name == "" {
		if len(names) != 1 {
			have := "there are none"
			if len(names) > 1 {
				have = "there are " + strings.Join(names, ", ")
			}
			return s3client.Config{}, usagef("which profile? In %s %s. Say it with -profile, with %s or in the address, s3://profile@bucket/key", f.Path(), have, envProfile)
		}
		name = names[0]
	}
	p, err := f.Find(name)
	if err != nil {
		return s3client.Config{}, err
	}
	cfg, err := p.Config()
	if err != nil {
		return cfg, fmt.Errorf("profile %q: %w", name, err)
	}
	return cfg, nil
}

// credentials reads the credentials file, the first time.
func (a *app) credentials() (*profiles.File, error) {
	if a.file != nil {
		return a.file, nil
	}
	path := cmp.Or(a.opt.credentials, os.Getenv(envCredentials))
	if path == "" {
		var err error
		if path, err = profiles.DefaultPath(); err != nil {
			return nil, err
		}
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("there is no credentials file at %s: see jas3tool help credentials", path)
		}
	}
	var err error
	a.file, err = profiles.Load(path)
	return a.file, err
}

// told says every request that goes through it.
type told struct {
	next http.RoundTripper
	to   *printer
}

func (t *told) RoundTrip(r *http.Request) (*http.Response, error) {
	start := time.Now()
	resp, err := t.next.RoundTrip(r)
	result := ""
	if err != nil {
		result = err.Error()
	} else {
		result = resp.Status
	}
	piece := ""
	if v := r.Header.Get("Range"); v != "" {
		piece = " " + v
	}
	t.to.note("%s %s%s: %s, %v", r.Method, r.URL, piece, result, time.Since(start).Round(time.Millisecond))
	return resp, err
}

// moreArguments adds the arguments that come in a file, before the last one if that is
// where the others go. Each line is one, as it is, or a JSON object that has it as its
// address, like the ones ls writes.
func (a *app) moreArguments(args []string, cmd *command) ([]string, error) {
	var last []string
	if n := len(args) - 1; n >= 0 && cmd.place != nil && cmd.place(args[n]) {
		args, last = args[:n:n], args[n:]
	}
	if a.opt.version != "" {
		if len(args) != 1 || a.opt.from != "" || a.opt.recursive {
			return nil, usagef("-version is for one object")
		}
		args = []string{withVersion(args[0], a.opt.version)}
	}
	if a.opt.from == "" {
		return append(args, last...), nil
	}
	in := a.in
	if a.opt.from != "-" {
		f, err := os.Open(a.opt.from)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in = f
	}
	var more []string
	lines := bufio.NewReader(in)
	for n := 1; ; n++ {
		line, err := lines.ReadString('\n')
		if err != nil && err != io.EOF {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if n == 1 {
			line = strings.TrimPrefix(line, "\ufeff")
		}
		if strings.HasPrefix(line, "{") && !cmd.files {
			var r struct {
				Type, Address string
				Version       string `json:"version_id"`
			}
			if jerr := json.Unmarshal([]byte(line), &r); jerr != nil || r.Address == "" {
				return nil, fmt.Errorf("line %d of %s is not an address, nor a JSON object that has one", n, a.opt.from)
			}
			if r.Type != "version" { // stat says the version of what there is now, and is not about it
				r.Version = ""
			}
			line = withVersion(r.Address, r.Version)
		}
		if line != "" {
			more = append(more, line)
		}
		if err == io.EOF {
			break
		}
	}
	if len(more) == 0 {
		return nil, fmt.Errorf("there is nothing in %s", a.opt.from)
	}
	return slices.Concat(args, more, last), nil
}
