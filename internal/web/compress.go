package web

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// gzipLevel: on a page of ten targets, level 5 takes a third less time than the default (6) for
// 5 % more bytes.
const gzipLevel = 5

// gzipWriters are kept for the next answers: a new one takes most of a megabyte.
var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(nil, gzipLevel) // fails only for an invalid level
	return w
}}

// compressed is where to write the answer's body: gzipped if the client takes that. Set the other
// headers first, and call done after the last write.
func compressed(w http.ResponseWriter, r *http.Request) (body io.Writer, done func()) {
	w.Header().Add("Vary", "Accept-Encoding")
	if !acceptsGzip(r) {
		return w, func() {}
	}
	w.Header().Set("Content-Encoding", "gzip")
	gz := gzipWriters.Get().(*gzip.Writer)
	gz.Reset(w)
	return gz, func() {
		_ = gz.Close() // an error means the client has gone
		gz.Reset(nil)
		gzipWriters.Put(gz)
	}
}

func acceptsGzip(r *http.Request) bool {
	for _, one := range strings.Split(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		name, params, _ := strings.Cut(one, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		q, weighted := strings.CutPrefix(strings.ToLower(strings.TrimSpace(params)), "q=")
		weight, err := strconv.ParseFloat(q, 64)
		return !weighted || err == nil && weight > 0
	}
	return false
}
