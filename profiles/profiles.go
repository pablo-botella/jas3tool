// Package profiles reads and writes a credentials file: a JSON object that gives a
// name to each S3-compatible store and says how to reach it.
//
//	{
//	  "web": {
//	    "endpoint": "https://s3.example.com",
//	    "region": "auto",
//	    "path_style": true,
//	    "access_key_env": "WEB_S3_ACCESS",
//	    "secret_key_env_b64": "WEB_S3_SECRET"
//	  },
//	  "public": { "endpoint": "https://s3.example.com", "path_style": true }
//	}
//
// It is the same file the mskblob command reads, field by field, so one file serves
// both. Buckets are not in it: a profile is a store and who is asking, and the bucket
// goes in the address of each object.
//
// No error of this package shows the value of a key, only the name of the field or of
// the variable it should have come from.
package profiles

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pablo-botella/jas3tool/s3client"
)

// Profile is one entry of the file. Each of the two keys may be given in one of four
// ways: as it is, in base64, or by the name of the environment variable holding it,
// either way. A profile with no keys is for public objects: its requests go unsigned.
type Profile struct {
	Endpoint  string `json:"endpoint"`             // scheme and host; no provider is assumed
	Region    string `json:"region,omitempty"`     // needed with keys: it is part of the signature
	PathStyle bool   `json:"path_style,omitempty"` // endpoint/bucket/key instead of bucket.endpoint/key

	AccessKey       string `json:"access_key,omitempty"`
	AccessKeyB64    string `json:"access_key_b64,omitempty"`
	AccessKeyEnv    string `json:"access_key_env,omitempty"`
	AccessKeyEnvB64 string `json:"access_key_env_b64,omitempty"`

	SecretKey       string `json:"secret_key,omitempty"`
	SecretKeyB64    string `json:"secret_key_b64,omitempty"`
	SecretKeyEnv    string `json:"secret_key_env,omitempty"`
	SecretKeyEnvB64 string `json:"secret_key_env_b64,omitempty"`
}

// Keys returns the key pair the profile gives, however it gives it. Both are empty in
// a profile for public objects; one without the other is an error.
func (p Profile) Keys() (access, secret string, err error) {
	access, err = resolveKey("access_key", p.AccessKey, p.AccessKeyB64, p.AccessKeyEnv, p.AccessKeyEnvB64)
	if err != nil {
		return "", "", err
	}
	secret, err = resolveKey("secret_key", p.SecretKey, p.SecretKeyB64, p.SecretKeyEnv, p.SecretKeyEnvB64)
	if err != nil {
		return "", "", err
	}
	if (access == "") != (secret == "") {
		given, missing := "access_key", "secret_key"
		if access == "" {
			given, missing = missing, given
		}
		return "", "", fmt.Errorf("%s is given but %s is not: both or neither", given, missing)
	}
	return access, secret, nil
}

// Config is what s3client.New needs to reach the store, with the keys resolved.
func (p Profile) Config() (s3client.Config, error) {
	access, secret, err := p.Keys()
	if err != nil {
		return s3client.Config{}, err
	}
	return s3client.Config{
		Endpoint:  p.Endpoint,
		Region:    p.Region,
		PathStyle: p.PathStyle,
		AccessKey: access,
		SecretKey: secret,
	}, nil
}

// resolveKey returns the value of one key from the only one of its four fields that
// may be set, or "" when none is. What it complains about is named, never shown.
func resolveKey(field, plain, b64, env, envB64 string) (string, error) {
	given := 0
	for _, s := range []string{plain, b64, env, envB64} {
		if s != "" {
			given++
		}
	}
	if given > 1 {
		return "", fmt.Errorf("%s is given more than once: use one of %[1]s, %[1]s_b64, %[1]s_env and %[1]s_env_b64", field)
	}
	value, from, encoded := plain, field, false
	switch {
	case b64 != "":
		value, from, encoded = b64, field+"_b64", true
	case env != "" || envB64 != "":
		name := env + envB64 // only one is set
		value, from, encoded = strings.TrimSpace(os.Getenv(name)), "environment variable "+name, envB64 != ""
		if value == "" { // not to be taken for a profile without keys
			return "", fmt.Errorf("%s: %s is not set", field, from)
		}
	}
	if !encoded {
		return value, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return "", fmt.Errorf("%s: %s is not valid base64", field, from)
	}
	// The newline `echo key | base64` encodes along is not part of the key.
	if value = strings.TrimRight(string(raw), "\r\n"); value == "" {
		return "", fmt.Errorf("%s: %s is empty once decoded", field, from)
	}
	return value, nil
}

// DefaultPath is where the credentials file of a user is when nobody says otherwise:
// credentials.json, in the folder jas3tool of their configuration.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "jas3tool", "credentials.json"), nil
}

// File is a credentials file in memory. Its profiles keep the order they have on disk.
type File struct {
	path     string
	names    []string
	profiles map[string]Profile
}

// New returns a file with no profiles that Save will write at path.
func New(path string) *File {
	return &File{path: path, profiles: map[string]Profile{}}
}

// Load reads a credentials file.
func Load(path string) (*File, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read the credentials file: %w", err)
	}
	f, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("credentials file %q: %w", path, err)
	}
	f.path = path
	return f, nil
}

// Parse reads the content of a credentials file. A field it does not know is an error,
// because a misspelt key would otherwise read as no key at all. So is a name given
// twice: Save would lose one of the two.
func Parse(raw []byte) (*File, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")) // some editors start files with it
	f := New("")
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	fail := func(err error) (*File, error) { return nil, explain(raw, dec.InputOffset(), err) }

	open, err := dec.Token()
	if err != nil {
		return fail(err)
	}
	if open != json.Delim('{') {
		return fail(errors.New("it has to be a JSON object of profiles by name"))
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return fail(err)
		}
		name := t.(string) // inside an object the decoder gives nothing else here
		if _, twice := f.profiles[name]; twice {
			return fail(fmt.Errorf("profile %q is there twice", name))
		}
		var p Profile
		if err := dec.Decode(&p); err != nil {
			return fail(fmt.Errorf("profile %q: %w", name, err))
		}
		f.Set(name, p)
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return fail(err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fail(errors.New("there is something after the end of the profiles"))
	}
	return f, nil
}

// explain says on which line something is wrong, and takes out of an error of the
// decoder what could be the value of a key.
func explain(raw []byte, offset int64, err error) error {
	var syntax *json.SyntaxError
	var kind *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax) && strings.Contains(syntax.Error(), "unexpected end"):
		return errors.New("it ends before the profiles do")
	case errors.As(err, &syntax):
		offset = syntax.Offset
	case errors.As(err, &kind):
		want := "text"
		if kind.Field == "path_style" {
			want = "true or false"
		}
		if kind.Field == "" {
			return fmt.Errorf("line %d: a profile has to be a JSON object", line(raw, offset))
		}
		return fmt.Errorf("line %d: %q has to be %s", line(raw, offset), kind.Field, want)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return errors.New("it ends before the profiles do")
	}
	return fmt.Errorf("line %d: %w", line(raw, offset), err)
}

func line(raw []byte, offset int64) int {
	return 1 + bytes.Count(raw[:min(max(offset, 0), int64(len(raw)))], []byte("\n"))
}

// Path is where the file was read from, or will be written to.
func (f *File) Path() string { return f.path }

// Names returns the names of the profiles, in the order of the file.
func (f *File) Names() []string { return slices.Clone(f.names) }

// Get returns a profile by name.
func (f *File) Get(name string) (Profile, bool) {
	p, ok := f.profiles[name]
	return p, ok
}

// Find is Get for whoever cannot go on without the profile: the error lists the ones
// there are.
func (f *File) Find(name string) (Profile, error) {
	p, ok := f.profiles[name]
	if !ok {
		have := "it has none"
		if len(f.names) > 0 {
			have = "it has " + strings.Join(f.names, ", ")
		}
		return p, fmt.Errorf("credentials file %q has no profile %q: %s", f.path, name, have)
	}
	return p, nil
}

// Set adds a profile, at the end, or replaces the one of that name where it is.
func (f *File) Set(name string, p Profile) {
	if _, ok := f.profiles[name]; !ok {
		f.names = append(f.names, name)
	}
	f.profiles[name] = p
}

// Remove takes a profile out. It does nothing if there is none of that name.
func (f *File) Remove(name string) {
	if i := slices.Index(f.names, name); i >= 0 {
		f.names = slices.Delete(f.names, i, i+1)
		delete(f.profiles, name)
	}
}

// Bytes returns the file as Save writes it.
func (f *File) Bytes() ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, name := range f.names {
		if i > 0 {
			out.WriteByte(',')
		}
		for j, v := range []any{name, f.profiles[name]} {
			if j > 0 {
				out.WriteByte(':')
			}
			enc := json.NewEncoder(&out)
			enc.SetEscapeHTML(false) // "&" in a key is "&", not a code for it
			if err := enc.Encode(v); err != nil {
				return nil, err
			}
		}
	}
	out.WriteByte('}')
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, out.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	pretty.WriteByte('\n')
	return pretty.Bytes(), nil
}

// Save writes the file where it was read from, whole or not at all: whoever reads it
// meanwhile sees the old one or the new one. Only its owner may read a new file.
func (f *File) Save() error {
	raw, err := f.Bytes()
	if err != nil {
		return err
	}
	if f.path == "" {
		return errors.New("the credentials file has no path to be written to")
	}
	path := f.path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // replace the file, not the link to it
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".credentials-*") // created 0600
	if err != nil {
		return fmt.Errorf("cannot write the credentials file: %w", err)
	}
	defer os.Remove(tmp.Name()) // fails, rightly, once it has been renamed
	_, err = tmp.Write(raw)
	err = errors.Join(err, tmp.Chmod(mode), tmp.Sync(), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("cannot write the credentials file: %w", err)
	}
	return nil
}
