package check

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/clock"
)

// roundTrip answers HTTP checks with an error or a response, as http.Client's transport.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The parts of a target that must not be published. The certificate names and the resolver's
// address are in the errors below.
var private = []string{"S3CRET", "hunter2", "private", "internal", "10.0.0", "127.0.0.1", "Corp CA", "://", "admin"}

func assertPublic(t *testing.T, what string, r Result) {
	t.Helper()
	for _, p := range private {
		if strings.Contains(r.Message, p) {
			t.Errorf("%s: published %q", what, r.Message)
		}
	}
	for _, p := range []string{"S3CRET", "hunter2", "private/", "admin"} {
		if strings.Contains(r.Detail, p) {
			t.Errorf("%s: logged %q", what, r.Detail)
		}
	}
	if r.Message == "" || Public(r.Message) != r.Message {
		t.Errorf("%s: %q isn't kept when the history is loaded: %q", what, r.Message, Public(r.Message))
	}
}

// Real servers, a real client: what a check publishes never says where it went.
func TestHTTPPublishesOnlyTheCause(t *testing.T) {
	const secret = "/private/health?token=S3CRET"
	hangUp := func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			conn.Close()
		}
	}
	raw := func(answer string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_, _ = conn.Write([]byte(answer))
				conn.Close()
			}
		}
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	refused := closed.URL
	closed.Close()
	redirect := func(to string) http.HandlerFunc {
		return raw("HTTP/1.1 302 Found\r\nLocation: " + to + "\r\nContent-Length: 0\r\n\r\n")
	}
	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"hangs up", hangUp, "EOF"},
		{"cut body", raw("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nS3CRET"), "reading the body: unexpected EOF"},
		{"not HTTP", raw("S3CRET admin\r\n\r\n"), "request failed"},
		{"status", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, "HTTP 503 Service Unavailable"},
		{"body", func(http.ResponseWriter, *http.Request) {}, "HTTP 200, but the expected text is missing"},
		{"redirect loop", redirect(secret), "stopped after 10 redirects"},
		{"redirect to a bad address", redirect("http://admin:hunter2@[bad/?token=S3CRET"), "request failed"},
		{"redirect to another scheme", redirect("ftp://internal/?token=S3CRET"), "request failed"},
		{"redirect to a closed port", redirect(refused + secret), "dial: "},
	} {
		srv := httptest.NewServer(c.handler)
		h := httpChecker(strings.Replace(srv.URL, "://", "://admin:hunter2@", 1) + secret)
		h.ExpectBody = "S3CRET"
		r := h.Check(context.Background())
		srv.Close()
		if r.Status != Down || !strings.HasPrefix(r.Message, c.want) {
			t.Errorf("%s: %s %q, want %q", c.name, r.Status, r.Message, c.want)
		}
		assertPublic(t, c.name, r)
	}
	bad := httpChecker("http://admin:hunter2@internal:bad/?token=S3CRET").Check(context.Background())
	if bad.Message != "bad request" {
		t.Errorf("%q", bad.Message)
	}
	assertPublic(t, "bad URL", bad)
}

// Errors that are hard to cause for real.
func TestErrorsPublishOnlyTheCause(t *testing.T) {
	servfail := &net.DNSError{Name: "db.internal", Server: "10.0.0.2:53", Err: "server misbehaving"}
	cert := &x509.Certificate{DNSNames: []string{"db.internal"}}
	for _, c := range []struct {
		err          error
		want, detail string
	}{
		{&net.DNSError{Name: "db.internal", Err: "no such host", IsNotFound: true}, "no such host", "db.internal"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: servfail}, "DNS lookup failed", "10.0.0.2:53"},
		{servfail, "DNS lookup failed", "10.0.0.2:53"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: &net.AddrError{Err: "missing port", Addr: "db.internal"}}, "request failed", ""},
		{&net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New("dial tcp 10.0.0.3:3128: connect: connection refused")}, "request failed", ""},
		{&tls.CertificateVerificationError{Err: x509.HostnameError{Certificate: cert, Host: "10.0.0.5"}}, "certificate: not valid for the host name", "10.0.0.5"},
		{&tls.CertificateVerificationError{Err: errors.New(`x509: certificate signed by unknown authority (possibly because of "x" while trying to verify candidate authority certificate "Corp CA")`)},
			"certificate: signed by an unknown authority", "Corp CA"},
		{&tls.CertificateVerificationError{Err: x509.CertificateInvalidError{Cert: cert, Reason: x509.Expired}}, "certificate: expired or not yet valid", ""},
		{&tls.CertificateVerificationError{Err: errors.New("x509: db.internal is odd")}, "certificate: not valid", "db.internal"},
		{errors.New("db.internal/?token=S3CRET broke"), "request failed", ""},
	} {
		h := httpChecker("http://admin:hunter2@db.internal/private/?token=S3CRET")
		h.Client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, c.err })}
		viaTLS := public(down(Result{}, time.Now(), "%s", describe(context.Background(), c.err, time.Second)))
		for what, r := range map[string]Result{"http": h.Check(context.Background()), "tls": viaTLS} {
			if r.Message != c.want || !strings.Contains(r.Detail, c.detail) || c.detail == "" && strings.Contains(r.Detail, "internal") {
				t.Errorf("%s, %v: %q (detail %q), want %q (%q)", what, c.err, r.Message, r.Detail, c.want, c.detail)
			}
			assertPublic(t, what, r)
		}
	}
	d := &DNS{Host: "db.internal", Timeout: time.Second, Clock: clock.NewFake(now), Resolver: fakeResolver{addrs: []string{"10.0.0.7"}}}
	r := d.Check(context.Background())
	if r.Message != "resolves to 1 address" || !strings.Contains(r.Detail, "10.0.0.7") {
		t.Errorf("%+v", r)
	}
	assertPublic(t, "dns", r)
	d.ExpectAddresses = []string{"10.0.0.8"}
	if r = d.Check(context.Background()); r.Message != "resolves, but to none of the expected addresses" || !strings.Contains(r.Detail, "10.0.0.8") {
		t.Errorf("%+v", r)
	}
	assertPublic(t, "dns, unexpected", r)
}

// Messages as v0.9.0 and earlier saved them.
func TestPublicCleansOldMessages(t *testing.T) {
	for old, want := range map[string]string{
		"":                                   "",
		"HTTP 200":                           "HTTP 200",
		"HTTP 503 Service Unavailable":       "HTTP 503 Service Unavailable",
		"HTTP 599 ":                          "HTTP 599 ",
		"HTTP 200, slow: 1.36s (over 1s)":    "HTTP 200, slow: 1.36s (over 1s)",
		"HTTP 200, slow: 900µs (over 1m30s)": "HTTP 200, slow: 900µs (over 1m30s)",
		`HTTP 200, but the body doesn't contain "k\"ey"`:               "HTTP 200, but the expected text is missing",
		`Get "http://127.0.0.1:8172/private/health?token=S3CRET": EOF`: "EOF",
		`Get "http://a/\"x?t=S3CRET": net/http: odd S3CRET`:            "request failed",
		`Get "/private?t=S3CRET": stopped after 10 redirects`:          "stopped after 10 redirects",
		`reading the body: Get "http://a": unexpected EOF`:             "reading the body: unexpected EOF",
		`bad request: parse "http://a:b/?t=S3CRET": invalid port`:      "bad request",
		"timed out after 10s":                                         "timed out after 10s",
		"reading the body: timed out after 1.5s":                      "reading the body: timed out after 1.5s",
		"db.internal: no such host":                                   "no such host",
		"dial: lookup db.internal on 10.0.0.2:53: server misbehaving": "DNS lookup failed",
		"dial: connect: connection refused":                           "dial: connect: connection refused",
		"dial: i/o timeout":                                           "dial: i/o timeout",
		"dial: connectex: No connection could be made because the target machine actively refused it.": "dial: connectex: No connection could be made because the target machine actively refused it.",
		"read: connection reset by peer":                                "read: connection reset by peer",
		"dial: address db: missing port in address":                     "request failed",
		"remote error: tls: handshake failure":                          "remote error: tls: handshake failure",
		"certificate: x509: certificate is valid for a.internal, not b": "certificate: not valid for the host name",
		"certificate valid until 1 Feb 2027 (41 days)":                  "certificate valid until 1 Feb 2027 (41 days)",
		"certificate expires in 1 day (1 Feb 2027)":                     "certificate expires in 1 day (1 Feb 2027)",
		"no certificate":                          "no certificate",
		"resolves to 10.0.0.1, 10.0.0.2":          "resolves to 2 addresses",
		"resolves to 10.0.0.1, expected 10.0.0.2": "resolves, but to none of the expected addresses",
		"HTTP 200\nhttp://a/?t=S3CRET":            "request failed",
	} {
		got := Public(old)
		if got != want {
			t.Errorf("%q: %q, want %q", old, got, want)
		}
		if again := Public(got); again != got {
			t.Errorf("%q changes again: %q", got, again)
		}
	}
}
