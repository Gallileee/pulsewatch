package config

import (
	"errors"
	"fmt"
	"strconv"

	"gopkg.in/yaml.v3"
)

// JSONCondition is what a value in a JSON answer must fulfil: everything that is set.
type JSONCondition struct {
	// AtLeast and AtMost are inclusive limits for a number: int, int64, uint64, json.Number or
	// nil (no limit).
	AtLeast, AtMost any
	// OneOf lists the values it may have, each as in JSONValue.Value.
	OneOf []any
	// NewerThan is how old a time may be.
	NewerThan Duration
}

// parseCondition reads a mapping of conditions. The errors leave the values out: they may hold
// a secret.
func parseCondition(node *yaml.Node) (*JSONCondition, error) {
	if len(node.Content) == 0 {
		return nil, fmt.Errorf("line %d: an expect_json condition is empty", node.Line)
	}
	c := &JSONCondition{}
	seen := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		name, value := node.Content[i].Value, resolve(node.Content[i+1])
		var err error
		switch name {
		case "at_least":
			c.AtLeast, err = limit(name, value)
		case "at_most":
			c.AtMost, err = limit(name, value)
		case "one_of":
			c.OneOf, err = list(value)
		case "newer_than":
			if value.Decode(&c.NewerThan) != nil || c.NewerThan <= 0 {
				err = errors.New("newer_than must be a duration like 90m or 26h")
			}
		default:
			err = fmt.Errorf("unknown expect_json condition %q; use at_least, at_most, one_of or newer_than", name)
			if near := nearest(name, []string{"at_least", "at_most", "one_of", "newer_than"}); near != "" {
				err = fmt.Errorf("unknown expect_json condition %q; did you mean %q?", name, near)
			}
		}
		if err == nil && seen[name] {
			err = fmt.Errorf("%s is there twice", name)
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", node.Content[i].Line, err)
		}
		seen[name] = true
	}
	if c.AtLeast != nil && c.AtMost != nil && float(c.AtLeast) > float(c.AtMost) {
		return nil, fmt.Errorf("line %d: at_least is more than at_most", node.Line)
	}
	return c, nil
}

func limit(name string, node *yaml.Node) (any, error) {
	value, ok := scalar(node)
	switch value.(type) {
	case nil, string, bool:
		ok = false
	}
	if !ok {
		return nil, fmt.Errorf("%s must be a number", name)
	}
	return value, nil
}

func list(node *yaml.Node) ([]any, error) {
	if node.Kind != yaml.SequenceNode || len(node.Content) == 0 {
		return nil, errors.New("one_of needs a list of values")
	}
	var values []any
	for _, item := range node.Content {
		value, ok := scalar(resolve(item))
		if !ok {
			return nil, errNotScalar
		}
		values = append(values, value)
	}
	return values, nil
}

// resolve follows an alias (*name) to what it stands for.
func resolve(node *yaml.Node) *yaml.Node {
	if node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return node
}

// float is close enough to tell that two limits are the wrong way round.
func float(number any) float64 {
	f, _ := strconv.ParseFloat(fmt.Sprint(number), 64)
	return f
}
