// Package hint says in plain words what to look at when a store does not do what it is
// asked. Stores say what went wrong, but for whoever wrote a program, not for whoever
// wrote a credentials file.
package hint

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/pablo-botella/jas3tool/s3client"
)

// What each code of a store comes to mean. These are the ones that depend on what the
// user wrote, or can change.
var codes = map[string]string{
	"AccessDenied":                       "The store does not let these keys do this.",
	"InvalidAccessKeyId":                 "The store does not know the access key: it may be the one of another store, or no longer be valid.",
	"SignatureDoesNotMatch":              "The secret key does not go with the access key.",
	"RequestTimeTooSkewed":               "The clock of this computer is not right, and the store does not trust what is signed with it.",
	"ExpiredToken":                       "The keys were for a time, and it has passed.",
	"InvalidToken":                       "The session token does not go with the keys.",
	"AuthorizationHeaderMalformed":       "The region may not be the one of the store: it goes in the profile.",
	"PermanentRedirect":                  "The bucket is somewhere else: the endpoint and the region of the profile may be those of another place.",
	"IllegalLocationConstraintException": "The region is not the one of the store: it goes in the profile.",
	"NoSuchBucket":                       "There is no bucket with that name in the store.",
	"InvalidObjectState":                 "It is in an archive: it has to be restored there before it can be read.",
	"SlowDown":                           "The store asks for fewer requests at once.",
	"QuotaExceeded":                      "There is no more room in the store.",
	"NotImplemented":                     "This store does not know how to do that.",
}

// Of says what to look at because of an error, in a sentence. It is empty if there is
// nothing to add to what the error says.
func Of(err error) string {
	var answer *s3client.Error
	if errors.As(err, &answer) {
		if s, ok := codes[answer.Code]; ok {
			return s
		}
		switch answer.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return codes["AccessDenied"]
		case http.StatusMovedPermanently, http.StatusTemporaryRedirect:
			return codes["PermanentRedirect"]
		case http.StatusServiceUnavailable, http.StatusTooManyRequests:
			return codes["SlowDown"]
		case http.StatusNotImplemented:
			return codes["NotImplemented"]
		case http.StatusInsufficientStorage:
			return codes["QuotaExceeded"]
		}
		return ""
	}

	var (
		name    *net.DNSError
		proof   *tls.CertificateVerificationError
		host    x509.HostnameError
		record  tls.RecordHeaderError
		timeout net.Error
	)
	switch {
	case errors.As(err, &name):
		if name.IsNotFound {
			return "There is no server called " + name.Name + ": look at the endpoint of the profile, and at the connection."
		}
		return "The name of the server cannot be looked up: look at the connection."
	case errors.As(err, &host):
		return "The server does not prove to be the one of the endpoint. If the name of a bucket is part of the address, the store may want path style."
	case errors.As(err, &proof):
		return "The server does not prove to be who it says: its certificate is not one this computer trusts."
	case errors.As(err, &record), strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		return "The server does not speak https there: the endpoint may begin with http://, or have another port."
	case refused(err):
		return "Nobody answers there: look at the endpoint of the profile and its port."
	case errors.Is(err, s3client.ErrStalled), errors.As(err, &timeout) && timeout.Timeout():
		return "The store does not answer in time: look at the connection."
	}
	return ""
}
