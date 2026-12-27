package web

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func getEncoded(t *testing.T, h http.Handler, path, accept string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Accept-Encoding", accept)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestCompressedPagesAreTheSame(t *testing.T) {
	s, _ := newServer(fixture())
	h := s.Handler()
	for _, path := range []string{"/", "/partials/live", "/api/status"} {
		plain := get(t, h, path)
		if plain.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: compressed for a client that didn't ask for it", path)
		}
		// Twice: the second one is written by a reused writer.
		for range 2 {
			zipped := getEncoded(t, h, path, "gzip, deflate, br, zstd")
			if zipped.Header().Get("Content-Encoding") != "gzip" || zipped.Header().Get("Vary") != "Accept-Encoding" {
				t.Fatalf("%s: headers %v", path, zipped.Header())
			}
			if zipped.Body.Len() >= plain.Body.Len() {
				t.Errorf("%s: %d bytes compressed, %d plain", path, zipped.Body.Len(), plain.Body.Len())
			}
			r, err := gzip.NewReader(zipped.Body)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(r)
			if err != nil || string(body) != plain.Body.String() {
				t.Errorf("%s: unpacked it differs from the plain one (%v)", path, err)
			}
			if got, want := zipped.Header().Get("Content-Type"), plain.Header().Get("Content-Type"); got != want {
				t.Errorf("%s: content type %q, want %q", path, got, want)
			}
		}
	}
}

func TestAcceptsGzip(t *testing.T) {
	for accept, want := range map[string]bool{
		"":                      false,
		"gzip":                  true,
		"br, GZIP;q=0.5":        true,
		"deflate , gzip ; q=1":  true,
		"gzip;q=0":              false,
		"gzip; q=0.000, br":     false,
		"x-gzip-like, identity": false,
		"br;q=1, *;q=0.1":       false, // allowed, but nothing is lost by not guessing
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", accept)
		if got := acceptsGzip(r); got != want {
			t.Errorf("%q: %v, want %v", accept, got, want)
		}
	}
}
