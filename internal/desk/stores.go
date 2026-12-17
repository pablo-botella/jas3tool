package desk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pablo-botella/jas3tool/profiles"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/transfer"
)

// place is an object of a store, or a folder of it if its key is empty or ends in a
// slash.
type place struct {
	Profile string `json:"profile"`
	Bucket  string `json:"bucket"`
	Key     string `json:"key,omitempty"`
	Version string `json:"version,omitempty"` // one of the object; empty is the last one
}

// String is the address the command line would take.
func (p place) String() string { return "s3://" + p.Profile + "@" + p.Bucket + "/" + p.Key }

func (p place) folder() bool { return p.Key == "" || strings.HasSuffix(p.Key, "/") }

// with is another key of the same bucket.
func (p place) with(key string) place { return place{Profile: p.Profile, Bucket: p.Bucket, Key: key} }

// base is the name of a key, without the folders it is in. The one of a folder keeps its
// slash.
func base(key string) string {
	return key[strings.LastIndexByte(strings.TrimSuffix(key, "/"), '/')+1:]
}

type client struct {
	cfg s3client.Config
	*s3client.Client
}

// credentials reads the file with the profiles, if it is not the same it was. One that is
// not there has none.
func (d *Desk) credentials() (*profiles.File, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	stamp := "none"
	if fi, err := os.Stat(d.opt.Credentials); err == nil {
		stamp = fmt.Sprint(fi.Size(), fi.ModTime().UnixNano())
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if d.file != nil && d.stamp == stamp {
		return d.file, nil
	}
	file := profiles.New(d.opt.Credentials)
	if stamp != "none" {
		var err error
		if file, err = profiles.Load(d.opt.Credentials); err != nil {
			return nil, err
		}
	}
	d.file, d.stamp = file, stamp
	return file, nil
}

// client returns what talks to the store of a profile. It is the same one while the
// profile says the same.
func (d *Desk) client(profile string) (*s3client.Client, error) {
	file, err := d.credentials()
	if err != nil {
		return nil, err
	}
	p, err := file.Find(profile)
	if err != nil {
		return nil, err
	}
	cfg, err := p.Config()
	if err != nil {
		return nil, fmt.Errorf("store %q: %w", profile, err)
	}
	cfg.UserAgent = d.opt.UserAgent
	d.mu.Lock()
	defer d.mu.Unlock()
	if c, ok := d.clients[profile]; ok && c.cfg == cfg {
		return c.Client, nil
	}
	c, err := s3client.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("store %q: %w", profile, err)
	}
	d.clients[profile] = client{cfg, c}
	return c, nil
}

func (d *Desk) object(p place) (transfer.Object, error) {
	c, err := d.client(p.Profile)
	return transfer.Object{Client: c, Bucket: p.Bucket, Key: p.Key, Version: p.Version}, err
}

func (d *Desk) tree(p place) (transfer.Tree, error) {
	c, err := d.client(p.Profile)
	return transfer.Tree{Client: c, Bucket: p.Bucket, Prefix: p.Key}, err
}

// store is a profile, as the page shows it.
type store struct {
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	Public   bool   `json:"public,omitempty"` // it has no keys
	Error    string `json:"error,omitempty"`  // why it cannot be used
}

func (d *Desk) stores() ([]store, error) {
	file, err := d.credentials()
	if err != nil {
		return nil, err
	}
	out := []store{}
	for _, name := range file.Names() {
		p, _ := file.Get(name)
		s := store{Name: name, Endpoint: p.Endpoint}
		if c, err := d.client(name); err != nil {
			s.Error = err.Error()
		} else {
			s.Public = c.Anonymous()
		}
		out = append(out, s)
	}
	return out, nil
}

// bucket is one of a store, as the page shows it.
type bucket struct {
	Name  string `json:"name"`
	Added bool   `json:"added,omitempty"` // by the user, and not because the store says so
	Time  int64  `json:"-"`               // when it was made, in seconds, if it is known
}

// buckets lists the ones a store says there are and the ones the user added, because many
// keys are not allowed to list them. With an error there can be some of the second.
func (d *Desk) buckets(ctx context.Context, profile string) ([]bucket, error) {
	out := []bucket{}
	added, err := d.added()
	if err != nil {
		return nil, err
	}
	var known []s3client.Bucket
	c, err := d.client(profile)
	if err == nil && !c.Anonymous() {
		known, err = c.Buckets(ctx)
	}
	for _, b := range known {
		made := int64(0)
		if !b.Created.IsZero() {
			made = b.Created.Unix()
		}
		out = append(out, bucket{Name: b.Name, Time: made})
	}
	for _, name := range added[profile] {
		if !slices.ContainsFunc(out, func(b bucket) bool { return b.Name == name }) {
			out = append(out, bucket{Name: name, Added: true})
		}
	}
	slices.SortFunc(out, func(a, b bucket) int { return strings.Compare(a.Name, b.Name) })
	return out, err
}

// added are the buckets the user wrote, by profile.
func (d *Desk) added() (map[string][]string, error) {
	out := map[string][]string{}
	return out, d.recall("buckets", &out)
}

type keeping struct {
	state string
	at    time.Time
}

// keepsVersions tells what a bucket does with what is deleted. If it cannot be known, it
// is as if it did nothing.
func (d *Desk) keepsVersions(ctx context.Context, p place) string {
	home := p.with("").String()
	d.mu.Lock()
	k, ok := d.keeps[home]
	d.mu.Unlock()
	if ok && time.Since(k.at) < time.Minute {
		return k.state
	}
	c, err := d.client(p.Profile)
	if err != nil {
		return s3client.VersionsNever
	}
	state, err := c.Versioning(ctx, p.Bucket)
	if ctx.Err() != nil {
		return s3client.VersionsNever
	}
	if err != nil {
		state = s3client.VersionsNever
	}
	d.mu.Lock()
	d.keeps[home] = keeping{state, time.Now()}
	d.mu.Unlock()
	return state
}
