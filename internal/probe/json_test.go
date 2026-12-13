package probe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mustJSONAssertion(t *testing.T, path string, op JSONOp, exists bool, expected JSONValue, typ JSONType) JSONAssertion {
	t.Helper()
	assertion, err := NewJSONAssertion(path, op, exists, expected, typ)
	if err != nil {
		t.Fatalf("NewJSONAssertion(%q, %q): %v", path, op, err)
	}
	return assertion
}

func checkJSONBody(t *testing.T, body string, assertions ...JSONAssertion) *Result {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()

	return NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
		Checks{JSON: assertions})
}

func TestParseJSONPath(t *testing.T) {
	valid := []struct {
		path string
		keys []string
		idx  []int
	}{
		{"a", []string{"a"}, nil},
		{"a.b", []string{"a", "b"}, nil},
		{"a[0].b", []string{"a", "b"}, []int{0}},
		{"[0]", nil, []int{0}},
		{"[0][1]", nil, []int{0, 1}},
		{"data.items[2].id", []string{"data", "items", "id"}, []int{2}},
	}
	for _, tt := range valid {
		t.Run(tt.path, func(t *testing.T) {
			steps, err := ParseJSONPath(tt.path)
			if err != nil {
				t.Fatalf("ParseJSONPath: %v", err)
			}
			var keys []string
			var indexes []int
			for _, step := range steps {
				if step.isIndex {
					indexes = append(indexes, step.index)
				} else {
					keys = append(keys, step.key)
				}
			}
			if strings.Join(keys, ",") != strings.Join(tt.keys, ",") {
				t.Errorf("keys = %v, want %v", keys, tt.keys)
			}
			if len(indexes) != len(tt.idx) {
				t.Fatalf("indexes = %v, want %v", indexes, tt.idx)
			}
			for i := range indexes {
				if indexes[i] != tt.idx[i] {
					t.Errorf("index %d = %d, want %d", i, indexes[i], tt.idx[i])
				}
			}
		})
	}

	invalid := []struct {
		path string
		want string
	}{
		{"", "must not be empty"},
		{".", "empty path segment"},
		{".a", "empty path segment"},
		{"a.", "must not end with '.'"},
		{"a..b", "empty path segment"},
		{"a]", "unexpected ']'"},
		{"a[]", "must not be empty"},
		{"a[-1]", "must not be empty"},
		{"a[01]", "leading zeros"},
		{"a[0", "must end with ']'"},
		{"a[0]b", "unexpected character"},
		{"a[1000001]", "too large"},
		{strings.Repeat("a", maxJSONPathLength+1), "at most 512"},
		{strings.Repeat("a.", maxJSONPathSteps) + "a", "at most 32 segments"},
	}
	for _, tt := range invalid {
		t.Run(tt.path, func(t *testing.T) {
			if _, err := ParseJSONPath(tt.path); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ParseJSONPath(%q) = %v, want substring %q", tt.path, err, tt.want)
			}
		})
	}
}

func TestJSONAssertion_ExistsDistinguishesMissingAndNull(t *testing.T) {
	body := `{"present":null,"other":1}`
	tests := []struct {
		name   string
		path   string
		exists bool
		status string
		diag   string
	}{
		{"explicit null exists", "present", true, StatusUp, ""},
		{"missing field exists", "missing", true, StatusCheckFailed, "was missing"},
		{"present field does not exist", "other", false, StatusCheckFailed, "was present"},
		{"missing field does not exist", "missing", false, StatusUp, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := checkJSONBody(t, body, mustJSONAssertion(t, tt.path, JSONExists, tt.exists, JSONValue{}, ""))
			if result.Status != tt.status {
				t.Fatalf("Status = %q, want %q (%+v)", result.Status, tt.status, result)
			}
			if tt.diag != "" && !strings.Contains(result.Error, tt.diag) {
				t.Errorf("Error = %q, want substring %q", result.Error, tt.diag)
			}
		})
	}
}

func TestJSONAssertion_EqualsAndNotEquals(t *testing.T) {
	body := `{"name":"alice","count":2,"ratio":1.5,"enabled":true,"empty":null}`
	tests := []struct {
		name   string
		path   string
		op     JSONOp
		value  JSONValue
		status string
		diag   string
	}{
		{"string equals", "name", JSONEquals, JSONValue{Kind: JSONString, String: "alice"}, StatusUp, ""},
		{"string mismatch", "name", JSONEquals, JSONValue{Kind: JSONString, String: "bob"}, StatusCheckFailed, "did not equal"},
		{"integer equals", "count", JSONEquals, JSONValue{Kind: JSONNumber, Number: "2"}, StatusUp, ""},
		{"number trailing zero is equal", "count", JSONEquals, JSONValue{Kind: JSONNumber, Number: "2.0"}, StatusUp, ""},
		{"float equals", "ratio", JSONEquals, JSONValue{Kind: JSONNumber, Number: "1.5"}, StatusUp, ""},
		{"number mismatch", "ratio", JSONEquals, JSONValue{Kind: JSONNumber, Number: "1.6"}, StatusCheckFailed, "did not equal"},
		{"boolean equals", "enabled", JSONEquals, JSONValue{Kind: JSONBoolean, Boolean: true}, StatusUp, ""},
		{"boolean mismatch", "enabled", JSONEquals, JSONValue{Kind: JSONBoolean, Boolean: false}, StatusCheckFailed, "did not equal"},
		{"null equals", "empty", JSONEquals, JSONValue{Kind: JSONNull}, StatusUp, ""},
		{"null mismatch", "empty", JSONEquals, JSONValue{Kind: JSONString, String: ""}, StatusCheckFailed, "did not equal"},
		{"missing equals fails", "missing", JSONEquals, JSONValue{Kind: JSONString, String: "x"}, StatusCheckFailed, "was missing"},
		{"not equals passes", "name", JSONNotEquals, JSONValue{Kind: JSONString, String: "bob"}, StatusUp, ""},
		{"not equals fails", "name", JSONNotEquals, JSONValue{Kind: JSONString, String: "alice"}, StatusCheckFailed, "matched the disallowed value"},
		{"not equals missing fails", "missing", JSONNotEquals, JSONValue{Kind: JSONString, String: "x"}, StatusCheckFailed, "was missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := checkJSONBody(t, body, mustJSONAssertion(t, tt.path, tt.op, false, tt.value, ""))
			if result.Status != tt.status {
				t.Fatalf("Status = %q, want %q (%+v)", result.Status, tt.status, result)
			}
			if tt.diag != "" && !strings.Contains(result.Error, tt.diag) {
				t.Errorf("Error = %q, want substring %q", result.Error, tt.diag)
			}
		})
	}
}

func TestJSONAssertion_Types(t *testing.T) {
	body := `{"string":"x","number":1,"boolean":true,"object":{},"array":[],"null":null}`
	tests := []struct {
		path   string
		typ    JSONType
		status string
	}{
		{"string", JSONTypeString, StatusUp},
		{"number", JSONTypeNumber, StatusUp},
		{"boolean", JSONTypeBoolean, StatusUp},
		{"object", JSONTypeObject, StatusUp},
		{"array", JSONTypeArray, StatusUp},
		{"null", JSONTypeNull, StatusUp},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			result := checkJSONBody(t, body, mustJSONAssertion(t, tt.path, JSONTypeIs, false, JSONValue{}, tt.typ))
			if result.Status != tt.status {
				t.Fatalf("Status = %q, want %q (%+v)", result.Status, tt.status, result)
			}
		})
	}

	result := checkJSONBody(t, body, mustJSONAssertion(t, "string", JSONTypeIs, false, JSONValue{}, JSONTypeNumber))
	if result.Status != StatusCheckFailed {
		t.Fatalf("mismatch Status = %q, want CHECK_FAILED", result.Status)
	}
	if !strings.Contains(result.Error, "had type string, expected number") {
		t.Errorf("Error = %q, want the type diagnostic", result.Error)
	}
}

func TestJSONAssertion_NestedObjectsAndArrays(t *testing.T) {
	body := `{"data":{"items":[{"id":1},{"id":2}],"flags":[[true,false]]}}`
	assertions := []JSONAssertion{
		mustJSONAssertion(t, "data.items[0].id", JSONEquals, false, JSONValue{Kind: JSONNumber, Number: "1"}, ""),
		mustJSONAssertion(t, "data.items[1].id", JSONEquals, false, JSONValue{Kind: JSONNumber, Number: "2"}, ""),
		mustJSONAssertion(t, "data.flags[0][1]", JSONEquals, false, JSONValue{Kind: JSONBoolean, Boolean: false}, ""),
	}
	result := checkJSONBody(t, body, assertions...)
	if result.Status != StatusUp {
		t.Fatalf("Status = %q, want UP (%+v)", result.Status, result)
	}

	rootArray := checkJSONBody(t, `[{"id":7}]`,
		mustJSONAssertion(t, "[0].id", JSONEquals, false, JSONValue{Kind: JSONNumber, Number: "7"}, ""))
	if rootArray.Status != StatusUp {
		t.Fatalf("root array Status = %q, want UP (%+v)", rootArray.Status, rootArray)
	}
}

func TestJSONAssertions_MalformedBodies(t *testing.T) {
	assertion := mustJSONAssertion(t, "status", JSONExists, true, JSONValue{}, "")
	tests := []struct {
		name string
		body string
		want string
	}{
		{"empty", "", "was empty"},
		{"whitespace", "   \n", "was empty"},
		{"malformed", `{"status":`, "not valid JSON"},
		{"trailing data", `{"status":"ok"} {"extra":true}`, "trailing data"},
		{"not an object", `"string"`, "was missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := checkJSONBody(t, tt.body, assertion)
			if result.Status != StatusCheckFailed {
				t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", result.Status, result)
			}
			if !strings.Contains(result.Error, tt.want) {
				t.Errorf("Error = %q, want substring %q", result.Error, tt.want)
			}
		})
	}
}

func TestJSONAssertions_Truncation(t *testing.T) {
	body := strings.Repeat("a", MaxJSONBodyBytes+1)
	result := checkJSONBody(t, body, mustJSONAssertion(t, "status", JSONExists, true, JSONValue{}, ""))
	if result.Status != StatusCheckFailed {
		t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", result.Status, result)
	}
	if !strings.Contains(result.Error, "JSON inspection limit") {
		t.Errorf("Error = %q, want the JSON limit diagnostic", result.Error)
	}
	if !strings.Contains(result.Error, "1048576") {
		t.Errorf("Error = %q, want the byte limit", result.Error)
	}
}

func TestJSONAssertion_BoundedNumberComparison(t *testing.T) {
	body := `{"small":2,"huge":1e100000,"long":` + strings.Repeat("9", maxJSONNumberLength+1) + `}`
	assertions := []JSONAssertion{
		mustJSONAssertion(t, "small", JSONEquals, false, JSONValue{Kind: JSONNumber, Number: "2.0"}, ""),
		mustJSONAssertion(t, "huge", JSONEquals, false, JSONValue{Kind: JSONNumber, Number: "1"}, ""),
		mustJSONAssertion(t, "long", JSONEquals, false, JSONValue{Kind: JSONNumber, Number: "9"}, ""),
	}
	result := checkJSONBody(t, body, assertions...)
	if result.Status != StatusCheckFailed {
		t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", result.Status, result)
	}
	if !strings.Contains(result.Error, "did not equal") {
		t.Errorf("Error = %q, want a safe mismatch diagnostic", result.Error)
	}
}

func TestJSONAssertions_DoNotLeakValues(t *testing.T) {
	const (
		responseSecret = "SECRET_RESPONSE_VALUE_123"
		expectedSecret = "SECRET_EXPECTED_VALUE_456"
	)
	assertion := mustJSONAssertion(t, "status", JSONEquals, false,
		JSONValue{Kind: JSONString, String: expectedSecret}, "")
	result := checkJSONBody(t, `{"status":"`+responseSecret+`"}`, assertion)
	if result.Status != StatusCheckFailed {
		t.Fatalf("Status = %q, want CHECK_FAILED", result.Status)
	}
	if strings.Contains(result.Error, responseSecret) || strings.Contains(result.Error, expectedSecret) {
		t.Errorf("Error = %q leaked a response or expected value", result.Error)
	}
	if !strings.Contains(result.Error, "did not equal the expected value") {
		t.Errorf("Error = %q, want the safe equality diagnostic", result.Error)
	}

	malformed := checkJSONBody(t, responseSecret, assertion)
	if strings.Contains(malformed.Error, responseSecret) {
		t.Errorf("malformed-body Error = %q leaked response content", malformed.Error)
	}
}

func TestJSONAssertions_CombinedWithBodyContains(t *testing.T) {
	t.Run("both pass with a body larger than the text prefix", func(t *testing.T) {
		padding := strings.Repeat("a", 70*1024)
		body := `{"note":"healthy","pad":"` + padding + `","status":"ok"}`
		assertions := []JSONAssertion{
			mustJSONAssertion(t, "status", JSONEquals, false, JSONValue{Kind: JSONString, String: "ok"}, ""),
		}
		result := checkJSONBody(t, body, assertions...)
		if result.Status != StatusUp {
			t.Fatalf("JSON-only Status = %q, want UP (%+v)", result.Status, result)
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		}))
		defer server.Close()
		result = NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0,
			Checks{BodyContains: "healthy", JSON: assertions})
		if result.Status != StatusUp {
			t.Fatalf("combined Status = %q, want UP (%+v)", result.Status, result)
		}
	})

	t.Run("body text beyond the text prefix fails before JSON", func(t *testing.T) {
		padding := strings.Repeat("a", 70*1024)
		body := `{"pad":"` + padding + `","status":"healthy"}`
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		}))
		defer server.Close()

		result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 0, Checks{
			BodyContains: "healthy",
			JSON: []JSONAssertion{
				mustJSONAssertion(t, "status", JSONEquals, false, JSONValue{Kind: JSONString, String: "healthy"}, ""),
			},
		})
		if result.Status != StatusCheckFailed {
			t.Fatalf("Status = %q, want CHECK_FAILED (%+v)", result.Status, result)
		}
		if !strings.Contains(result.Error, "truncated") {
			t.Errorf("Error = %q, want the body-text truncation diagnostic", result.Error)
		}
	})
}

func TestJSONAssertions_NoRetryOnFailure(t *testing.T) {
	var hits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"down"}`))
	}))
	defer server.Close()

	result := NewProbe(5*time.Second).CheckWith(context.Background(), server.URL, 3, Checks{
		JSON: []JSONAssertion{
			mustJSONAssertion(t, "status", JSONEquals, false, JSONValue{Kind: JSONString, String: "ok"}, ""),
		},
	})
	if result.Status != StatusCheckFailed {
		t.Fatalf("Status = %q, want CHECK_FAILED", result.Status)
	}
	if result.Attempts != 1 {
		t.Errorf("Attempts = %d, want 1", result.Attempts)
	}
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Errorf("server hits = %d, want 1", got)
	}
}

func TestJSONAssertion_Validate(t *testing.T) {
	tests := []struct {
		name      string
		assertion JSONAssertion
		want      string
	}{
		{"valid exists", JSONAssertion{Path: "a", Op: JSONExists, Exists: true}, ""},
		{"empty path", JSONAssertion{Path: "", Op: JSONExists}, "must not be empty"},
		{"invalid op", JSONAssertion{Path: "a", Op: "matches"}, "invalid operation"},
		{"invalid expected kind", JSONAssertion{Path: "a", Op: JSONEquals, Expected: JSONValue{Kind: "object"}}, "not supported"},
		{"invalid number", JSONAssertion{Path: "a", Op: JSONEquals, Expected: JSONValue{Kind: JSONNumber, Number: "01"}}, "invalid"},
		{"invalid type", JSONAssertion{Path: "a", Op: JSONTypeIs, Type: "integer"}, "not supported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.assertion.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate() = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestJSONValue_Validate(t *testing.T) {
	tests := []struct {
		value JSONValue
		ok    bool
	}{
		{JSONValue{Kind: JSONString, String: "x"}, true},
		{JSONValue{Kind: JSONNumber, Number: "-12.5e3"}, true},
		{JSONValue{Kind: JSONNumber, Number: "1e10001"}, false},
		{JSONValue{Kind: JSONNumber, Number: strings.Repeat("1", maxJSONNumberLength+1)}, false},
		{JSONValue{Kind: JSONNumber, Number: "1/2"}, false},
		{JSONValue{Kind: JSONNumber, Number: "true"}, false},
		{JSONValue{Kind: JSONBoolean, Boolean: true}, true},
		{JSONValue{Kind: JSONNull}, true},
		{JSONValue{}, false},
		{JSONValue{Kind: "array"}, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.value.Kind), func(t *testing.T) {
			err := tt.value.Validate()
			if (err == nil) != tt.ok {
				t.Errorf("Validate() = %v, want ok=%v", err, tt.ok)
			}
		})
	}
}

func TestJSONTypeOf(t *testing.T) {
	decoder := json.NewDecoder(strings.NewReader(`{"s":"x","n":1,"b":true,"o":{},"a":[],"z":null}`))
	decoder.UseNumber()
	var root map[string]any
	if err := decoder.Decode(&root); err != nil {
		t.Fatal(err)
	}
	want := map[string]JSONType{
		"s": JSONTypeString,
		"n": JSONTypeNumber,
		"b": JSONTypeBoolean,
		"o": JSONTypeObject,
		"a": JSONTypeArray,
		"z": JSONTypeNull,
	}
	for key, typ := range want {
		if got := jsonTypeOf(root[key]); got != typ {
			t.Errorf("jsonTypeOf(%q) = %q, want %q", key, got, typ)
		}
	}
}
