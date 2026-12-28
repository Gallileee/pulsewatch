package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func parseExpectJSON(expect string) (map[string]JSONValue, error) {
	cfg, err := Parse([]byte("targets:\n  - name: a\n    url: http://a.test\n    expect_json:\n      " + expect + "\n"))
	if err != nil {
		return nil, err
	}
	return cfg.Targets[0].ExpectJSON, nil
}

func TestJSONConditions(t *testing.T) {
	t.Setenv("WARMING", "warming up")
	for text, want := range map[string]*JSONCondition{
		"a: {at_most: 100}":                         {AtMost: 100},
		"a: {at_least: 0.5, at_most: 2}":            {AtLeast: json.Number("0.5"), AtMost: 2},
		"a: {at_least: 3, at_most: 3}":              {AtLeast: 3, AtMost: 3},
		"a: {newer_than: 26h}":                      {NewerThan: Duration(26 * time.Hour)},
		"a: {one_of: [ok, 1, true, null]}":          {OneOf: []any{"ok", 1, true, nil}},
		"a: {one_of: ['${WARMING}', ok]}":           {OneOf: []any{"warming up", "ok"}},
		"a: {one_of: &x [ok, *y]}\n      b: &y yes": nil, // an alias before its anchor
		"b: &y 5\n      a: {at_most: *y}":           {AtMost: 5},
		"b: &y {at_most: 5}\n      a: *y":           {AtMost: 5},
	} {
		got, err := parseExpectJSON(text)
		if want == nil {
			if err == nil {
				t.Errorf("%s: no error", text)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got["a"].Condition, want) {
			t.Errorf("%s: %+v, %v, want %+v", text, got["a"].Condition, err, want)
		}
	}
}

func TestJSONConditionProblems(t *testing.T) {
	for text, want := range map[string]string{
		"a: {atmost: S3CRET}":                  `line 5: unknown expect_json condition "atmost"; did you mean "at_most"?`,
		"a: {is: S3CRET}":                      `line 5: unknown expect_json condition "is"; use at_least, at_most, one_of or newer_than`,
		"a: {at_most: 1, at_most: 2}":          `at_most`,
		"a: {}":                                "line 5: an expect_json condition is empty",
		"a: {at_most: S3CRET}":                 "line 5: at_most must be a number",
		"a: {at_most: '3'}":                    "line 5: at_most must be a number",
		"a: {at_least: .inf}":                  "line 5: at_least must be a number",
		"a: {at_least: null}":                  "line 5: at_least must be a number",
		"a: {at_least: [1]}":                   "line 5: at_least must be a number",
		"a: {at_least: 3, at_most: 2}":         "line 5: at_least is more than at_most",
		"a: {at_least: -1, at_most: -1.5}":     "line 5: at_least is more than at_most",
		"a: {one_of: []}":                      "line 5: one_of needs a list of values",
		"a: {one_of: S3CRET}":                  "line 5: one_of needs a list of values",
		"a: {one_of: [[S3CRET]]}":              "line 5: an expect_json value must be text, a number, true, false or null",
		"a: {newer_than: S3CRET}":              "line 5: newer_than must be a duration like 90m or 26h",
		"a: {newer_than: 0s}":                  "line 5: newer_than must be a duration like 90m or 26h",
		"a: {newer_than: -1h}":                 "line 5: newer_than must be a duration like 90m or 26h",
		"a: {newer_than: [26h]}":               "line 5: newer_than must be a duration like 90m or 26h",
		"a:\n        at_most: 1\n        b: 2": `line 7: unknown expect_json condition "b"`,
	} {
		_, err := parseExpectJSON(text)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("%s: %v, want %q", text, err, want)
		}
	}
}
