package telemetry

import (
	"context"
	"net/netip"
	"regexp"
	"skycrypt/src/security"
	"strings"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

// maxValueLength keeps one record from growing with whatever was logged; a stack trace fits.
const maxValueLength = 8 << 10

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
	return security.RedactString(s)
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
