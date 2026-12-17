package hint

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/s3test"
)

func TestOf(t *testing.T) {
	srv := s3test.New("b")
	defer srv.Close()
	plain, secure := httptest.NewServer(http.NotFoundHandler()), httptest.NewTLSServer(http.NotFoundHandler())
	defer plain.Close()
	defer secure.Close()
	nobody, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := nobody.Addr().String()
	nobody.Close()

	good := s3client.Config{Endpoint: srv.URL, Region: srv.Region, PathStyle: true, AccessKey: srv.AccessKey, SecretKey: srv.SecretKey, Attempts: 1}
	for name, c := range map[string]struct {
		change func(*s3client.Config)
		bucket string
		want   string
	}{
		"secret":    {func(c *s3client.Config) { c.SecretKey = "x" }, "b", "secret key does not go"},
		"access":    {func(c *s3client.Config) { c.AccessKey = "x" }, "b", "does not know the access key"},
		"anonymous": {func(c *s3client.Config) { c.AccessKey, c.SecretKey = "", "" }, "b", "does not let"},
		"bucket":    {func(c *s3client.Config) {}, "nope", "no bucket with that name"},
		"refused":   {func(c *s3client.Config) { c.Endpoint = "http://" + free }, "b", "Nobody answers there"},
		"plain":     {func(c *s3client.Config) { c.Endpoint = strings.Replace(plain.URL, "http:", "https:", 1) }, "b", "does not speak https"},
		"secure":    {func(c *s3client.Config) { c.Endpoint = secure.URL }, "b", "does not prove"},
	} {
		cfg := good
		c.change(&cfg)
		client, err := s3client.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.List(t.Context(), c.bucket, s3client.ListOptions{})
		if got := Of(fmt.Errorf("x: %w", err)); err == nil || !strings.Contains(got, c.want) {
			t.Errorf("%s: %v: %q", name, err, got)
		}
	}

	late, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
	defer cancel()
	<-late.Done()
	for _, c := range []struct {
		err  error
		want string
	}{
		{&net.DNSError{Name: "s3.example.com", IsNotFound: true}, "no server called s3.example.com"},
		{&net.DNSError{Name: "s3.example.com"}, "cannot be looked up"},
		{&net.OpError{Op: "dial", Err: late.Err()}, "in time"},
		{s3client.ErrStalled, "in time"},
		{&s3client.Error{Status: 503}, "fewer requests"},
		{&s3client.Error{Status: 403}, "does not let"},
		{&s3client.Error{Status: 301}, "somewhere else"},
		{&s3client.Error{Status: 501}, "does not know how"},
		{&s3client.Error{Status: 507}, "no more room"},
		{&s3client.Error{Status: 404, Code: "NoSuchKey"}, ""},
		{errors.New("x"), ""},
	} {
		if got := Of(c.err); c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%v: %q", c.err, got)
		}
	}
}
