package profiles

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const sample = `{
  "web": {
    "endpoint": "https://s3.example.com",
    "region": "auto",
    "path_style": true,
    "access_key_env": "TEST_WEB_ACCESS",
    "secret_key_env_b64": "TEST_WEB_SECRET"
  },
  "main": {
    "endpoint": "https://storage.example.com",
    "region": "region-1",
    "access_key": "AK&<>",
    "secret_key_b64": "c2VjcmV0"
  },
  "public": { "endpoint": "https://s3.example.com" }
}
`

func TestKeys(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	t.Setenv("TEST_ACCESS", " access-from-env ")
	t.Setenv("TEST_SECRET", b64([]byte("secret-from-env\n")))
	t.Setenv("TEST_EMPTY", "  ")
	for name, x := range map[string]struct {
		p              Profile
		access, secret string
		err            string // what the error has to say; empty is no error
	}{
		"plain":        {p: Profile{AccessKey: "a", SecretKey: "s"}, access: "a", secret: "s"},
		"in base64":    {p: Profile{AccessKeyB64: b64([]byte("a")), SecretKeyB64: b64([]byte("s+/=\r\n"))}, access: "a", secret: "s+/="},
		"from the env": {p: Profile{AccessKeyEnv: "TEST_ACCESS", SecretKeyEnvB64: "TEST_SECRET"}, access: "access-from-env", secret: "secret-from-env"},
		"none":         {},
		"only one":     {p: Profile{AccessKey: "a"}, err: "access_key is given but secret_key is not"},
		"only other":   {p: Profile{SecretKey: "hush"}, err: "secret_key is given but access_key is not"},
		"twice":        {p: Profile{AccessKey: "a", AccessKeyEnv: "TEST_ACCESS", SecretKey: "s"}, err: "access_key is given more than once"},
		"not set":      {p: Profile{AccessKeyEnv: "TEST_NOT_SET_AT_ALL", SecretKey: "hush"}, err: "environment variable TEST_NOT_SET_AT_ALL is not set"},
		"set to blank": {p: Profile{AccessKey: "a", SecretKeyEnv: "TEST_EMPTY"}, err: "environment variable TEST_EMPTY is not set"},
		"not base64":   {p: Profile{AccessKey: "a", SecretKeyB64: "hush!"}, err: "secret_key: secret_key_b64 is not valid base64"},
		"env, neither": {p: Profile{AccessKey: "a", SecretKeyEnvB64: "TEST_ACCESS"}, err: "environment variable TEST_ACCESS is not valid base64"},
		"base64 of nothing": {p: Profile{AccessKey: "a", SecretKeyB64: b64([]byte("\n"))},
			err: "secret_key_b64 is empty once decoded"},
	} {
		access, secret, err := x.p.Keys()
		if x.err == "" && (err != nil || access != x.access || secret != x.secret) {
			t.Errorf("%s: %q, %q, %v", name, access, secret, err)
		}
		if x.err != "" && (err == nil || !strings.Contains(err.Error(), x.err)) {
			t.Errorf("%s: the error is %v, and should say %q", name, err, x.err)
		}
		if err != nil && (strings.Contains(err.Error(), "hush") || strings.Contains(err.Error(), "from-env")) {
			t.Errorf("%s: the error shows a key: %v", name, err)
		}
	}
}

func TestParse(t *testing.T) {
	t.Setenv("TEST_WEB_ACCESS", "ak")
	t.Setenv("TEST_WEB_SECRET", "c2s=")
	for _, raw := range []string{sample, "\ufeff" + sample, strings.ReplaceAll(sample, "\n", "\r\n")} {
		f, err := Parse([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if got := f.Names(); !slices.Equal(got, []string{"web", "main", "public"}) {
			t.Errorf("%q: not in the order of the file", got)
		}
		p, err := f.Find("web")
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := p.Config()
		if err != nil || cfg.Endpoint != "https://s3.example.com" || cfg.Region != "auto" || !cfg.PathStyle || cfg.AccessKey != "ak" || cfg.SecretKey != "sk" {
			t.Errorf("%+v, %v", cfg, err)
		}
		p, _ = f.Find("public")
		if cfg, err := p.Config(); err != nil || cfg.AccessKey != "" || cfg.PathStyle {
			t.Errorf("%+v, %v", cfg, err)
		}
		if _, err := f.Find("nope"); err == nil || !strings.Contains(err.Error(), "web, main, public") {
			t.Errorf("%v", err)
		}
	}
	if f, err := Parse([]byte("{}")); err != nil || len(f.Names()) != 0 {
		t.Errorf("an empty one: %v", err)
	}
}

func TestParseRefusals(t *testing.T) {
	for name, x := range map[string]struct{ raw, want string }{
		"nothing":          {"", "ends before"},
		"half":             {`{"a": {"endpoint": "https`, "ends before"},
		"no end":           {`{"a": {}`, "ends before"},
		"a list":           {`[]`, "JSON object"},
		"not JSON":         {"{\n\n  a: 1}", "line 3"},
		"misspelt":         {"{\"a\": {\n\"endpoint\": \"e\",\n\"acces_key\": \"hush\"}}", "acces_key"},
		"a number for key": {"{\"a\": {\n\"secret_key\": 123456}}", `line 2: "secret_key" has to be text`},
		"a text for bool":  {`{"a": {"path_style": "hush"}}`, `"path_style" has to be true or false`},
		"not a profile":    {`{"a": "hush"}`, "JSON object"},
		"twice":            {"{\"a\": {},\n\"a\": {}}", `line 2: profile "a" is there twice`},
		"something after":  {"{}\n{}", "after the end"},
		"comma at the end": {"{\"a\": {},}", "line 1"},
	} {
		_, err := Parse([]byte(x.raw))
		if err == nil || !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: the error is %v, and should say %q", name, err, x.want)
		} else if strings.Contains(err.Error(), "hush") || strings.Contains(err.Error(), "123456") {
			t.Errorf("%s: the error shows a value: %v", name, err)
		}
	}
}

func TestSave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new folder", "credentials.json")
	f := New(path)
	f.Set("b", Profile{Endpoint: "https://s3.example.com", AccessKey: "AK&<>", SecretKeyB64: "c2VjcmV0"})
	f.Set("a", Profile{Endpoint: "https://s3.example.com", PathStyle: true})
	f.Set("c", Profile{Endpoint: "https://c.example.com"})
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("others may read it: %v, %v", fi.Mode(), err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), `"access_key": "AK&<>"`) || strings.Contains(string(raw), "region") {
		t.Errorf("%s, %v", raw, err)
	}

	f, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Path() != path || !slices.Equal(f.Names(), []string{"b", "a", "c"}) {
		t.Errorf("%s, %q", f.Path(), f.Names())
	}
	f.Set("b", Profile{Endpoint: "https://b.example.com"}) // stays where it was
	f.Remove("a")
	f.Remove("never was there")
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	if f, err = Load(path); err != nil || !slices.Equal(f.Names(), []string{"b", "c"}) {
		t.Errorf("%v", err)
	}
	if p, _ := f.Get("b"); p.Endpoint != "https://b.example.com" || p.AccessKey != "" {
		t.Errorf("%+v", p)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".credentials-*"))
	if len(left) > 0 {
		t.Errorf("left behind: %q", left)
	}

	if err := New("").Save(); err == nil {
		t.Error("saved nowhere")
	}
	if _, err := Load(filepath.Join(t.TempDir(), "nope.json")); err == nil || !strings.Contains(err.Error(), "nope.json") {
		t.Errorf("%v", err)
	}
}

// What was read and is written again says the same.
func TestRoundTrip(t *testing.T) {
	f, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	once, err := f.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	g, err := Parse(once)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range f.Names() {
		a, _ := f.Get(name)
		if b, ok := g.Get(name); !ok || a != b {
			t.Errorf("%s: %+v, %+v", name, a, b)
		}
	}
	if twice, _ := g.Bytes(); string(twice) != string(once) {
		t.Errorf("%s\n%s", once, twice)
	}
}

// A file that is a link goes on being one.
func TestSaveThroughLink(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real.json"), filepath.Join(dir, "link.json")
	if err := os.WriteFile(real, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("no links here: %v", err)
	}
	f, err := Load(link)
	if err != nil {
		t.Fatal(err)
	}
	f.Set("a", Profile{Endpoint: "https://s3.example.com"})
	if err := f.Save(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the link is gone")
	}
	if g, err := Load(real); err != nil || len(g.Names()) != 1 {
		t.Errorf("%v", err)
	}
}
