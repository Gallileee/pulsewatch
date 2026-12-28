package web

import (
	"bytes"
	"compress/gzip"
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

func gzipped(body []byte) []byte {
	var out bytes.Buffer
	gz := gzipWriters.Get().(*gzip.Writer)
	defer gzipWriters.Put(gz)
	gz.Reset(&out)
	_, _ = gz.Write(body) // writing to memory doesn't fail
	_ = gz.Close()
	gz.Reset(nil)
	return out.Bytes()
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
