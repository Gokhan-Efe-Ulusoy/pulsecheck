package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// captureVersion runs main with the given argument list and returns whatever it
// wrote to stdout. It only supports the version paths, which return instead of
// calling os.Exit.
func captureVersion(t *testing.T, args []string) string {
	t.Helper()

	oldArgs := os.Args
	defer func() { os.Args = oldArgs }()
	os.Args = args

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}

	oldStdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = oldStdout }()

	done := make(chan struct{})
	go func() {
		main()
		close(done)
	}()

	<-done
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}
	os.Stdout = oldStdout

	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatalf("read captured output: %v", err)
	}
	return buf.String()
}

func TestVersionForms(t *testing.T) {
	for _, arg := range []string{"version", "--version", "-version"} {
		t.Run(arg, func(t *testing.T) {
			output := captureVersion(t, []string{"pulsecheck", arg})

			for _, want := range []string{"pulsecheck ", "commit:", "date:", "go:"} {
				if !strings.Contains(output, want) {
					t.Errorf("version output for %q missing %q: %q", arg, want, output)
				}
			}
		})
	}
}
