package utility

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSendEvent(t *testing.T) {
	type part struct {
		Type       int
		Content    string
		Components []part
		Accent     int `json:"accent_color"`
	}
	var got struct {
		Flags           int
		Components      []part
		AllowedMentions map[string][]string `json:"allowed_mentions"`
	}
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &got); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("DISCORD_WEBHOOK", server.URL+"?thread_id=5")
	t.Setenv("DOMAIN", "https://beta.example.com")
	t.Setenv("RELEASE_VERSION", "")
	t.Setenv("SOURCE_COMMIT", "0123456789abcdef")

	long := strings.Repeat("é", 5000)
	if err := SendEvent(Event{
		Level: EventError, Icon: IconCrash, Title: "Hi", Text: long, Code: "a```b" + long, Links: []EventLink{{"Open", SiteURL}},
	}); err != nil {
		t.Fatal(err)
	}
	if query != "thread_id=5&with_components=true" || got.Flags != flagComponentsV2 {
		t.Errorf("query %q, flags %d", query, got.Flags)
	}
	if parse, ok := got.AllowedMentions["parse"]; !ok || len(parse) != 0 {
		t.Errorf("mentions are allowed: %v", got.AllowedMentions)
	}
	container := got.Components[0]
	var types []int
	for _, part := range container.Components {
		types = append(types, part.Type)
	}
	if want := []int{componentText, componentText, componentText, componentRow}; !slices.Equal(types, want) {
		t.Fatalf("components = %v, want %v", types, want)
	}
	head, code, footer := container.Components[0].Content, container.Components[1].Content, container.Components[2].Content
	if !strings.HasPrefix(head, "### "+IconCrash+" Hi\né") {
		t.Errorf("head = %.80q", head)
	}
	if strings.Count(code, "```") != 2 || !strings.HasPrefix(footer, "-# beta.example.com · 0123456 · <t:") {
		t.Errorf("code %.40q, footer %q", code, footer)
	}
	if total := len([]rune(head + code + footer)); total > 4000 {
		t.Errorf("%d characters, Discord takes 4000", total)
	}
}

func crashForTest(items []int) int { return items[3] }

func TestCrashFramesStartWhereItCrashed(t *testing.T) {
	var frames []string
	func() {
		defer func() {
			_ = recover()
			frames = crashFrames(string(debug.Stack()))
		}()
		crashForTest(nil)
	}()
	if len(frames) == 0 || !strings.HasPrefix(frames[0], "src/utility/webhook_test.go:") || !strings.HasSuffix(frames[0], " crashForTest") {
		t.Errorf("frames = %q", frames)
	}
}

func TestRepeatedCrashesAreCounted(t *testing.T) {
	log := crashLog{seen: map[string]*crashCount{}}
	start := time.Now()
	for i, step := range []struct {
		after   time.Duration
		repeats int
		due     bool
	}{{0, 0, true}, {time.Minute, 0, false}, {2 * time.Minute, 0, false}, {repeatedCrashEvery, 2, true}, {repeatedCrashEvery + time.Minute, 0, false}} {
		if repeats, due := log.record("a", start.Add(step.after)); repeats != step.repeats || due != step.due {
			t.Errorf("crash %d: %d repeats, due %v", i, repeats, due)
		}
	}
}
