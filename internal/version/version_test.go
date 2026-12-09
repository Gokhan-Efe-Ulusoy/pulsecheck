package version

import (
	"strings"
	"testing"
)

func TestInfoIncludesAllMetadata(t *testing.T) {
	out := Info()

	for _, want := range []string{Version, Commit, Date, GoVersion, "commit:", "date:", "go:"} {
		if !strings.Contains(out, want) {
			t.Errorf("Info() missing %q:\n%s", want, out)
		}
	}
}

func TestDefaultsAreNonEmpty(t *testing.T) {
	// Development builds must still report something meaningful rather than
	// blank fields.
	for name, value := range map[string]string{
		"Version":   Version,
		"Commit":    Commit,
		"Date":      Date,
		"GoVersion": GoVersion,
	} {
		if value == "" {
			t.Errorf("%s must have a non-empty development default", name)
		}
	}
}
