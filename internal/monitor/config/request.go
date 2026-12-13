package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/probe"
)

var envVarNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// resolveEnvReference resolves an "env:NAME" reference to the value of the
// named environment variable. Any other value is returned unchanged. Errors
// name the field and the variable but never include the resolved value.
func resolveEnvReference(field, value string) (string, error) {
	if !strings.HasPrefix(value, "env:") {
		return value, nil
	}
	name := strings.TrimPrefix(value, "env:")
	if name == "" {
		return "", fmt.Errorf("%s: env reference must name an environment variable", field)
	}
	if !envVarNamePattern.MatchString(name) {
		return "", fmt.Errorf("%s: environment variable name %q is invalid", field, name)
	}
	resolved, ok := os.LookupEnv(name)
	if !ok || resolved == "" {
		return "", fmt.Errorf("%s: environment variable %s is not set or is empty", field, name)
	}
	return resolved, nil
}

// requestHeaders decodes the custom request-header mapping. Values may use an
// "env:NAME" reference so API keys do not have to be stored in the YAML file.
type requestHeaders struct {
	entries []probe.RequestHeader
	set     bool
}

func (h *requestHeaders) UnmarshalYAML(node *yaml.Node) error {
	h.set = true
	if node.Kind != yaml.MappingNode {
		return errors.New("request_headers must be a mapping of header names to values")
	}
	if len(node.Content)/2 > probe.MaxRequestHeaders {
		return fmt.Errorf("request_headers must contain at most %d headers", probe.MaxRequestHeaders)
	}

	seen := make(map[string]struct{}, len(node.Content)/2)
	entries := make([]probe.RequestHeader, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		nameNode, valueNode := node.Content[i], node.Content[i+1]
		if nameNode.Kind != yaml.ScalarNode || nameNode.Tag != "!!str" {
			return errors.New("request header names must be strings")
		}
		name := nameNode.Value
		if err := probe.ValidateHeaderName(name); err != nil {
			return err
		}
		canonical := strings.ToLower(name)
		if _, ok := seen[canonical]; ok {
			return fmt.Errorf("request_headers contains duplicate header %q (names are case-insensitive)", name)
		}
		seen[canonical] = struct{}{}

		if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!str" {
			return fmt.Errorf("request header %q value must be a string", name)
		}
		value, err := resolveEnvReference("request_headers."+name, valueNode.Value)
		if err != nil {
			return err
		}
		if err := probe.ValidateRequestHeader(name, value); err != nil {
			return err
		}
		entries = append(entries, probe.RequestHeader{Name: name, Value: value})
	}
	h.entries = entries
	return nil
}

// requestBody decodes a literal request body. Only strings are accepted so
// bytes are never inferred or re-encoded from a YAML mapping or sequence.
type requestBody struct {
	value string
	set   bool
}

func (b *requestBody) UnmarshalYAML(node *yaml.Node) error {
	b.set = true
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return errors.New("body must be a string; use a YAML block scalar (|) for multi-line content")
	}
	if len(node.Value) > probe.MaxRequestBodyBytes {
		return fmt.Errorf("body must be at most %d bytes", probe.MaxRequestBodyBytes)
	}
	b.value = node.Value
	return nil
}

// rawAuth is the YAML form of request authentication. Secret fields may use
// "env:NAME"; the resolved values never appear in validation errors.
type rawAuth struct {
	Type     *string `yaml:"type"`
	Username *string `yaml:"username"`
	Password *string `yaml:"password"`
	Token    *string `yaml:"token"`
}

func (a *rawAuth) toAuth() (probe.Auth, error) {
	var auth probe.Auth
	if a == nil {
		return auth, nil
	}
	if a.Type == nil {
		return auth, errors.New("auth.type is required (want basic or bearer)")
	}

	kind := probe.AuthKind(strings.ToLower(strings.TrimSpace(*a.Type)))
	switch kind {
	case probe.AuthBasic, probe.AuthBearer:
	default:
		return auth, fmt.Errorf("auth.type %q is not supported (want basic or bearer)", *a.Type)
	}
	auth.Kind = kind

	resolve := func(field string, source *string, destination *string) error {
		if source == nil {
			return nil
		}
		value, err := resolveEnvReference("auth."+field, *source)
		if err != nil {
			return err
		}
		*destination = value
		return nil
	}
	if err := resolve("username", a.Username, &auth.Username); err != nil {
		return probe.Auth{}, err
	}
	if err := resolve("password", a.Password, &auth.Password); err != nil {
		return probe.Auth{}, err
	}
	if err := resolve("token", a.Token, &auth.Token); err != nil {
		return probe.Auth{}, err
	}
	if err := auth.Validate(); err != nil {
		return probe.Auth{}, err
	}
	return auth, nil
}

// requestSpecFromRaw builds and validates the shared request specification for
// one monitor. Method names are accepted case-insensitively and normalised to
// their canonical upper-case form; no other request field is transformed.
func requestSpecFromRaw(m rawMonitor) (probe.RequestSpec, error) {
	var spec probe.RequestSpec

	if m.Method != nil {
		method := strings.ToUpper(strings.TrimSpace(*m.Method))
		if method == "" {
			return spec, errors.New("method must not be empty")
		}
		spec.Method = method
	}
	if m.RequestHeaders.set {
		spec.Headers = m.RequestHeaders.entries
	}
	if m.Body.set {
		spec.HasBody = true
		spec.Body = []byte(m.Body.value)
	}
	if m.ContentType != nil {
		if strings.TrimSpace(*m.ContentType) == "" {
			return spec, errors.New("content_type must not be empty")
		}
		spec.ContentType = *m.ContentType
	}
	if m.Auth != nil {
		auth, err := m.Auth.toAuth()
		if err != nil {
			return spec, err
		}
		spec.Auth = auth
	}
	if err := spec.Validate(); err != nil {
		return spec, err
	}
	return spec, nil
}

// jsonAssertions decodes the deterministic JSON assertion list. Exactly one
// operation selector is allowed per assertion.
type jsonAssertions struct {
	entries []probe.JSONAssertion
	set     bool
}

func (j *jsonAssertions) UnmarshalYAML(node *yaml.Node) error {
	j.set = true
	if node.Kind != yaml.SequenceNode {
		return errors.New("json must be a list of assertions")
	}
	if len(node.Content) == 0 {
		return errors.New("json must not be empty when set")
	}
	if len(node.Content) > probe.MaxJSONAssertions {
		return fmt.Errorf("json must contain at most %d assertions", probe.MaxJSONAssertions)
	}

	entries := make([]probe.JSONAssertion, 0, len(node.Content))
	for i, item := range node.Content {
		assertion, err := decodeJSONAssertion(item)
		if err != nil {
			return fmt.Errorf("json[%d]: %w", i, err)
		}
		entries = append(entries, assertion)
	}
	j.entries = entries
	return nil
}

func decodeJSONAssertion(node *yaml.Node) (probe.JSONAssertion, error) {
	if node.Kind != yaml.MappingNode {
		return probe.JSONAssertion{}, errors.New("assertion must be a mapping")
	}

	var (
		path      string
		hasPath   bool
		exists    *bool
		equals    *probe.JSONValue
		notEquals *probe.JSONValue
		typ       *probe.JSONType
	)
	seen := make(map[string]struct{}, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode, valueNode := node.Content[i], node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" {
			return probe.JSONAssertion{}, errors.New("assertion field names must be strings")
		}
		key := keyNode.Value
		if _, ok := seen[key]; ok {
			return probe.JSONAssertion{}, fmt.Errorf("duplicate field %q", key)
		}
		seen[key] = struct{}{}

		switch key {
		case "path":
			if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!str" {
				return probe.JSONAssertion{}, errors.New("path must be a string")
			}
			path = valueNode.Value
			hasPath = true
		case "exists":
			if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!bool" {
				return probe.JSONAssertion{}, errors.New("exists must be true or false")
			}
			value, err := strconv.ParseBool(valueNode.Value)
			if err != nil {
				return probe.JSONAssertion{}, errors.New("exists must be true or false")
			}
			exists = &value
		case "equals", "not_equals":
			value, err := decodeJSONValue(valueNode)
			if err != nil {
				return probe.JSONAssertion{}, fmt.Errorf("%s: %w", key, err)
			}
			if key == "equals" {
				equals = &value
			} else {
				notEquals = &value
			}
		case "type":
			if valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!str" {
				return probe.JSONAssertion{}, errors.New("type must be one of string, number, boolean, object, array, or null")
			}
			value := probe.JSONType(valueNode.Value)
			typ = &value
		default:
			return probe.JSONAssertion{}, fmt.Errorf("unknown assertion field %q (want path, exists, equals, not_equals, or type)", key)
		}
	}
	if !hasPath {
		return probe.JSONAssertion{}, errors.New("path is required")
	}

	selectors := 0
	for _, configured := range []bool{exists != nil, equals != nil, notEquals != nil, typ != nil} {
		if configured {
			selectors++
		}
	}
	switch selectors {
	case 0:
		return probe.JSONAssertion{}, errors.New("one of exists, equals, not_equals, or type is required")
	case 1:
	default:
		return probe.JSONAssertion{}, errors.New("only one of exists, equals, not_equals, or type may be set")
	}

	var (
		op       probe.JSONOp
		existsIn bool
		expected probe.JSONValue
		typeName probe.JSONType
	)
	switch {
	case exists != nil:
		op = probe.JSONExists
		existsIn = *exists
	case equals != nil:
		op = probe.JSONEquals
		expected = *equals
	case notEquals != nil:
		op = probe.JSONNotEquals
		expected = *notEquals
	case typ != nil:
		op = probe.JSONTypeIs
		typeName = *typ
	}
	return probe.NewJSONAssertion(path, op, existsIn, expected, typeName)
}

// decodeJSONValue converts one YAML scalar into an expected JSON value.
// Mappings and sequences are rejected: assertions target one scalar path at a
// time, which keeps comparison deterministic.
func decodeJSONValue(node *yaml.Node) (probe.JSONValue, error) {
	if node.Kind != yaml.ScalarNode {
		return probe.JSONValue{}, errors.New("expected value must be a string, number, boolean, or null")
	}
	switch node.Tag {
	case "!!str":
		return probe.JSONValue{Kind: probe.JSONString, String: node.Value}, nil
	case "!!int", "!!float":
		return probe.JSONValue{Kind: probe.JSONNumber, Number: node.Value}, nil
	case "!!bool":
		value, err := strconv.ParseBool(node.Value)
		if err != nil {
			return probe.JSONValue{}, errors.New("boolean expected value must be true or false")
		}
		return probe.JSONValue{Kind: probe.JSONBoolean, Boolean: value}, nil
	case "!!null":
		return probe.JSONValue{Kind: probe.JSONNull}, nil
	default:
		return probe.JSONValue{}, errors.New("expected value must be a string, number, boolean, or null")
	}
}
