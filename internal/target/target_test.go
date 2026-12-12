package target

import (
	"strings"
	"testing"
)

func TestLoader_LoadFromFile(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantURLs    []string
		wantErr     bool
		errContains string
	}{
		{
			name: "valid URLs with comments and empty lines",
			input: `# Comment
https://example.com

https://google.com
# Another comment
https://github.com
`,
			wantURLs: []string{
				"https://example.com",
				"https://google.com",
				"https://github.com",
			},
			wantErr: false,
		},
		{
			name: "only comments and empty lines",
			input: `# Comment 1

# Comment 2
`,
			wantURLs:    nil,
			wantErr:     true,
			errContains: "no valid URLs found",
		},
		{
			name:        "invalid URL format",
			input:       `not-a-url`,
			wantURLs:    nil,
			wantErr:     true,
			errContains: "invalid URL format",
		},
		{
			name:        "unsupported scheme",
			input:       `ftp://example.com`,
			wantURLs:    nil,
			wantErr:     true,
			errContains: "only HTTP and HTTPS schemes are supported",
		},
		{
			name:        "missing host",
			input:       `https://`,
			wantURLs:    nil,
			wantErr:     true,
			errContains: "URL must have a host",
		},
		{
			name:        "credentials in URL rejected",
			input:       `https://user:pass@example.com/health`,
			wantURLs:    nil,
			wantErr:     true,
			errContains: "URL must not contain a username or password",
		},
		{
			name: "trailing whitespace trimmed",
			input: `https://example.com   
https://google.com   `,
			wantURLs: []string{
				"https://example.com",
				"https://google.com",
			},
			wantErr: false,
		},
		{
			name:     "http scheme valid",
			input:    `http://example.com`,
			wantURLs: []string{"http://example.com"},
			wantErr:  false,
		},
		{
			name:     "https scheme valid",
			input:    `https://example.com`,
			wantURLs: []string{"https://example.com"},
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			loader := NewLoader()
			urls, err := loader.LoadFromFile(strings.NewReader(tt.input))

			if (err != nil) != tt.wantErr {
				t.Errorf("LoadFromFile() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if tt.wantErr && tt.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("LoadFromFile() error = %v, want error containing %q", err, tt.errContains)
				}
			}

			if !tt.wantErr {
				if len(urls) != len(tt.wantURLs) {
					t.Errorf("LoadFromFile() returned %d URLs, want %d", len(urls), len(tt.wantURLs))
				}
				for i, url := range urls {
					if url != tt.wantURLs[i] {
						t.Errorf("LoadFromFile() URL[%d] = %q, want %q", i, url, tt.wantURLs[i])
					}
				}
			}
		})
	}
}

func TestValidator_Validate(t *testing.T) {
	validator := NewValidator()

	tests := []struct {
		name        string
		url         string
		wantErr     bool
		errContains string
	}{
		{"valid https", "https://example.com", false, ""},
		{"valid http", "http://example.com", false, ""},
		{"valid with path", "https://example.com/path", false, ""},
		{"valid with query", "https://example.com?query=1", false, ""},
		{"valid with port", "https://example.com:8080", false, ""},
		{"invalid format", "not-a-url", true, "invalid URL format"},
		{"ftp scheme", "ftp://example.com", true, "only HTTP and HTTPS schemes are supported"},
		{"missing scheme", "example.com", true, "invalid URL format"},
		{"missing host", "https://", true, "URL must have a host"},
		{"userinfo with password", "https://user:pass@example.com/health", true, "URL must not contain a username or password"},
		{"userinfo without password", "https://user@example.com/health", true, "URL must not contain a username or password"},
		{"empty userinfo", "https://@example.com/health", true, "URL must not contain a username or password"},
		{"javascript scheme", "javascript:alert(1)", true, "only HTTP and HTTPS schemes are supported"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validator.Validate(tt.url)
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if tt.wantErr && tt.errContains != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("Validate() error = %v, want error containing %q", err, tt.errContains)
				}
			}
		})
	}
}
