package target

import (
	"strings"
	"testing"
)

// FuzzValidator_Validate asserts that URL validation never panics on arbitrary
// input. The seed corpus doubles as ordinary unit-test cases.
func FuzzValidator_Validate(f *testing.F) {
	seeds := []string{
		"https://example.com",
		"http://example.com/path?q=1",
		"ftp://example.com",
		"not-a-url",
		"https://",
		"",
		"javascript:alert(1)",
		"https://example.com:8080",
		"HTTPS://EXAMPLE.COM",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	v := NewValidator()
	f.Fuzz(func(t *testing.T, raw string) {
		// Must not panic for any input.
		_ = v.Validate(raw)
	})
}

// FuzzLoader_LoadFromFile asserts that parsing arbitrary input never panics.
func FuzzLoader_LoadFromFile(f *testing.F) {
	f.Add("https://example.com\n# comment\n\nhttp://example.org\n")
	f.Add("not-a-url")
	f.Add("")
	f.Add("# only comments\n")

	l := NewLoader()
	f.Fuzz(func(t *testing.T, input string) {
		_, _ = l.LoadFromFile(strings.NewReader(input))
	})
}
