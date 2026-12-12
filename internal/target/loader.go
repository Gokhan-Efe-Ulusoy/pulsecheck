package target

import (
	"bufio"
	"errors"
	"io"
	"net/url"
	"strings"
)

var (
	ErrEmptyInput        = errors.New("no valid URLs found in input")
	ErrInvalidURL        = errors.New("invalid URL format")
	ErrUnsupportedScheme = errors.New("only HTTP and HTTPS schemes are supported")
	ErrMissingHost       = errors.New("URL must have a host")
	ErrURLCredentials    = errors.New("URL must not contain a username or password")
)

type Loader struct {
	validator *Validator
}

func NewLoader() *Loader {
	return &Loader{
		validator: NewValidator(),
	}
}

func (l *Loader) LoadFromFile(reader io.Reader) ([]string, error) {
	var urls []string
	scanner := bufio.NewScanner(reader)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())

		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		if err := l.validator.Validate(line); err != nil {
			return nil, err
		}

		urls = append(urls, line)
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}

	if len(urls) == 0 {
		return nil, ErrEmptyInput
	}

	return urls, nil
}

type Validator struct{}

func NewValidator() *Validator {
	return &Validator{}
}

func (v *Validator) Validate(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ErrInvalidURL
	}

	// Check for scheme first - must be present and be http or https
	if parsed.Scheme == "" {
		return ErrInvalidURL
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ErrUnsupportedScheme
	}

	// Check for host
	if parsed.Host == "" {
		return ErrMissingHost
	}

	// Credentials in the URL would be sent as implicit HTTP Basic
	// authentication by net/http. Authentication is out of scope, so reject
	// them instead of silently sending credentials to the target.
	if parsed.User != nil {
		return ErrURLCredentials
	}

	return nil
}
