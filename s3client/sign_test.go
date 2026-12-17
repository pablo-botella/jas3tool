package s3client

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The examples of the documentation of the protocol, "Signature Calculations for the
// Authorization Header" and "Authenticating Requests: Using Query Parameters": keys that
// belong to nobody, and the signatures that have to come out.
func exampleClient(t *testing.T) *Client {
	t.Helper()
	c, err := New(Config{
		Endpoint: "https://s3.amazonaws.com", Region: "us-east-1",
		AccessKey: "AKIAIOSFODNN7EXAMPLE", SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }
	return c
}

func TestSignatureExamples(t *testing.T) {
	c := exampleClient(t)
	for _, x := range []struct {
		name, method, key string
		query             url.Values
		header            http.Header
		bodyHash          string
		want              string
	}{
		{"get a piece", "GET", "test.txt", nil, http.Header{"Range": {"bytes=0-9"}}, emptySHA256,
			"f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"},
		{"put", "PUT", "test$file.text", nil, http.Header{"Date": {"Fri, 24 May 2013 00:00:00 GMT"}, "X-Amz-Storage-Class": {"REDUCED_REDUNDANCY"}},
			"44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			"98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd"},
		{"bucket lifecycle", "GET", "", url.Values{"lifecycle": {""}}, nil, emptySHA256,
			"fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"},
		{"list", "GET", "", url.Values{"prefix": {"J"}, "max-keys": {"2"}}, nil, emptySHA256,
			"34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7"},
	} {
		u, err := c.address("examplebucket", x.key)
		if err != nil {
			t.Fatal(err)
		}
		u.RawQuery = canonicalQuery(x.query)
		req := &http.Request{Method: x.method, URL: u, Header: http.Header{}}
		for name, v := range x.header {
			req.Header[name] = v
		}
		// None of these is signed, whatever its value.
		req.Header.Set("User-Agent", "anything")
		req.Header.Set("Accept-Encoding", "identity")
		c.sign(req, x.bodyHash, c.now())
		if _, got, _ := strings.Cut(req.Header.Get("Authorization"), "Signature="); got != x.want {
			t.Errorf("%s: signature %s, want %s", x.name, got, x.want)
		}
	}
}

func TestLinkExample(t *testing.T) {
	link, err := exampleClient(t).Link("examplebucket", "test.txt", 24*time.Hour, LinkOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := "https://examplebucket.s3.amazonaws.com/test.txt?X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request" +
		"&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host" +
		"&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if link != want {
		t.Errorf("got  %s\nwant %s", link, want)
	}
}

func TestLinkRefusals(t *testing.T) {
	c := exampleClient(t)
	public, _ := New(Config{Endpoint: "https://s3.example.com"})
	for name, f := range map[string]func() (string, error){
		"no keys":     func() (string, error) { return public.Link("b", "k", time.Hour, LinkOptions{}) },
		"no object":   func() (string, error) { return c.Link("b", "", time.Hour, LinkOptions{}) },
		"too long":    func() (string, error) { return c.Link("b", "k", MaxExpiry+time.Second, LinkOptions{}) },
		"no time":     func() (string, error) { return c.Link("b", "k", 0, LinkOptions{}) },
		"to delete":   func() (string, error) { return c.Link("b", "k", time.Hour, LinkOptions{Method: "DELETE"}) },
		"no bucket":   func() (string, error) { return c.Link("", "k", time.Hour, LinkOptions{}) },
		"odd bucket":  func() (string, error) { return c.Link("b/../c", "k", time.Hour, LinkOptions{}) },
		"dots bucket": func() (string, error) { return c.Link("..", "k", time.Hour, LinkOptions{}) },
	} {
		if link, err := f(); err == nil {
			t.Errorf("%s: no error, and the link %s", name, link)
		}
	}
}

func TestAddress(t *testing.T) {
	for _, x := range []struct {
		endpoint    string
		pathStyle   bool
		bucket, key string
		want        string
	}{
		{"https://s3.example.com", false, "b", "a/b c", "https://b.s3.example.com/a/b%20c"},
		{"https://s3.example.com", true, "b", "a/b c", "https://s3.example.com/b/a/b%20c"},
		{"https://s3.example.com:443/", true, "b", "", "https://s3.example.com/b/"},
		{"http://s3.example.com:80", false, "b", "", "http://b.s3.example.com/"},
		{"http://s3.example.com:9000", false, "b", "k", "http://b.s3.example.com:9000/k"},
		{"https://example.com/storage/v1/s3/", true, "b", "k", "https://example.com/storage/v1/s3/b/k"},
		{"https://s3.example.com", true, "", "", "https://s3.example.com/"},
		// A key is taken as it is: nothing in it means anything in an address.
		{"https://s3.example.com", true, "b", "/a//b/../c/.", "https://s3.example.com/b//a//b/../c/."},
		{"https://s3.example.com", true, "b", "50%+1&2=3?x#y;z:@$,!*'()", "https://s3.example.com/b/50%25%2B1%262%3D3%3Fx%23y%3Bz%3A%40%24%2C%21%2A%27%28%29"},
		{"https://s3.example.com", true, "b", "a%2Fb", "https://s3.example.com/b/a%252Fb"},
		{"https://s3.example.com", true, "b", "ñandú/日本.txt", "https://s3.example.com/b/%C3%B1and%C3%BA/%E6%97%A5%E6%9C%AC.txt"},
	} {
		c, err := New(Config{Endpoint: x.endpoint, PathStyle: x.pathStyle})
		if err != nil {
			t.Errorf("%s: %v", x.endpoint, err)
			continue
		}
		if got, err := c.URL(x.bucket, x.key); err != nil || got != x.want {
			t.Errorf("%s %s/%s: got %s, %v; want %s", x.endpoint, x.bucket, x.key, got, err, x.want)
		}
	}
}

func TestConfigRefusals(t *testing.T) {
	for name, cfg := range map[string]Config{
		"no endpoint":       {},
		"no scheme":         {Endpoint: "s3.example.com"},
		"another scheme":    {Endpoint: "ftp://s3.example.com"},
		"keys in it":        {Endpoint: "https://me:secret@s3.example.com"},
		"a query":           {Endpoint: "https://s3.example.com?x=1"},
		"one key":           {Endpoint: "https://s3.example.com", Region: "auto", AccessKey: "a"},
		"the other key":     {Endpoint: "https://s3.example.com", Region: "auto", SecretKey: "s"},
		"no region":         {Endpoint: "https://s3.example.com", AccessKey: "a", SecretKey: "s"},
		"a number, by name": {Endpoint: "http://127.0.0.1:9000"},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "me:secret") {
			t.Errorf("%s: the error shows the password: %v", name, err)
		}
	}
}
