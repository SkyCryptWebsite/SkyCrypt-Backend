package utility

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"skycrypt/src/security"
)

// Discord messages, all sent to DISCORD_WEBHOOK: crashes, and events somebody running SkyCrypt wants to hear about.

// SiteURL is where the messages' links lead.
const SiteURL = "https://sky.shiiyu.moe"

type EventLevel int

const (
	EventInfo EventLevel = iota
	EventGood
	EventWarning
	EventError
)

// eventAccents color the edge of a message.
var eventAccents = map[EventLevel]int{EventInfo: 0x8E8E93, EventGood: 0x30D158, EventWarning: 0xFF9F0A, EventError: 0xFF453A}

// Custom emojis of the public Icons servers. Discord only lets webhooks use emojis that belong to a server (not to a
// bot), in channels where @everyone may use external emojis; elsewhere it shows their names.
const (
	IconOnline      = "<:icons_online:919502459813122078>"
	IconGood        = "<:icons_Correct:859388130411282442>"
	IconWarning     = "<:icons_warning:908958943466893323>"
	IconOutage      = "<:icons_Wrong:859388130636988436>"
	IconCrash       = "<:icons_Bugs:859388130803974174>"
	IconLeaderboard = "<:icons_star:859388127880544296>"
	IconRemoved     = "<:icons_banmembers:866943415361732628>"
	IconRestored    = "<:icons_unbanmember:866943415321100289>"
	IconWrapped     = "<:icons_gift:1114165331213172796>"
)

// Event is one Discord message. Keep Text to a sentence or two, with the number that matters in bold.
type Event struct {
	Level EventLevel
	Icon  string
	Title string
	Text  string
	// Code is shown in a code block below the text.
	Code  string
	Links []EventLink
}

// EventLink is a button that opens a page.
type EventLink struct {
	Label string
	URL   string
}

const (
	// Discord refuses messages with more than 4000 characters in all their components together.
	maxEventTitle = 200
	maxEventText  = 1500
	maxEventCode  = 1200

	repeatedCrashEvery = 15 * time.Minute
	maxCrashFrames     = 5
)

// Discord's numbers for the components used here, and the message flag that turns them on.
const (
	componentRow       = 1
	componentButton    = 2
	componentText      = 10
	componentContainer = 17
	buttonLink         = 5
	flagComponentsV2   = 1 << 15
)

// webhookClient bounds messages, so a hanging Discord can't hold up whoever sends one.
var webhookClient = &http.Client{Timeout: 5 * time.Second}

// SendEvent posts an event to Discord. It does nothing without DISCORD_WEBHOOK.
func SendEvent(event Event) error {
	webhookURL := os.Getenv("DISCORD_WEBHOOK")
	if webhookURL == "" {
		return nil
	}
	target, err := url.Parse(webhookURL)
	if err != nil {
		return security.RedactError(err)
	}
	// Discord ignores components from webhooks that no app owns without this.
	query := target.Query()
	query.Set("with_components", "true")
	target.RawQuery = query.Encode()

	body, err := json.Marshal(map[string]any{
		"username":         "SkyCrypt",
		"flags":            flagComponentsV2,
		"components":       []any{eventContainer(event, time.Now())},
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	if err != nil {
		return err
	}
	resp, err := webhookClient.Post(target.String(), "application/json", bytes.NewReader(body))
	if err != nil {
		return security.RedactError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord answered with status %d", resp.StatusCode)
	}
	return nil
}

// ReportEvent sends an event in the background, so the caller doesn't wait on Discord.
func ReportEvent(event Event) {
	go func() {
		if err := SendEvent(event); err != nil {
			fmt.Printf("[WEBHOOK] could not send %q: %v\n", event.Title, err)
		}
	}()
}

var lastEvents sync.Map // title -> time.Time

// ReportEventEvery is ReportEvent for things that keep happening: at most one message per title in that time.
func ReportEventEvery(every time.Duration, event Event) {
	now := time.Now()
	last, sent := lastEvents.LoadOrStore(event.Title, now)
	if sent && (now.Sub(last.(time.Time)) < every || !lastEvents.CompareAndSwap(event.Title, last, now)) {
		return
	}
	ReportEvent(event)
}

type component map[string]any

func textComponent(text string) component {
	return component{"type": componentText, "content": security.RedactString(text)}
}

func eventContainer(event Event, now time.Time) component {
	head := "### " + event.Icon + " " + cutText(event.Title, maxEventTitle)
	if event.Text != "" {
		head += "\n" + cutText(event.Text, maxEventText)
	}
	parts := []component{textComponent(head)}
	if event.Code != "" {
		parts = append(parts, textComponent("```\n"+strings.ReplaceAll(cutText(event.Code, maxEventCode), "```", "'''")+"\n```"))
	}
	parts = append(parts, textComponent(fmt.Sprintf("-# %s · <t:%d:R>", eventSource(), now.Unix())))
	if len(event.Links) > 0 {
		var buttons []component
		for _, link := range event.Links {
			buttons = append(buttons, component{"type": componentButton, "style": buttonLink, "label": link.Label, "url": link.URL})
		}
		parts = append(parts, component{"type": componentRow, "components": buttons})
	}
	return component{"type": componentContainer, "accent_color": eventAccents[event.Level], "components": parts}
}

// eventSource says which backend a message is from: beta and production may share one channel.
func eventSource() string {
	host := "sky.shiiyu.moe"
	if domain, err := url.Parse(os.Getenv("DOMAIN")); err == nil && domain.Host != "" {
		host = domain.Host
	}
	version := os.Getenv("RELEASE_VERSION")
	if commit := os.Getenv("SOURCE_COMMIT"); version == "" && len(commit) >= 7 {
		version = commit[:7]
	}
	if version == "" {
		return host
	}
	return host + " · " + version
}

// ReportCrash posts a recovered panic. A crash that keeps happening is posted every 15 minutes with how often it did.
func ReportCrash(method, requestURL, message string, stack []byte) {
	frames := crashFrames(string(stack))
	where := ""
	if len(frames) > 0 {
		where = frames[0]
	}
	// By place, not URL: one bug hits every player's page.
	repeats, due := crashes.record(where+"\n"+message, time.Now())
	if !due {
		return
	}
	event := Event{
		Level: EventError, Icon: IconCrash, Title: "A request crashed",
		Text: "**" + EscapeMarkdown(cutText(method+" "+requestURL, 300)) + "**\n" + EscapeMarkdown(cutText(message, 500)),
		Code: strings.Join(frames, "\n"),
	}
	if repeats > 0 {
		event.Text += fmt.Sprintf("\nIt happened **%s** more times since the last message.", AddCommas(repeats))
	}
	ReportEvent(event)
}

type crashLog struct {
	sync.Mutex
	seen map[string]*crashCount
}

type crashCount struct {
	sentAt  time.Time
	repeats int
}

var crashes = crashLog{seen: map[string]*crashCount{}}

// record counts a crash and reports whether to post it now, with how often it happened since it was last posted.
func (c *crashLog) record(key string, now time.Time) (repeats int, due bool) {
	c.Lock()
	defer c.Unlock()
	for other, count := range c.seen {
		if other != key && now.Sub(count.sentAt) >= 24*time.Hour {
			delete(c.seen, other)
		}
	}
	count, ok := c.seen[key]
	if !ok {
		c.seen[key] = &crashCount{sentAt: now}
		return 0, true
	}
	if now.Sub(count.sentAt) < repeatedCrashEvery {
		count.repeats++
		return 0, false
	}
	repeats = count.repeats
	count.sentAt, count.repeats = now, 0
	return repeats, true
}

// crashFrames lists SkyCrypt's own calls in a stack trace, innermost first, as "src/stats/pets.go:42 getPets". The
// full trace is in the logs.
func crashFrames(stack string) []string {
	lines := strings.Split(stack, "\n")
	// Above the last panic( are the frames that recovered and reported it.
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "panic(") {
			lines = lines[i+1:]
			break
		}
	}
	var frames []string
	for i := 0; i+1 < len(lines) && len(frames) < maxCrashFrames; i++ {
		if !strings.HasPrefix(lines[i], "skycrypt/") && !strings.HasPrefix(lines[i], "main.") {
			continue
		}
		file, _, _ := strings.Cut(strings.TrimSpace(lines[i+1]), " +0x")
		if j := strings.LastIndex(file, "/src/"); j >= 0 {
			file = file[j+1:]
		} else {
			file = path.Base(file)
		}
		call := path.Base(lines[i][:max(strings.LastIndexByte(lines[i], '('), 0)])
		_, name, _ := strings.Cut(call, ".")
		frames = append(frames, strings.TrimSpace(file+" "+name))
	}
	return frames
}

// EscapeMarkdown keeps text such as the username __Steve__ from being formatted by Discord.
func EscapeMarkdown(text string) string { return markdownEscaper.Replace(text) }

var markdownEscaper = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "~", `\~`, "`", "\\`", "|", `\|`, ">", `\>`, "[", `\[`, "]", `\]`)

func cutText(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit-1]) + "…"
}
