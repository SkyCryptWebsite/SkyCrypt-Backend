package security

import (
	"net/url"
	"os"
	"strings"
)

const redactedValue = "[REDACTED]"

func RedactString(value string) string {
	key := strings.TrimSpace(os.Getenv("HYPIXEL_API_KEY"))
	if key == "" {
		return value
	}
	return strings.ReplaceAll(value, key, redactedValue)
}

func RedactURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "[REDACTED INVALID URL]"
	}
	query := parsed.Query()
	for key := range query {
		switch strings.ToLower(key) {
		case "key", "api_key", "apikey", "token":
			query.Set(key, "REDACTED")
		}
	}
	parsed.RawQuery = query.Encode()
	return RedactString(parsed.String())
}

func RedactError(err error) error {
	if err == nil {
		return nil
	}
	return redactedError{err: err}
}

type redactedError struct {
	err error
}

func (err redactedError) Error() string {
	return RedactString(err.err.Error())
}

func (err redactedError) Unwrap() error {
	return err.err
}
