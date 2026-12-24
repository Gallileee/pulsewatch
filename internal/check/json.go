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

func sameNumber(got json.Number, want any) bool {
	switch want.(type) {
	case int, int64, uint64, float64:
	default:
		return false
	}
	text := fmt.Sprint(want)
	if got.String() == text {
		return true
	}
	_, isFloat := want.(float64)
	if _, err := got.Int64(); err == nil && !isFloat {
		return false // two integers: comparing them as floats would round
	}
	g, err := got.Float64()
	if err != nil {
		return false
	}
	w, err := strconv.ParseFloat(text, 64)
	return err == nil && g == w
}
