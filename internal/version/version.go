package version

// These variables are set at build time via -ldflags.
// Do not edit them directly.
var (
	// Version is the semantic version (e.g., "v1.0.0").
	// Set via -ldflags="-X github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/version.Version=v1.0.0"
	Version = "dev"

	// Commit is the git commit SHA.
	// Set via -ldflags="-X github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/version.Commit=abc1234"
	Commit = "unknown"

	// Date is the build date in RFC3339 format.
	// Set via -ldflags="-X github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/version.Date=2024-01-15T10:30:00Z"
	Date = "unknown"

	// GoVersion is the Go version used to build the binary.
	// Set via -ldflags="-X github.com/Gokhan-Efe-Ulusoy/pulsecheck/internal/version.GoVersion=go1.23.0"
	GoVersion = "unknown"
)

// Info returns a formatted version string for the version command.
func Info() string {
	return "pulsecheck " + Version + "\n" +
		"  commit: " + Commit + "\n" +
		"  date:   " + Date + "\n" +
		"  go:     " + GoVersion
}
