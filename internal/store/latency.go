package store

import (
	"maps"
	"math"
	"slices"
	"time"
)

// LatencyRetention is how long the response times' distribution is kept (LatencyMs, their sum,
// stays for Retention).
const LatencyRetention = 8 * 24 * time.Hour

// Latencies counts response times in buckets, each 10 % wider than the one before: bucket i
// holds those over 1.1^(i-1) ms and up to 1.1^i ms. So a few numbers per hour are enough for
// the median and any percentile to within 5 %, also over several hours added together, which
// can't be had from hourly averages (or from hourly percentiles).
type Latencies map[int]int

const (
	bucketGrowth = 1.1
	minLatency   = 0.1  // ms; what is faster counts as this
	maxLatency   = 1e10 // ms, almost 4 months; what is slower counts as this
	maxHourly    = 1e6  // more checks than an hour can have
)

func (l Latencies) add(ms float64) {
	l[bucket(ms)]++
}

func bucket(ms float64) int {
	return int(math.Ceil(math.Log(min(max(ms, minLatency), maxLatency)) / math.Log(bucketGrowth)))
}

// Count is the number of response times.
func (l Latencies) Count() int {
	n := 0
	for _, c := range l {
		n += c
	}
	return n
}

// Quantile is the response time (ms) that a share q of them don't exceed: 0.5 is the median.
// With none it's 0.
func (l Latencies) Quantile(q float64) float64 {
	rank := max(1, int(math.Ceil(q*float64(l.Count()))))
	for _, i := range slices.Sorted(maps.Keys(l)) {
		if rank -= l[i]; rank <= 0 {
			// The middle of the bucket, equally far (relatively) from both its ends.
			return math.Pow(bucketGrowth, float64(i)) * 2 / (1 + bucketGrowth)
		}
	}
	return 0
}

// Merge adds other's response times.
func (l Latencies) Merge(other Latencies) {
	for i, c := range other {
		l[i] += c
	}
}

// Latencies is the response times of the target's good checks in n steps (whole hours each)
// from from, a whole hour. A step without any is empty.
func (s *Store) Latencies(id string, from time.Time, step time.Duration, n int) []Latencies {
	out := make([]Latencies, n)
	for i := range out {
		out[i] = Latencies{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	sr := s.series[id]
	if sr == nil {
		return out
	}
	for _, h := range sr.Hours {
		since := time.Unix(h.Start, 0).Sub(from)
		if since >= 0 && since < step*time.Duration(n) {
			out[since/step].Merge(h.Latencies)
		}
	}
	return out
}

// dropLatencies forgets the distribution of the hours that ended by cutoff (Unix seconds).
func (sr *Series) dropLatencies(cutoff int64) {
	for i := range sr.Hours {
		if sr.Hours[i].Start+3600 <= cutoff {
			sr.Hours[i].Latencies = nil
		}
	}
}

// clean drops what no check can have recorded, from a damaged or edited history file: such a
// bucket could be infinitely slow, and such a count could overflow.
func (l Latencies) clean() {
	maps.DeleteFunc(l, func(i, count int) bool {
		return i < bucket(minLatency) || i > bucket(maxLatency) || count <= 0 || count > maxHourly
	})
}
