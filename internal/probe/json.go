package probe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strconv"
	"strings"
)

const (
	// MaxJSONBodyBytes bounds how much of a response body is buffered for JSON
	// assertions. Parsing happens in memory, so the read is capped before the
	// decoder sees any data.
	MaxJSONBodyBytes = 1 << 20

	// MaxJSONAssertions bounds the number of JSON assertions per monitor.
	MaxJSONAssertions = 64

	// maxJSONPathLength and maxJSONPathSteps bound path parsing and evaluation.
	maxJSONPathLength = 512
	maxJSONPathSteps  = 32
	maxJSONArrayIndex = 1_000_000

	// maxJSONNumberLength and maxJSONNumberExponent bound exact numeric
	// comparison. encoding/json accepts very long number tokens, and big.Rat
	// expands exponents, so oversized values are rejected before comparison.
	maxJSONNumberLength   = 128
	maxJSONNumberExponent = 10_000
)

// JSONValueKind identifies the scalar type of an expected JSON value.
type JSONValueKind string

const (
	JSONString  JSONValueKind = "string"
	JSONNumber  JSONValueKind = "number"
	JSONBoolean JSONValueKind = "boolean"
	JSONNull    JSONValueKind = "null"
)

// JSONValue is a scalar expected value. Objects and arrays are intentionally
// not supported as expected values: asserting on a nested structure is done by
// asserting on its individual paths, which keeps comparison deterministic.
type JSONValue struct {
	Kind    JSONValueKind
	String  string
	Number  string
	Boolean bool
}

// Validate checks that the expected value is well formed.
func (v JSONValue) Validate() error {
	switch v.Kind {
	case JSONString, JSONBoolean, JSONNull:
		return nil
	case JSONNumber:
		if !validJSONNumber(v.Number) {
			return fmt.Errorf("json number %q is invalid", v.Number)
		}
		return nil
	default:
		return fmt.Errorf("json value kind %q is not supported (want string, number, boolean, or null)", v.Kind)
	}
}

// JSONType is a JSON value type used by type assertions.
type JSONType string

const (
	JSONTypeString  JSONType = "string"
	JSONTypeNumber  JSONType = "number"
	JSONTypeBoolean JSONType = "boolean"
	JSONTypeObject  JSONType = "object"
	JSONTypeArray   JSONType = "array"
	JSONTypeNull    JSONType = "null"
)

// ValidateJSONType checks that t is a supported JSON type name.
func ValidateJSONType(t JSONType) error {
	switch t {
	case JSONTypeString, JSONTypeNumber, JSONTypeBoolean, JSONTypeObject, JSONTypeArray, JSONTypeNull:
		return nil
	default:
		return fmt.Errorf("json type %q is not supported (want string, number, boolean, object, array, or null)", t)
	}
}

// JSONOp is one JSON assertion operation.
type JSONOp string

const (
	// JSONExists asserts that a path is present (Exists true) or absent
	// (Exists false). An explicit null value counts as present.
	JSONExists JSONOp = "exists"
	// JSONEquals asserts scalar equality.
	JSONEquals JSONOp = "equals"
	// JSONNotEquals asserts scalar inequality. The path must be present.
	JSONNotEquals JSONOp = "not_equals"
	// JSONTypeIs asserts the JSON type of a present value.
	JSONTypeIs JSONOp = "type"
)

// JSONAssertion is one deterministic JSON assertion. Exactly one operation is
// configured. Path uses dot-separated object keys with optional zero-based
// array indexes, for example "data.items[0].status".
type JSONAssertion struct {
	Path     string
	Op       JSONOp
	Exists   bool
	Expected JSONValue
	Type     JSONType

	steps []jsonPathStep
}

type jsonPathStep struct {
	key     string
	index   int
	isIndex bool
}

// NewJSONAssertion validates and compiles one assertion.
func NewJSONAssertion(path string, op JSONOp, exists bool, expected JSONValue, typ JSONType) (JSONAssertion, error) {
	assertion := JSONAssertion{Path: path, Op: op, Exists: exists, Expected: expected, Type: typ}
	if err := assertion.Validate(); err != nil {
		return JSONAssertion{}, err
	}
	steps, _ := ParseJSONPath(path)
	assertion.steps = steps
	return assertion, nil
}

// Validate checks the path and the operation's fields.
func (a JSONAssertion) Validate() error {
	if _, err := ParseJSONPath(a.Path); err != nil {
		return fmt.Errorf("json assertion path %q is invalid: %w", a.Path, err)
	}
	switch a.Op {
	case JSONExists:
		return nil
	case JSONEquals, JSONNotEquals:
		if err := a.Expected.Validate(); err != nil {
			return fmt.Errorf("json assertion for path %q: %w", a.Path, err)
		}
		return nil
	case JSONTypeIs:
		if err := ValidateJSONType(a.Type); err != nil {
			return fmt.Errorf("json assertion for path %q: %w", a.Path, err)
		}
		return nil
	default:
		return fmt.Errorf("json assertion for path %q has invalid operation %q", a.Path, a.Op)
	}
}

// ParseJSONPath compiles the supported subset of JSONPath: dot-separated object
// keys and zero-based array indexes, for example "data.items[0].id". Full
// JSONPath filter expressions are deliberately out of scope; see the
// architecture documentation for the dependency decision.
func ParseJSONPath(path string) ([]jsonPathStep, error) {
	if path == "" {
		return nil, errors.New("path must not be empty")
	}
	if len(path) > maxJSONPathLength {
		return nil, fmt.Errorf("path must be at most %d characters", maxJSONPathLength)
	}

	var steps []jsonPathStep
	for i := 0; i < len(path); {
		if path[i] == '[' {
			// A path may start with an index and may contain consecutive
			// indexes, for example "[0][1].id".
			for i < len(path) && path[i] == '[' {
				step, next, err := parseJSONIndex(path, i)
				if err != nil {
					return nil, err
				}
				steps = append(steps, step)
				i = next
			}
		} else {
			start := i
			for i < len(path) && path[i] != '.' && path[i] != '[' {
				if path[i] == ']' {
					return nil, fmt.Errorf("unexpected ']' at position %d", i)
				}
				i++
			}
			if start == i {
				return nil, fmt.Errorf("empty path segment at position %d", start)
			}
			steps = append(steps, jsonPathStep{key: path[start:i]})

			for i < len(path) && path[i] == '[' {
				step, next, err := parseJSONIndex(path, i)
				if err != nil {
					return nil, err
				}
				steps = append(steps, step)
				i = next
			}
		}

		if i < len(path) {
			if path[i] != '.' {
				return nil, fmt.Errorf("unexpected character %q at position %d", string(path[i]), i)
			}
			i++
			if i == len(path) {
				return nil, errors.New("path must not end with '.'")
			}
		}
		if len(steps) > maxJSONPathSteps {
			return nil, fmt.Errorf("path must contain at most %d segments", maxJSONPathSteps)
		}
	}
	if len(steps) == 0 {
		return nil, errors.New("path must not be empty")
	}
	return steps, nil
}

func parseJSONIndex(path string, start int) (jsonPathStep, int, error) {
	i := start + 1
	begin := i
	for i < len(path) && path[i] >= '0' && path[i] <= '9' {
		i++
	}
	if begin == i {
		return jsonPathStep{}, 0, fmt.Errorf("array index at position %d must not be empty", start)
	}
	if i >= len(path) || path[i] != ']' {
		return jsonPathStep{}, 0, fmt.Errorf("array index at position %d must end with ']'", start)
	}
	if i-begin > 1 && path[begin] == '0' {
		return jsonPathStep{}, 0, fmt.Errorf("array index at position %d must not have leading zeros", start)
	}
	index, err := strconv.Atoi(path[begin:i])
	if err != nil || index > maxJSONArrayIndex {
		return jsonPathStep{}, 0, fmt.Errorf("array index at position %d is too large", start)
	}
	return jsonPathStep{index: index, isIndex: true}, i + 1, nil
}

// evaluateJSON parses body and evaluates assertions in order. The diagnostic
// identifies the failing path and operation but never includes response values
// or configured expected values.
func evaluateJSON(body []byte, assertions []JSONAssertion) (bool, string) {
	if len(assertions) == 0 {
		return true, ""
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return false, "response body was empty; JSON assertions could not be evaluated"
	}

	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		return false, "response body was not valid JSON"
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return false, "response body contained trailing data after the JSON value"
	}

	for _, assertion := range assertions {
		steps := assertion.steps
		if steps == nil {
			parsed, err := ParseJSONPath(assertion.Path)
			if err != nil {
				return false, fmt.Sprintf("json assertion path %q is invalid", assertion.Path)
			}
			steps = parsed
		}

		value, found := lookupJSON(root, steps)
		switch assertion.Op {
		case JSONExists:
			if assertion.Exists && !found {
				return false, jsonPathDiagnostic(assertion.Path, "was missing")
			}
			if !assertion.Exists && found {
				return false, jsonPathDiagnostic(assertion.Path, "was present")
			}
		case JSONEquals:
			if !found {
				return false, jsonPathDiagnostic(assertion.Path, "was missing")
			}
			if !jsonValueEqual(value, assertion.Expected) {
				return false, jsonPathDiagnostic(assertion.Path, "did not equal the expected value")
			}
		case JSONNotEquals:
			if !found {
				return false, jsonPathDiagnostic(assertion.Path, "was missing")
			}
			if jsonValueEqual(value, assertion.Expected) {
				return false, jsonPathDiagnostic(assertion.Path, "matched the disallowed value")
			}
		case JSONTypeIs:
			if !found {
				return false, jsonPathDiagnostic(assertion.Path, "was missing")
			}
			if actual := jsonTypeOf(value); actual != assertion.Type {
				return false, fmt.Sprintf("json assertion for path %q had type %s, expected %s", assertion.Path, actual, assertion.Type)
			}
		default:
			return false, fmt.Sprintf("json assertion for path %q has invalid operation %q", assertion.Path, assertion.Op)
		}
	}
	return true, ""
}

func jsonPathDiagnostic(path, detail string) string {
	return fmt.Sprintf("json assertion for path %q %s", path, detail)
}

func lookupJSON(root any, steps []jsonPathStep) (any, bool) {
	current := root
	for _, step := range steps {
		if step.isIndex {
			values, ok := current.([]any)
			if !ok || step.index < 0 || step.index >= len(values) {
				return nil, false
			}
			current = values[step.index]
			continue
		}
		object, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		value, ok := object[step.key]
		if !ok {
			return nil, false
		}
		current = value
	}
	return current, true
}

func jsonTypeOf(value any) JSONType {
	switch value.(type) {
	case nil:
		return JSONTypeNull
	case string:
		return JSONTypeString
	case json.Number, float64:
		return JSONTypeNumber
	case bool:
		return JSONTypeBoolean
	case map[string]any:
		return JSONTypeObject
	case []any:
		return JSONTypeArray
	default:
		return JSONType("unknown")
	}
}

func jsonValueEqual(actual any, expected JSONValue) bool {
	switch expected.Kind {
	case JSONString:
		value, ok := actual.(string)
		return ok && value == expected.String
	case JSONNumber:
		value, ok := actual.(json.Number)
		if !ok {
			return false
		}
		if !boundedJSONNumber(value.String()) || !boundedJSONNumber(expected.Number) {
			return false
		}
		got, ok := new(big.Rat).SetString(value.String())
		if !ok {
			return false
		}
		want, ok := new(big.Rat).SetString(expected.Number)
		return ok && got.Cmp(want) == 0
	case JSONBoolean:
		value, ok := actual.(bool)
		return ok && value == expected.Boolean
	case JSONNull:
		return actual == nil
	default:
		return false
	}
}

func validJSONNumber(raw string) bool {
	if !boundedJSONNumber(raw) {
		return false
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var number json.Number
	if err := decoder.Decode(&number); err != nil {
		return false
	}
	var extra any
	return errors.Is(decoder.Decode(&extra), io.EOF)
}

// boundedJSONNumber reports whether a JSON number token is short enough for
// exact big.Rat comparison. The limits keep a malicious or accidental huge
// exponent from expanding into unbounded memory.
func boundedJSONNumber(raw string) bool {
	if len(raw) > maxJSONNumberLength {
		return false
	}
	index := strings.IndexAny(raw, "eE")
	if index < 0 {
		return true
	}
	exponent := raw[index+1:]
	exponent = strings.TrimPrefix(exponent, "+")
	negative := strings.HasPrefix(exponent, "-")
	exponent = strings.TrimPrefix(exponent, "-")
	if len(exponent) > 6 {
		return false
	}
	value, err := strconv.Atoi(exponent)
	if err != nil {
		return false
	}
	if negative {
		value = -value
	}
	return value >= -maxJSONNumberExponent && value <= maxJSONNumberExponent
}
