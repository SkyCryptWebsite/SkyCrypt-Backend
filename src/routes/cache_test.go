package routes

import (
	"context"
	"testing"
)

func TestCacheJSONBypassesCacheInDevelopment(t *testing.T) {
	t.Setenv("DEV", "true")
	out, err := cacheJSON(context.Background(), responseCacheKey("stats", "development-ram-write"), map[string]bool{"computed": true}, 60)
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Body) != `{"computed":true}` {
		t.Fatalf("body = %q, want computed JSON response", out.Body)
	}
	if out.Cache != "bypass" {
		t.Fatalf("cache header = %q, want %q", out.Cache, "bypass")
	}
}
