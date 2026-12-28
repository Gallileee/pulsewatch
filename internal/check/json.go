package check

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
)

// jsonProblem says what's wrong at the time now with a body that should be JSON with the values in
// want, or "". It names the path (the first one, by name), never a value or a limit.
func jsonProblem(body []byte, want map[string]config.JSONValue, now time.Time) string {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber() // an ID over 2^53 must not be rounded
	var document any
	if err := decoder.Decode(&document); err != nil {
		return "the answer isn't JSON"
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "the answer isn't JSON" // something follows the document
	}
	for _, path := range slices.Sorted(maps.Keys(want)) {
		got, ok := lookup(document, path)
		if !ok {
			return fmt.Sprintf("the JSON has nothing at %q", path)
		}
		problem := ""
		if condition := want[path].Condition; condition != nil {
			problem = conditionProblem(got, condition, now)
		} else if !sameValue(got, want[path].Value) {
			problem = notExpected
		}
		if problem != "" {
			return fmt.Sprintf("the JSON value at %q %s", path, problem)
		}
	}
	return ""
}

const notExpected = "isn't as expected"

// maxAhead is how far a time in an answer may be ahead of the clock here. Further, the other
// clock is wrong, and a job that stopped would look recent until this one catches up.
const maxAhead = 5 * time.Minute

// conditionProblem says which condition a value doesn't fulfil, or "".
func conditionProblem(got any, c *config.JSONCondition, now time.Time) string {
	if c.AtLeast != nil || c.AtMost != nil {
		n, isNumber := got.(json.Number)
		value, ok := parseDecimal(n.String())
		if !isNumber || !ok {
			return "isn't a number"
		}
		if low, ok := parseDecimal(fmt.Sprint(c.AtLeast)); c.AtLeast != nil && (!ok || value.compare(low) < 0) {
			return "is under its limit"
		}
		if high, ok := parseDecimal(fmt.Sprint(c.AtMost)); c.AtMost != nil && (!ok || value.compare(high) > 0) {
			return "is over its limit"
		}
	}
	if len(c.OneOf) > 0 && !slices.ContainsFunc(c.OneOf, func(want any) bool { return sameValue(got, want) }) {
		return notExpected
	}
	if c.NewerThan > 0 {
		at, ok := parseTime(got)
		switch {
		case !ok:
			return "isn't a time"
		case at.After(now.Add(maxAhead)):
			return "is in the future"
		case at.Before(now.Add(-time.Duration(c.NewerThan))):
			return "is too old"
		}
	}
	return ""
}

// parseTime reads an RFC 3339 text (with a zone: nothing is guessed) or a Unix time in seconds
// or milliseconds.
func parseTime(value any) (time.Time, bool) {
	switch value := value.(type) {
	case string:
		at, err := time.Parse(time.RFC3339, value)
		return at, err == nil
	case json.Number:
		n, err := value.Float64()
		if err != nil || math.Abs(n) >= 1e14 { // past the year 5000 even in milliseconds
			return time.Time{}, false
		}
		if math.Abs(n) < 1e11 { // seconds; as milliseconds it would be before 1973
			n *= 1000
		}
		return time.UnixMilli(int64(n)), true
	}
	return time.Time{}, false
}

// lookup follows a path such as checks.0.status.
func lookup(value any, path string) (any, bool) {
	for _, step := range strings.Split(path, ".") {
		switch v := value.(type) {
		case map[string]any:
			next, ok := v[step]
			if !ok {
				return nil, false
			}
			value = next
		case []any:
			i, err := strconv.Atoi(step)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			value = v[i]
		default:
			return nil, false
		}
	}
	return value, true
}

// sameValue compares without converting between types: the text "1" isn't the number 1.
func sameValue(got, want any) bool {
	switch got := got.(type) {
	case nil:
		return want == nil
	case string, bool:
		return got == want
	case json.Number:
		return sameNumber(got, want)
	}
	return false // an object or an array
}

// sameNumber compares the numbers as written, digit by digit, so that large integers aren't
// rounded: 1.0 is 1 and 1e3 is 1000.
func sameNumber(got json.Number, want any) bool {
	switch want.(type) {
	case int, int64, uint64, float64, json.Number:
	default:
		return false
	}
	a, ok := parseDecimal(got.String())
	b, ok2 := parseDecimal(fmt.Sprint(want))
	return ok && ok2 && a == b
}

// decimal is ±0.digits × 10^exponent, without zeros at either end of digits. The exponent is
// never written out: a server may send 1e999999999.
type decimal struct {
	negative bool
	digits   string
	exponent int64
}

// compare is negative if d is less than e, 0 if they are equal and positive if d is more.
func (d decimal) compare(e decimal) int {
	if d.sign() != e.sign() {
		return d.sign() - e.sign()
	}
	// Without zeros in front, the higher exponent is the larger number, then the digits decide.
	return d.sign() * cmp.Or(cmp.Compare(d.exponent, e.exponent), strings.Compare(d.digits, e.digits))
}

func (d decimal) sign() int {
	switch {
	case d.digits == "":
		return 0
	case d.negative:
		return -1
	}
	return 1
}

// parseDecimal reads a JSON or YAML number; ok is false when the exponent is absurd.
func parseDecimal(s string) (d decimal, ok bool) {
	s, d.negative = strings.CutPrefix(s, "-")
	mantissa, exponent := s, ""
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mantissa, exponent = s[:i], s[i+1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return decimal{}, true // zero, also -0 and 0e9
	}
	if exponent != "" {
		var err error
		if d.exponent, err = strconv.ParseInt(exponent, 10, 32); err != nil {
			return decimal{}, false
		}
	}
	d.exponent += int64(len(digits) - len(fraction))
	d.digits = strings.TrimRight(digits, "0")
	return d, true
}
