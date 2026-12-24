package check

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/Gallileee/pulsewatch/internal/config"
)

// jsonProblem says what's wrong with a body that should be JSON with the values in want, or "".
// It names the path (the first one, by name), never a value.
func jsonProblem(body []byte, want map[string]config.JSONValue) string {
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
		if !sameValue(got, want[path].Value) {
			return fmt.Sprintf("the JSON value at %q isn't as expected", path)
		}
	}
	return ""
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
