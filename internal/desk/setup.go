package desk

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pablo-botella/jas3tool/internal/hint"
	"github.com/pablo-botella/jas3tool/profiles"
	"github.com/pablo-botella/jas3tool/s3client"
)

// The ways a credentials file has to give a key.
const (
	keyHere    = "Written in the file"
	keyHereB64 = "Written in the file, in base64"
	keyEnv     = "In an environment variable"
	keyEnvB64  = "In an environment variable, in base64"
)

var keyWays = []string{keyHere, keyHereB64, keyEnv, keyEnvB64}

// wayOf reads how a profile gives one of its keys.
func wayOf(here, hereB64, env, envB64 string) (way, value string) {
	switch {
	case hereB64 != "":
		return keyHereB64, hereB64
	case env != "":
		return keyEnv, env
	case envB64 != "":
		return keyEnvB64, envB64
	}
	return keyHere, here
}

func setWay(way, value string, here, hereB64, env, envB64 *string) {
	*here, *hereB64, *env, *envB64 = "", "", "", ""
	switch way {
	case keyHereB64:
		*hereB64 = value
	case keyEnv:
		*env = value
	case keyEnvB64:
		*envB64 = value
	default:
		*here = value
	}
}

// The ways to ask for a bucket.
const (
	bucketInPath = "In the path: s3.example.com/bucket"
	bucketInHost = "In the host: bucket.s3.example.com"
)

func (d *Desk) addStore(ctx context.Context, r request) (result, error) {
	return d.storeForm(ctx, r.ask, "", profiles.Profile{PathStyle: true})
}

func (d *Desk) editStore(ctx context.Context, r request) (result, error) {
	file, err := d.credentials()
	if err != nil {
		return result{}, err
	}
	p, err := file.Find(r.At.Profile)
	if err != nil {
		return result{}, err
	}
	return d.storeForm(ctx, r.ask, r.At.Profile, p)
}

// storeForm asks for what there is to know of a store, until it is right, and writes it in
// the credentials file.
func (d *Desk) storeForm(ctx context.Context, ask Dialogs, old string, p profiles.Profile) (result, error) {
	name := old
	title, said := "Add a store", "A store is an address and who asks: the same one can be here twice, with other keys."
	if old != "" {
		title, said = "Edit "+old, "This is in "+d.opt.Credentials
	}
	style := bucketInHost
	if p.PathStyle {
		style = bucketInPath
	}
	accessWay, access := wayOf(p.AccessKey, p.AccessKeyB64, p.AccessKeyEnv, p.AccessKeyEnvB64)
	secretWay, hidden := wayOf(p.SecretKey, p.SecretKeyB64, p.SecretKeyEnv, p.SecretKeyEnvB64)
	check := true
	for {
		if !ask.Form(title, "Save",
			note(said),
			input("Name", &name),
			input("Endpoint", &p.Endpoint),
			input("Region", &p.Region),
			input("Buckets go", &style, bucketInPath, bucketInHost),
			input("Access key is", &accessWay, keyWays...),
			input("Access key, or variable", &access),
			input("Secret key is", &secretWay, keyWays...),
			secret("Secret key, or variable", &hidden),
			note("With no keys, only what is public can be seen."),
			input("Try it before saving", &check)) {
			return result{}, nil
		}
		for _, s := range []*string{&name, &p.Endpoint, &p.Region, &access, &hidden} {
			*s = strings.TrimSpace(*s)
		}
		p.PathStyle = style == bucketInPath
		setWay(accessWay, access, &p.AccessKey, &p.AccessKeyB64, &p.AccessKeyEnv, &p.AccessKeyEnvB64)
		setWay(secretWay, hidden, &p.SecretKey, &p.SecretKeyB64, &p.SecretKeyEnv, &p.SecretKeyEnvB64)
		err := d.saveStore(ctx, old, name, p, check)
		if err == nil {
			return result{Done: true, Name: name}, nil
		}
		said = sentence(err)
	}
}

// sentence is an error as a form says it, after what to look at because of it.
func sentence(err error) string {
	s := err.Error()
	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:] + "."
	if h := hint.Of(err); h != "" {
		s = h + " " + s
	}
	return s
}

func (d *Desk) saveStore(ctx context.Context, old, name string, p profiles.Profile, check bool) error {
	switch {
	case name == "":
		return errors.New("it has to have a name")
	case strings.ContainsAny(name, "/@"):
		return errors.New("the name cannot have / or @, because it goes in addresses: s3://name@bucket/key")
	}
	if p.Endpoint != "" && !strings.Contains(p.Endpoint, "://") {
		p.Endpoint = "https://" + p.Endpoint
	}
	cfg, err := p.Config()
	if err != nil {
		return err
	}
	cfg.UserAgent = d.opt.UserAgent
	c, err := s3client.New(cfg)
	if err != nil {
		return err
	}
	if check && !c.Anonymous() {
		if err := try(ctx, c); err != nil {
			return fmt.Errorf("the store does not answer well: %w", err)
		}
	}
	return d.changeCredentials(func(f *profiles.File) error {
		if _, there := f.Get(name); there && name != old {
			return fmt.Errorf("there is already a store called %s", name)
		}
		if old != "" && old != name {
			f.Remove(old)
		}
		f.Set(name, p)
		return nil
	})
}

// changeCredentials changes the credentials file. It is read again, because somebody else
// can have written in it.
func (d *Desk) changeCredentials(change func(*profiles.File) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	file, err := profiles.Load(d.opt.Credentials)
	if errors.Is(err, fs.ErrNotExist) {
		file, err = profiles.New(d.opt.Credentials), nil
	}
	if err != nil {
		return err
	}
	if err := change(file); err != nil {
		return err
	}
	d.file = nil // what was read of it is no longer good
	return file.Save()
}

// try asks the store something that anybody with good keys can ask.
func try(ctx context.Context, c *s3client.Client) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err := c.Buckets(ctx)
	var answer *s3client.Error
	if errors.As(err, &answer) && answer.Code == "AccessDenied" {
		return nil // the keys are good, although they are not for this
	}
	return err
}

func (d *Desk) removeStore(ctx context.Context, r request) (result, error) {
	file, err := d.credentials()
	if err != nil {
		return result{}, err
	}
	name := r.At.Profile
	if _, err := file.Find(name); err != nil {
		return result{}, err
	}
	if !r.ask.Form("Remove "+name, "Remove", note(fmt.Sprintf("Remove the store %s from %s?\n\nIts keys are taken out of the file. What there is in the store stays as it is.", name, d.opt.Credentials))) {
		return result{}, nil
	}
	return result{Done: true}, d.changeCredentials(func(f *profiles.File) error { f.Remove(name); return nil })
}

func (d *Desk) addBucket(ctx context.Context, r request) (result, error) {
	file, err := d.credentials()
	if err != nil {
		return result{}, err
	}
	if _, err := file.Find(r.At.Profile); err != nil {
		return result{}, err
	}
	name := ""
	said := "A bucket that is there already, for when the keys cannot list them. It makes none."
	for {
		if !r.ask.Form("Add a bucket to "+r.At.Profile, "Add", note(said), input("Name", &name)) {
			return result{}, nil
		}
		name = strings.TrimSpace(name)
		if s3client.ValidBucket(name) {
			break
		}
		said = "That is not the name of a bucket."
	}
	added, err := d.added()
	if err != nil {
		return result{}, err
	}
	if !slices.Contains(added[r.At.Profile], name) {
		added[r.At.Profile] = append(added[r.At.Profile], name)
	}
	return result{Done: true, Name: name}, d.remember("buckets", added)
}

func (d *Desk) removeBucket(_ context.Context, r request) (result, error) {
	added, err := d.added()
	if err != nil {
		return result{}, err
	}
	added[r.At.Profile] = slices.DeleteFunc(added[r.At.Profile], func(name string) bool { return name == r.At.Bucket })
	return result{Done: true}, d.remember("buckets", added)
}

func (d *Desk) changeSettings(_ context.Context, r request) (result, error) {
	d.mu.Lock()
	s := d.settings
	d.mu.Unlock()
	for said := ""; ; {
		fields := []Field{
			input("Files at once, in each queue", &s.Files),
			input("Requests at once, among all", &s.Streams),
			input("Size of the parts, in MiB", &s.PartMiB),
			input("Limit, in MiB a second", &s.Limit),
			note("A limit of 0 is as fast as it can go. What is being moved now ends as it began."),
		}
		if said != "" {
			fields = append([]Field{note(said)}, fields...)
		}
		if !r.ask.Form("Settings", "Save", fields...) {
			return result{}, nil
		}
		err := s.check()
		if err == nil {
			m, merr := s.mover()
			if err = merr; err == nil {
				d.mover.Store(m)
				break
			}
		}
		said = sentence(err)
	}
	d.mu.Lock()
	d.settings = s
	d.mu.Unlock()
	for _, l := range d.lines {
		l.Workers(s.Files)
	}
	return result{Done: true}, d.remember("settings", s)
}

func (s Settings) check() error {
	for _, n := range []struct {
		value, least, most int
		what               string
	}{{s.Files, 1, 64, "the files at once"}, {s.Streams, 1, 256, "the requests at once"}, {s.PartMiB, 5, 5120, "the parts"}} {
		if n.value < n.least || n.value > n.most {
			return fmt.Errorf("%s have to be between %d and %d", n.what, n.least, n.most)
		}
	}
	if !(s.Limit >= 0) {
		return errors.New("the limit cannot be negative")
	}
	return nil
}
