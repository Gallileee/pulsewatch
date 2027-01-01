package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// JSONValue is what's expected of a value in a JSON answer: to equal Value (a string, bool, int,
// int64, uint64, json.Number (a fraction or a larger integer, as written) or nil for null), or
// to fulfil Condition if that is set.
type JSONValue struct {
	Value     any
	Condition *JSONCondition
}

var errNotScalar = errors.New("an expect_json value must be text, a number, true, false or null")

// UnmarshalYAML reads a scalar or a mapping of conditions. YAML's null never gets here: it leaves
// the zero value, nil.
func (v *JSONValue) UnmarshalYAML(node *yaml.Node) (err error) {
	if node.Kind == yaml.MappingNode {
		v.Condition, err = parseCondition(node)
		return err
	}
	value, ok := scalar(node)
	if !ok {
		// The message leaves the value out: it may hold a secret.
		return fmt.Errorf("line %d: %w", node.Line, errNotScalar)
	}
	v.Value = value
	return nil
}

// scalar is a node's value as in JSONValue.Value; ok is false if it's none of those.
func scalar(node *yaml.Node) (value any, ok bool) {
	if node.Kind != yaml.ScalarNode {
		return nil, false
	}
	switch node.ShortTag() {
	case "!!null":
		return nil, true
	case "!!bool", "!!int", "!!float":
		if err := node.Decode(&value); err != nil {
			return nil, false
		}
		if f, isFloat := value.(float64); isFloat {
			if math.IsInf(f, 0) || math.IsNaN(f) {
				return nil, false
			}
			value = json.Number(strings.TrimPrefix(strings.ReplaceAll(node.Value, "_", ""), "+"))
		}
		return value, true
	}
	// Text, also a date, which JSON has as text. YAML reads a number too large for a float as
	// text too: 1e999.
	return node.Value, node.Style != 0 || !number.MatchString(node.Value)
}

var number = regexp.MustCompile(`^[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)(?:[eE][-+]?[0-9]+)?$`)

// hasKey reports whether a mapping has the key, itself or merged in (<<). Decoded, a key with
// nothing after it looks the same as none.
func hasKey(node *yaml.Node, key string) bool {
	switch node.Kind {
	case yaml.AliasNode:
		return hasKey(node.Alias, key)
	case yaml.SequenceNode: // several mappings merged: <<: [*a, *b]
		return slices.ContainsFunc(node.Content, func(n *yaml.Node) bool { return hasKey(n, key) })
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			if k := node.Content[i].Value; k == key || k == "<<" && hasKey(node.Content[i+1], key) {
				return true
			}
		}
	}
	return false
}

// listItems finds the items of the config's lists, by the list's key: their lines and what was written.
func listItems(data []byte) map[string][]*yaml.Node {
	items := map[string][]*yaml.Node{}
	var document yaml.Node
	if yaml.Unmarshal(data, &document) != nil || len(document.Content) == 0 {
		return items
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return items
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		list := root.Content[i+1]
		if list.Kind == yaml.AliasNode {
			list = list.Alias
		}
		if list.Kind != yaml.SequenceNode {
			continue
		}
		items[root.Content[i].Value] = list.Content
	}
	return items
}

// wrongType is followed by the value, which may be a secret: it isn't shown.
var wrongType = regexp.MustCompile("(?s)^(line \\d+: cannot unmarshal \\S+) `.*` (into .+)$")

var unknownField = regexp.MustCompile(`^(line \d+): field (.+) not found in type config\.(\w+)$`)

// readable puts the YAML library's errors in the config's words, one per line, and names the
// key that was probably meant.
func readable(err error) error {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		if strings.Contains(err.Error(), "did not find expected alphabetic or numeric character") {
			return fmt.Errorf("reading the config: %w (a value that begins with * needs quotes, like schedule: \"*/5 * * * *\")", err)
		}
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
		errs = append(errs, errors.New(wrongType.ReplaceAllString(text, "$1 $2")))
	}
	return fmt.Errorf("reading the config: %w", errors.Join(errs...))
}

// nearestKey is the key of a config section at most two typos away from key, or "".
func nearestKey(key, section string) string {
	var names []string
	for _, v := range []any{Config{}, Target{}, Alert{}, Maintenance{}, Incident{}} {
		t := reflect.TypeOf(v)
		if t.Name() != section {
			continue
		}
		for i := range t.NumField() {
			name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
			if name != "" && name != "-" {
				names = append(names, name)
			}
		}
	}
	return nearest(key, names)
}

// nearest is the name at most two typos away from key, or "".
func nearest(key string, names []string) string {
	best, distance := "", 3
	for _, name := range names {
		if d := typos(strings.ToLower(key), name); d < distance && d < len(name)-1 {
			best, distance = name, d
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
