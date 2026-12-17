package s3client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Stores are behind servers that would rather speak HTTP/2, and this client does not.
func TestAgainstHTTP2(t *testing.T) {
	var proto string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto = r.Proto
		io.Copy(io.Discard, r.Body)
		w.Header().Set("ETag", `"x"`)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	transport := NewTransport()
	transport.TLSClientConfig.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	c, err := New(Config{Endpoint: srv.URL, PathStyle: true, HTTPClient: &http.Client{Transport: transport}, Attempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.HeadBucket(t.Context(), "b"); err != nil {
		t.Error(err)
	}
	data := strings.Repeat("x", 3<<20) // enough to be announced with Expect
	if _, err := c.Put(t.Context(), "b", "k", strings.NewReader(data), int64(len(data)), PutOptions{}); err != nil {
		t.Error(err)
	}
	if proto != "HTTP/1.1" {
		t.Errorf("it spoke %s", proto)
	}
}

// Whoever makes programs with this package may have used package http before: what that
// leaves behind must not matter.
func TestAfterDefaultTransportWasUsed(t *testing.T) {
	http.DefaultTransport.(*http.Transport).Clone()
	TestAgainstHTTP2(t)
}

func TestCertificatesAreChecked(t *testing.T) {
	asked := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer srv.Close()
	srv.Config.ErrorLog = nil
	c, err := New(Config{Endpoint: srv.URL, PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.HeadBucket(t.Context(), "b"); err == nil || asked > 0 {
		t.Errorf("it trusted a certificate nobody vouches for: %v", err)
	} else {
		t.Log(err)
	}
}
