package security

import (
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
)

const (
	redacted = "[REDACTED]"
	// Shorter values, such as a development password, would match ordinary words.
	minSecretLength = 6
)

var secretVariables = []string{
	"HYPIXEL_API_KEY", "SERVER_API_TOKEN", "HYPERDX_API_KEY", "DISCORD_WEBHOOK", "REDIS_PASSWORD",
	"DATABASE_URL", "WRAPPED_DATABASE_URL",
}

// secrets are the configured credentials, read on first use: .env is loaded after this package.
var secrets atomic.Pointer[[]string]

// LoadSecrets reads the configured credentials again.
func LoadSecrets() []string {
	var found []string
	add := func(value string) {
		if value = strings.TrimSpace(value); len(value) >= minSecretLength {
			found = append(found, value)
		}
	}
	for _, name := range secretVariables {
		value := os.Getenv(name)
		add(value)
		if parsed, err := url.Parse(value); err == nil && parsed.User != nil {
			password, _ := parsed.User.Password()
			add(password)
		}
	}
	var partners []struct{ Key string }
	if json.Unmarshal([]byte(os.Getenv("HYPIXEL_DATA_SYNC")), &partners) == nil {
		for _, partner := range partners {
			add(partner.Key)
		}
	}
	secrets.Store(&found)
	return found
}

// secretPattern finds credentials that aren't in our configuration, such as a visitor's API key: hashed Redis keys,
// query parameters and headers, webhook URLs and passwords in connection URLs. What the groups match is kept.
var secretPattern = regexp.MustCompile(`(?i)(apikey:verify:)[0-9a-f]+` +
	`|(/api/webhooks/)[^\s"']+` +
	`|(://[^:/@\s]*:)[^@/\s]+(?P<at>@)` +
	`|(\b(?:set-cookie|cookie|authorization)["']?\s?[=:]).+` +
	`|(\b(?:(?:x-)?api[-_]?(?:key|token)["']?\s?[=:]|(?:password|secret)["']?\s?[=:]|(?:key|token)=)\s?["']?)[^&\s"',;)}\]]+`)

// RedactString hides our own credentials and anything else that looks like one.
func RedactString(s string) string {
	var known []string
	if loaded := secrets.Load(); loaded != nil {
		known = *loaded
	} else {
		known = LoadSecrets()
	}
	for _, secret := range known {
		s = strings.ReplaceAll(s, secret, redacted)
	}
	if mayHoldSecret(s) {
		s = secretPattern.ReplaceAllString(s, "${1}${2}${3}${5}${6}"+redacted+"${at}")
	}
	return s
}

// mayHoldSecret rules out most values cheaply: secretPattern takes several microseconds, for every logged string.
func mayHoldSecret(s string) bool {
	if !strings.ContainsAny(s, "=:/") {
		return false
	}
	lower := strings.ToLower(s)
	for _, hint := range []string{"://", "/webhooks/", "key", "token", "password", "secret", "authorization", "cookie"} {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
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
