package security

import (
	"strings"
	"testing"
)

func TestRedactURL(t *testing.T) {
	got := RedactURL("https://api.hypixel.net/v2/player?key=secret&uuid=abc")
	if strings.Contains(got, "secret") {
		t.Fatalf("RedactURL leaked secret: %s", got)
	}
	if !strings.Contains(got, "key=REDACTED") {
		t.Fatalf("RedactURL did not redact key: %s", got)
	}
}
