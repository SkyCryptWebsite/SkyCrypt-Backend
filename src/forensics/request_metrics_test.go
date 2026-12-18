package forensics

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
)

func TestClassifyCacheStatus(t *testing.T) {
	tests := []struct {
		name      string
		hits      int
		misses    int
		httpCalls int
		want      string
	}{
		{name: "all hits", hits: 3, want: "all_cached"},
		{name: "hit and miss", hits: 2, misses: 1, want: "mixed"},
		{name: "hit and upstream", hits: 2, httpCalls: 1, want: "mixed"},
		{name: "miss only", misses: 1, want: "cold"},
		{name: "no cache", want: "not_cacheable"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyCacheStatus(tt.hits, tt.misses, tt.httpCalls); got != tt.want {
				t.Fatalf("classifyCacheStatus() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRequestMetricsConcurrentRecordingAndRepeatedDependencies(t *testing.T) {
	metrics := NewRequestMetrics("req-1", "GET", "/api/test")
	ctx := WithRequestMetrics(context.Background(), metrics)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			RecordRedisDependency(ctx, "GET", "username:abc", "hit", time.Millisecond, nil)
		}()
	}
	wg.Wait()

	summary := FinalizeRequestMetrics(ctx, 200, 25*time.Millisecond, 128, 64)
	if summary.CacheStatus != "all_cached" {
		t.Fatalf("CacheStatus = %q, want all_cached", summary.CacheStatus)
	}
	if summary.RedisCalls != 100 || summary.CacheHits != 100 {
		t.Fatalf("RedisCalls/CacheHits = %d/%d, want 100/100", summary.RedisCalls, summary.CacheHits)
	}
	if len(summary.RepeatedDependencies) != 1 {
		t.Fatalf("RepeatedDependencies len = %d, want 1", len(summary.RepeatedDependencies))
	}
	repeated := summary.RepeatedDependencies[0]
	if repeated.Kind != "redis" || repeated.Operation != "GET" || repeated.Name != "username" || repeated.Count != 100 {
		t.Fatalf("unexpected repeated dependency: %+v", repeated)
	}
}

func TestDashboardParsesForensicSummariesAndLegacyLogs(t *testing.T) {
	tmp := t.TempDir()
	previousWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(previousWD)
	})

	if err := os.MkdirAll("logs", 0755); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Format(time.RFC3339Nano)
	lines := []map[string]interface{}{
		{
			"level": "info", "timestamp": now, "msg": "forensic_request_summary",
			"request_id": "req-1", "method": "GET", "path": "/api/stats/ducky/Kiwi", "route": "/api/stats/:uuid/:profileId",
			"cache_status": "all_cached", "status_code": 200, "duration_ms": 20, "response_size": 100,
			"response_cache_status": "redis", "response_cache_endpoint": "stats",
			"cache_hits": 3, "cache_misses": 0, "redis_calls": 3, "redis_ms": 5.0,
			"dependencies": []DependencySummary{
				{Kind: "redis", Operation: "GET", Name: "profiles", Count: 3, TotalMs: 5, AvgMs: 1.6},
			},
			"repeated_dependencies": []RepeatedDependency{
				{Kind: "redis", Operation: "GET", Name: "profiles", Count: 3, TotalMs: 5, AvgMs: 1.6, Suggestion: "memoize"},
			},
		},
		{
			"level": "info", "timestamp": now, "msg": "forensic_request_summary",
			"request_id": "req-2", "method": "GET", "path": "/api/stats/ducky/Kiwi", "route": "/api/stats/:uuid/:profileId",
			"cache_status": "cold", "status_code": 200, "duration_ms": 120, "response_size": 100,
			"response_cache_status": "cold", "response_cache_endpoint": "stats",
			"cache_hits": 0, "cache_misses": 1, "redis_calls": 1, "redis_ms": 1.0, "http_calls": 1, "http_ms": 90.0,
			"dependencies": []DependencySummary{
				{Kind: "http", Operation: "GET", Name: "api.hypixel.net/v2/player", Count: 1, TotalMs: 90, AvgMs: 90},
			},
		},
		{"level": "info", "timestamp": now, "msg": "request_completed", "request_id": "req-2", "method": "GET", "path": "/api/stats/ducky/Kiwi", "status_code": 200, "duration_ms": 120, "response_size": 100},
		{"level": "info", "timestamp": now, "msg": "span_completed", "span": "api.GetProfiles", "duration_us": 1500},
		{"level": "info", "timestamp": now, "msg": "resource_usage", "pid": os.Getpid(), "process_role": "main", "command_line": "test", "cpu_percent": 12.5, "rss_mb": 80, "virtual_mb": 200, "read_mb": 10, "write_mb": 20, "network_rx_mb": 30, "network_tx_mb": 40, "disk_used_percent": 70.5, "disk_free_gb": 12, "available": true},
		{"level": "info", "timestamp": now, "msg": "resource_usage", "pid": 999999, "process_role": "prefork-child", "command_line": "child", "cpu_percent": 99, "rss_mb": 999, "virtual_mb": 999, "available": true},
		{"level": "info", "timestamp": now, "msg": "resource_usage", "pid": os.Getpid(), "process_role": "main", "command_line": "test", "cpu_percent": 25.0, "rss_mb": 100, "virtual_mb": 220, "read_mb": 15, "write_mb": 25, "network_rx_mb": 35, "network_tx_mb": 50, "disk_used_percent": 71.0, "disk_free_gb": 11, "available": true},
		{"level": "info", "timestamp": now, "msg": "request_completed", "request_id": "legacy", "method": "GET", "path": "/api/legacy", "status_code": 200, "duration_ms": 50, "response_size": 10},
		{"level": "error", "timestamp": now, "msg": "error_recorded", "error_type": "ignored", "error": "ignored"},
	}

	var b strings.Builder
	for _, line := range lines {
		payload, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(payload)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join("logs", "app.log"), []byte(b.String()), 0644); err != nil {
		t.Fatal(err)
	}

	report := generateDashboardReport(dashboardOptions{Window: time.Hour, Limit: 50000})
	if report.CacheStats.Hits != 3 || report.CacheStats.Misses != 1 {
		t.Fatalf("cache hits/misses = %d/%d, want 3/1", report.CacheStats.Hits, report.CacheStats.Misses)
	}
	if len(report.CacheLatencyByEndpoint) != 2 {
		t.Fatalf("CacheLatencyByEndpoint len = %d, want 2", len(report.CacheLatencyByEndpoint))
	}
	if report.CacheStats.ResponseRedisHits != 1 || report.CacheStats.ResponseCold != 1 {
		t.Fatalf("response cache stats = redis:%d cold:%d, want 1/1", report.CacheStats.ResponseRedisHits, report.CacheStats.ResponseCold)
	}
	if report.CacheStats.ResponseHitRate != 50 {
		t.Fatalf("response hit rate = %.1f, want 50", report.CacheStats.ResponseHitRate)
	}
	if len(report.ResponseCacheByEndpoint) != 1 || report.ResponseCacheByEndpoint[0].Endpoint != "stats" {
		t.Fatalf("unexpected ResponseCacheByEndpoint: %+v", report.ResponseCacheByEndpoint)
	}
	if len(report.RepeatedDependencyCalls) != 1 {
		t.Fatalf("RepeatedDependencyCalls len = %d, want 1", len(report.RepeatedDependencyCalls))
	}
	if len(report.TopSpans) != 1 || report.TopSpans[0].Operation != "api.GetProfiles" {
		t.Fatalf("unexpected TopSpans: %+v", report.TopSpans)
	}
	if report.ResourceUsage.Samples != 2 || report.ResourceUsage.Current.RSSMB != 100 {
		t.Fatalf("unexpected current resource usage: %+v", report.ResourceUsage)
	}
	if report.ResourceUsage.PeakCPU.CPUPercent != 25 || report.ResourceUsage.PeakRSS.RSSMB != 100 || report.ResourceUsage.PeakNetworkTx.NetworkTxMB != 50 {
		t.Fatalf("unexpected resource peaks: %+v", report.ResourceUsage)
	}
	if report.ResourceUsage.Current.PID != report.Runtime.PID {
		t.Fatalf("resource PID = %d, runtime PID = %d", report.ResourceUsage.Current.PID, report.Runtime.PID)
	}
	if report.Runtime.ProcessRole == "" || report.Runtime.CommandLine == "" {
		t.Fatalf("runtime process metadata is incomplete: %+v", report.Runtime)
	}
	html := renderDashboardHTML(report, dashboardOptions{Window: time.Hour, Limit: 50000})
	for _, expected := range []string{"Memory Analyzer", "Top Retained Heap Allocation Sites", "/api/forensics/dashboard?download=heap"} {
		if !strings.Contains(html, expected) {
			t.Fatalf("dashboard HTML missing %q", expected)
		}
	}
	if strings.Contains(html, "%!") {
		t.Fatalf("dashboard HTML contains fmt formatting error: %s", html)
	}
	seenReq2 := 0
	for _, req := range report.SlowestRequests {
		if req.RequestID == "req-2" {
			seenReq2++
		}
	}
	if seenReq2 != 1 {
		t.Fatalf("req-2 slowest count = %d, want 1: %+v", seenReq2, report.SlowestRequests)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "error_summary") || strings.Contains(string(encoded), "nplus1_patterns") {
		t.Fatalf("removed dashboard fields leaked into report JSON: %s", encoded)
	}
}

func TestRedactURL(t *testing.T) {
	got := RedactURL("https://api.hypixel.net/v2/player?key=secret&uuid=abc")
	if strings.Contains(got, "secret") {
		t.Fatalf("RedactURL leaked secret: %s", got)
	}
	if !strings.Contains(got, "key=REDACTED") {
		t.Fatalf("RedactURL did not redact key: %s", got)
	}
}

func TestDashboardHTMLServesProfilesThroughDownloadQuery(t *testing.T) {
	app := fiber.New()
	app.Get("/api/forensics/dashboard", DashboardHTMLHandler())

	profileResponse, err := app.Test(httptest.NewRequest(http.MethodGet, "/api/forensics/dashboard?download=heap", nil))
	if err != nil {
		t.Fatal(err)
	}
	if profileResponse.StatusCode != http.StatusOK {
		t.Fatalf("profile status = %d, want %d", profileResponse.StatusCode, http.StatusOK)
	}
	if got := profileResponse.Header.Get("Content-Disposition"); !strings.Contains(got, "heap.pprof") {
		t.Fatalf("profile content disposition = %q", got)
	}

	htmlResponse, err := app.Test(httptest.NewRequest(http.MethodGet, "/api/forensics/dashboard", nil))
	if err != nil {
		t.Fatal(err)
	}
	if htmlResponse.StatusCode != http.StatusOK {
		t.Fatalf("dashboard status = %d, want %d", htmlResponse.StatusCode, http.StatusOK)
	}
	if contentType := htmlResponse.Header.Get("Content-Type"); !strings.Contains(contentType, "text/html") {
		t.Fatalf("dashboard content type = %q", contentType)
	}
}

func TestDependencyGroupNameFoldsPlayerLookups(t *testing.T) {
	t.Setenv("SKYCRYPT_MOWOJANG_URL", "https://mowojang.racon.rip/")
	original := playerLookupHosts
	t.Cleanup(func() { playerLookupHosts = original })
	playerLookupHosts = sync.OnceValue(lookupHostsFromEnv)
	tests := map[string]string{
		"mowojang.racon.rip/yuuze": "mowojang.racon.rip/:player",
		"sessionserver.mojang.com/session/minecraft/profile/0123456789abcdef0123456789abcdef": "sessionserver.mojang.com/session/minecraft/profile/:player",
		"api.mojang.com/users/profiles/minecraft/Sledgehog":                                   "api.mojang.com/users/profiles/minecraft/:player",
		"api.hypixel.net/v2/skyblock/profiles":                                                "api.hypixel.net/v2/skyblock/profiles",
	}
	for name, want := range tests {
		if got := dependencyGroupName(DependencySummary{Kind: "http", Name: name}); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
	if got := dependencyGroupName(DependencySummary{Kind: "redis", Name: "mowojang.racon.rip/x"}); got != "mowojang.racon.rip/x" {
		t.Errorf("non-HTTP dependency was renamed to %q", got)
	}
}

func TestUpstreamWallCountsOverlapsOnce(t *testing.T) {
	base := time.Unix(1000, 0)
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	intervals := []httpInterval{
		{start: at(0), end: at(100), host: "api.hypixel.net"},
		{start: at(50), end: at(150), host: "api.hypixel.net"},
		{start: at(300), end: at(400), host: "mowojang.racon.rip"},
	}
	total, byHost := upstreamWall(intervals)
	if total != 250 {
		t.Fatalf("total = %.1f ms, want 250", total)
	}
	if byHost["api.hypixel.net"] != 150 || byHost["mowojang.racon.rip"] != 100 {
		t.Fatalf("by host = %v", byHost)
	}
}

func TestDashboardKeepsNewestSummariesAndCountsRepeats(t *testing.T) {
	tmp := t.TempDir()
	previousWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previousWD) })
	if err := os.MkdirAll("logs", 0755); err != nil {
		t.Fatal(err)
	}

	start := time.Now().Add(-time.Hour)
	summary := func(minute int, path string) map[string]interface{} {
		return map[string]interface{}{
			"level": "info", "timestamp": start.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339Nano),
			"msg": "forensic_request_summary", "method": "GET", "path": path, "route": "/api/embed/:uuid",
			"cache_status": "cold", "status_code": 200, "duration_ms": 100,
			"response_cache_status": "cold", "response_cache_endpoint": "embed",
			"upstream_wall_ms": 60.0, "upstream_wall_by_host": map[string]float64{"api.hypixel.net": 60},
			"build_wait_ms": 10.0,
		}
	}
	lines := []map[string]interface{}{
		summary(0, "/api/embed/Dropped"), // oldest: skipped by the limit of 3
		summary(10, "/api/embed/Ducky"),
		summary(12, "/api/embed/ducky"), // the same player 2 minutes later
		summary(50, "/api/embed/Other"),
	}
	var b strings.Builder
	for _, line := range lines {
		payload, _ := json.Marshal(line)
		b.Write(payload)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join("logs", "app.log"), []byte(b.String()), 0644); err != nil {
		t.Fatal(err)
	}

	report := generateDashboardReport(dashboardOptions{Window: 2 * time.Hour, Limit: 3})
	if !report.Coverage.LimitReached || report.Coverage.SummariesInWindow != 4 || report.Coverage.SummariesUsed != 3 {
		t.Fatalf("coverage = %+v", report.Coverage)
	}
	if report.Coverage.Span != "40m0s" {
		t.Fatalf("span = %q, want 40m0s (the newest three summaries)", report.Coverage.Span)
	}
	if len(report.RepeatVisits) != 1 {
		t.Fatalf("repeat visits = %+v", report.RepeatVisits)
	}
	repeat := report.RepeatVisits[0]
	if repeat.Requests != 3 || repeat.Players != 2 || repeat.FirstInWindow != 2 || repeat.Within5m != 1 || repeat.Within60m != 1 {
		t.Fatalf("repeat = %+v", repeat)
	}
	if len(report.CacheLatencyByEndpoint) != 1 {
		t.Fatalf("latency = %+v", report.CacheLatencyByEndpoint)
	}
	latency := report.CacheLatencyByEndpoint[0]
	if latency.AvgUpstreamWallMs != 60 || latency.AvgBuildWaitMs != 10 || latency.AvgOwnMs != 30 || latency.AvgUpstreamWallByHost["api.hypixel.net"] != 60 {
		t.Fatalf("phases = %+v", latency)
	}
}

func TestHTTPDependencyCountsOutcomesPerHost(t *testing.T) {
	metrics := NewRequestMetrics("req", "GET", "/api/embed/x")
	ctx := WithRequestMetrics(context.Background(), metrics)
	RecordHTTPDependency(ctx, "GET", "https://api.hypixel.net/v2/player?uuid=x", 429, 10*time.Millisecond, nil)
	RecordHTTPDependency(ctx, "GET", "https://mowojang.racon.rip/x", 0, 1500*time.Millisecond, context.DeadlineExceeded)

	summary := FinalizeRequestMetrics(ctx, 200, 2*time.Second, 0, 0)
	byName := map[string]DependencySummary{}
	for _, dep := range summary.Dependencies {
		byName[dep.Name] = dep
	}
	if dep := byName["api.hypixel.net/v2/player"]; dep.RateLimits != 1 || dep.Errors != 0 {
		t.Fatalf("hypixel = %+v", dep)
	}
	if dep := byName["mowojang.racon.rip/x"]; dep.Timeouts != 1 || dep.Errors != 1 {
		t.Fatalf("mirror = %+v", dep)
	}
}

func TestDashboardServesContentionAndCPUProfiles(t *testing.T) {
	app := fiber.New()
	app.Get("/api/forensics/dashboard", DashboardHTMLHandler())
	for _, target := range []string{"download=mutex", "download=block", "download=cpu&seconds=1"} {
		response, err := app.Test(httptest.NewRequest(http.MethodGet, "/api/forensics/dashboard?"+target, nil), fiber.TestConfig{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		if response.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("%s: status %d, %d bytes", target, response.StatusCode, len(body))
		}
	}
	response, err := app.Test(httptest.NewRequest(http.MethodGet, "/api/forensics/dashboard?download=trace", nil))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown profile status = %d, want 400", response.StatusCode)
	}
}
