package telemetry

import (
	"context"
	"encoding/json"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

const (
	redacted = "[REDACTED]"
	// maxValueLength keeps one record from growing with whatever was logged; a stack trace fits.
	maxValueLength = 8 << 10
	// Shorter values, such as a development password, would match ordinary words.
	minSecretLength = 6
)

var secretVariables = []string{
	"HYPIXEL_API_KEY", "SERVER_API_TOKEN", "HYPERDX_API_KEY", "DISCORD_WEBHOOK", "REDIS_PASSWORD",
	"DATABASE_URL", "WRAPPED_DATABASE_URL",
}

// secrets are the configured credentials. Init loads them before anything is exported.
var secrets atomic.Pointer[[]string]

func loadSecrets() {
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
}

// secretPattern finds credentials that aren't in our configuration, such as a visitor's API key: hashed Redis keys,
// query parameters and headers, webhook URLs and passwords in connection URLs. What the groups match is kept.
var secretPattern = regexp.MustCompile(`(?i)(apikey:verify:)[0-9a-f]+` +
	`|(/api/webhooks/)[^\s"']+` +
	`|(://[^:/@\s]*:)[^@/\s]+(?P<at>@)` +
	`|(\b(?:set-cookie|cookie|authorization)["']?\s?[=:]).+` +
	`|(\b(?:(?:x-)?api[-_]?(?:key|token)["']?\s?[=:]|(?:password|secret)["']?\s?[=:]|(?:key|token)=)\s?["']?)[^&\s"',;)}\]]+`)

var ipPattern = regexp.MustCompile(`(?i)\b\d{1,3}(?:\.\d{1,3}){3}\b|[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){2,7}`)

// scrub returns a redacted copy of s that is safe to keep: Fiber's strings are only valid during their request, and
// one string of invalid UTF-8 would make the collector refuse the whole batch.
func scrub(s string) string {
	if len(s) > maxValueLength {
		s = s[:maxValueLength]
	}
	if utf8.ValidString(s) {
		s = strings.Clone(s)
	} else {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if known := secrets.Load(); known != nil {
		for _, secret := range *known {
			s = strings.ReplaceAll(s, secret, redacted)
		}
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

// scrubIPs hides visitors' addresses in free text. Private ones stay: they are our own services.
func scrubIPs(s string) string {
	if strings.Count(s, ".") < 3 && strings.Count(s, ":") < 2 {
		return s
	}
	return ipPattern.ReplaceAllStringFunc(s, func(match string) string {
		addr, err := netip.ParseAddr(match)
		if err != nil || !addr.IsGlobalUnicast() || addr.IsPrivate() {
			return match
		}
		return "[IP]"
	})
}

// redactor is the one place every exported log record passes through, before it is queued.
type redactor struct{}

func (redactor) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }
func (redactor) Shutdown(context.Context) error                         { return nil }
func (redactor) ForceFlush(context.Context) error                       { return nil }

func (redactor) OnEmit(_ context.Context, record *sdklog.Record) error {
	record.SetBody(attribute.StringValue(scrubIPs(scrub(record.Body().AsString()))))
	attrs := make([]attribute.KeyValue, 0, record.AttributesLen())
	record.WalkAttributes(func(kv attribute.KeyValue) bool {
		if kv.Key != "ip" {
			attrs = append(attrs, scrubAttribute(kv))
		}
		return true
	})
	record.SetAttributes(attrs...)
	return nil
}

func scrubAttribute(kv attribute.KeyValue) attribute.KeyValue {
	kv.Key = attribute.Key(strings.Clone(string(kv.Key)))
	switch kv.Value.Type() {
	case attribute.BOOL, attribute.INT64, attribute.FLOAT64, attribute.BOOLSLICE, attribute.INT64SLICE, attribute.FLOAT64SLICE:
		return kv
	case attribute.STRING:
		value := scrub(kv.Value.AsString())
		if strings.Contains(string(kv.Key), "error") || kv.Key == "exception.message" {
			value = scrubIPs(value)
		}
		return kv.Key.String(value)
	default:
		// Lists and maps are rare; ClickHouse stores attributes as text anyway.
		return kv.Key.String(scrub(kv.Value.String()))
	}
}

// text is a redacted string attribute.
func text(key, value string) attribute.KeyValue { return attribute.String(key, scrub(value)) }
