package config

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// JSONValue is a value expected in a JSON answer: a string, bool, int, int64, uint64, float64 or
// nil (null).
type JSONValue struct{ Value any }

// UnmarshalYAML reads a scalar. YAML's null never gets here: it leaves the zero value, nil.
func (v *JSONValue) UnmarshalYAML(node *yaml.Node) error {
	// The message leaves the value out: it may hold a secret.
	problem := fmt.Errorf("line %d: an expect_json value must be text, a number, true, false or null", node.Line)
	if node.Kind != yaml.ScalarNode {
		return problem
	}
	switch node.ShortTag() {
	case "!!bool", "!!int", "!!float":
		if err := node.Decode(&v.Value); err != nil {
			return problem
		}
		if f, ok := v.Value.(float64); ok && (math.IsInf(f, 0) || math.IsNaN(f)) {
			return problem
		}
	default: // also a date, which JSON has as text
		v.Value = node.Value
	}
	return nil
}

// itemLines finds the line on which each item of the config's lists starts, by the list's key.
func itemLines(data []byte) map[string][]int {
	lines := map[string][]int{}
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil || len(document.Content) == 0 {
		return lines
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return lines
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		list := root.Content[i+1]
		if list.Kind == yaml.AliasNode {
			list = list.Alias
		}
		if list.Kind != yaml.SequenceNode {
			continue
		}
		for _, item := range list.Content {
			lines[root.Content[i].Value] = append(lines[root.Content[i].Value], item.Line)
		}
	}
	return lines
}

var unknownField = regexp.MustCompile(`^(line \d+): field (.+) not found in type config\.(\w+)$`)

// readable puts the YAML library's errors in the config's words, one per line, and names the
// key that was probably meant.
func readable(err error) error {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		return fmt.Errorf("reading the config: %w", err)
	}
	var errs []error
	for _, text := range typeErr.Errors {
		if m := unknownField.FindStringSubmatch(text); m != nil {
			text = fmt.Sprintf("%s: unknown key %q", m[1], m[2])
			if near := nearestKey(m[2], m[3]); near != "" {
				text += fmt.Sprintf("; did you mean %q?", near)
			}
		}
		errs = append(errs, errors.New(text))
	}
	return fmt.Errorf("reading the config: %w", errors.Join(errs...))
}

// nearestKey is the key of a config section at most two typos away from key, or "".
func nearestKey(key, section string) string {
	best, distance := "", 3
	for _, v := range []any{Config{}, Target{}, Alert{}, Maintenance{}, Incident{}} {
		t := reflect.TypeOf(v)
		if t.Name() != section {
			continue
		}
		for i := range t.NumField() {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
			if name == "" || name == "-" {
				continue
			}
			if d := typos(strings.ToLower(key), name); d < distance && d < len(name)-1 {
				best, distance = name, d
			}
		}
	}
	return best
}

// typos is how many letters must be added, left out, replaced or swapped with their neighbour to
// turn a into b.
func typos(a, b string) int {
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			replace := d[i-1][j-1]
			if a[i-1] != b[j-1] {
				replace++
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, replace)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}
