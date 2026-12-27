package utility

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"skycrypt/src/constants"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joho/godotenv"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

var colorCodeRegex = regexp.MustCompile("§[0-9a-fk-or]")

var base64Encodings = []*base64.Encoding{
	base64.RawStdEncoding, // Standard base64 without padding
	base64.StdEncoding,    // Standard base64 with padding
	base64.RawURLEncoding, // URL-safe base64 without padding
	base64.URLEncoding,    // URL-safe base64 with padding
}

var domain string
var verboseLogging bool
var armorHexColorsEnabled bool

func init() {
	// The error can quote the file, so it isn't printed.
	if godotenv.Load() != nil {
		fmt.Println("[SKYCRYPT] No readable .env file, relying on environment variables")
	}
	domain = os.Getenv("DOMAIN")
	if domain == "" {
		if os.Getenv("DEV") == "true" {
			domain = "http://localhost:8080"
		} else {
			domain = "https://sky.shiiyu.moe"
		}
	}

	verboseLogging = os.Getenv("VERBOSE_LOGGING") == "true"
	armorHexColorsEnabled = os.Getenv("ENABLE_ARMOR_HEX") == "true"
}

func GetDomain() string {
	return domain
}

func IsArmorHexColorsEnabled() bool {
	return armorHexColorsEnabled
}

func LogVerbose(format string, args ...interface{}) {
	if verboseLogging {
		fmt.Printf(format+"\n", args...)
	}
}

// GetRawLore removes colour codes (§ followed by 0-9, a-f or k-o, r). It runs for every lore line of every item,
// so it scans bytes instead of running colorCodeRegex; TestGetRawLoreMatchesRegex keeps the two in step.
func GetRawLore(text string) string {
	if !strings.Contains(text, "§") {
		return text
	}

	var output strings.Builder
	output.Grow(len(text))
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], "§") && i+len("§") < len(text) && isColorCodeChar(text[i+len("§")]) {
			i += len("§") + 1
			continue
		}
		output.WriteByte(text[i])
		i++
	}
	return output.String()
}

func isColorCodeChar(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'k' && c <= 'o') || c == 'r'
}

var nonAsciiRegex = regexp.MustCompile(`[^\x00-\x7F]`)

func RemoveNonAscii(text string) string {
	return nonAsciiRegex.ReplaceAllString(text, "")
}

func GetLastValue(m map[int]int) int {
	maxKey := 0
	for key := range m {
		if key > maxKey {
			maxKey = key
		}
	}
	return m[maxKey]
}

func Min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// titleCasers reuses Casers, which are costly to build and unsafe to share between goroutines.
var titleCasers = sync.Pool{New: func() any {
	caser := cases.Title(language.English)
	return &caser
}}

// titleCased keeps the results: almost every call is for a mob, item or stat ID from a small fixed set, and casing the
// kill list alone took a tenth of a page build's allocations.
var titleCased = struct {
	sync.RWMutex
	names map[string]string
}{names: map[string]string{}}

// maxTitleCased bounds the names, which come from Hypixel's data.
const maxTitleCased = 8192

func TitleCase(s string) string {
	titleCased.RLock()
	name, ok := titleCased.names[s]
	titleCased.RUnlock()
	if ok {
		return name
	}

	// Cloned, since s may point into a whole response body, which the map would keep in memory.
	s = strings.Clone(s)
	name = titleCase(s)
	titleCased.Lock()
	if len(titleCased.names) >= maxTitleCased {
		titleCased.names = make(map[string]string, maxTitleCased)
	}
	titleCased.names[s] = name
	titleCased.Unlock()
	return name
}

func titleCase(s string) string {
	caser := titleCasers.Get().(*cases.Caser)
	defer titleCasers.Put(caser)

	if strings.Contains(s, "_") || strings.Contains(s, "-") {
		parts := strings.FieldsFunc(s, func(r rune) bool {
			return r == '_' || r == '-'
		})
		for i, part := range parts {
			parts[i] = caser.String(part)
		}
		return strings.Join(parts, " ")
	}

	return caser.String(s)
}

func ParseInt(n string) (int, error) {
	i, err := strconv.Atoi(n)
	if err != nil {
		return 0, err
	}

	return i, nil
}

func RarityNameToInt(rarity string) int {
	for i, r := range constants.RARITIES {
		if strings.EqualFold(r, rarity) {
			return i
		}
	}
	return 0
}

func FormatNumber(n any) string {
	var value float64
	switch v := n.(type) {
	case int:
		value = float64(v)
	case float64:
		value = v
	case float32:
		value = float64(v)
	case int64:
		value = float64(v)
	default:
		fmt.Printf("Unsupported type for FormatNumber: %T\n", v)
		return "0"
	}

	abs := value
	if abs < 0 {
		abs = -abs
	}

	var suffix string
	var divisor float64

	switch {
	case abs >= 1e9:
		suffix = "B"
		divisor = 1e9
	case abs >= 1e6:
		suffix = "M"
		divisor = 1e6
	case abs >= 1e3:
		suffix = "K"
		divisor = 1e3
	default:
		if value == float64(int(value)) {
			return strconv.Itoa(int(value))
		}
		rounded := Round(value, 2)
		return strconv.FormatFloat(rounded, 'f', -1, 64)
	}

	result := value / divisor
	rounded := Round(result, 2)

	if rounded == float64(int(rounded)) {
		return strconv.Itoa(int(rounded)) + suffix
	}
	return strconv.FormatFloat(rounded, 'f', -1, 64) + suffix
}

func AddCommas(n int) string {
	if n < 1000 {
		return strconv.Itoa(n)
	}

	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func ParseTimestamp(timestamp string) int {
	cleanedTimestamp := strings.TrimSpace(strings.ReplaceAll(timestamp, "\u00a0", " "))
	cleanedTimestamp = strings.Join(strings.Fields(cleanedTimestamp), " ")
	layouts := []string{
		"1/2/06 3:04 PM",
		"1/2/06 3:04PM",
		"01/02/06 3:04 PM",
		"01/02/06 3:04PM",
		"1/2/2006 3:04 PM",
		"1/2/2006 3:04PM",
		"01/02/2006 3:04 PM",
		"01/02/2006 3:04PM",
	}

	for _, layout := range layouts {
		t, err := time.Parse(layout, cleanedTimestamp)
		if err == nil {
			return int(t.Unix())
		}
	}

	return 0
}

func Every[T any](slice []T, predicate func(T) bool) bool {
	for _, item := range slice {
		if !predicate(item) {
			return false
		}
	}
	return true
}

func IndexOf(slice []string, item string) int {
	for i, v := range slice {
		if v == item {
			return i
		}
	}

	return -1
}

// skinHashes remembers computed hashes: the same few thousand head textures come up on every profile, and each
// computation decodes base64 and parses JSON. It is cleared when full rather than evicted entry by entry.
var skinHashes = struct {
	sync.RWMutex
	hashes map[string]string
}{hashes: map[string]string{}}

const maxSkinHashes = 1 << 15

func GetSkinHash(base64String string) string {
	if base64String == "" {
		return ""
	}
	skinHashes.RLock()
	hash, ok := skinHashes.hashes[base64String]
	skinHashes.RUnlock()
	if ok {
		return hash
	}

	hash = computeSkinHash(base64String)
	skinHashes.Lock()
	if len(skinHashes.hashes) >= maxSkinHashes {
		skinHashes.hashes = make(map[string]string, maxSkinHashes)
	}
	skinHashes.hashes[base64String] = hash
	skinHashes.Unlock()
	return hash
}

func computeSkinHash(base64String string) string {
	var data []byte

	for _, encoding := range base64Encodings {
		var err error
		data, err = encoding.DecodeString(base64String)
		if err == nil {
			break
		}
	}

	var jsonData struct {
		Textures struct {
			SKIN struct {
				URL string `json:"url"`
			} `json:"SKIN"`
		} `json:"textures"`
	}

	if err := json.Unmarshal(data, &jsonData); err != nil {
		return ""
	}

	url := jsonData.Textures.SKIN.URL
	return url[strings.LastIndex(url, "/")+1:]
}

func Round(value float64, precision int) float64 {
	if precision < 0 {
		return value
	}
	pow := math.Pow(10, float64(precision))
	return math.Round(value*pow) / pow
}

// ReplaceVariables replaces each {name} in template, where name is letters, digits and underscores, with the
// rounded value of that variable; a placeholder with no variable is kept. It scans instead of using a regular
// expression because pet lore runs it on every line; TestReplaceVariablesMatchesRegex keeps the two in step.
func ReplaceVariables(template string, variables map[string]float64) string {
	if !strings.Contains(template, "{") {
		return template
	}
	var out strings.Builder
	last := 0
	for i := 0; i < len(template); i++ {
		if template[i] != '{' {
			continue
		}
		end := i + 1
		for end < len(template) && isWordChar(template[end]) {
			end++
		}
		if end == i+1 || end >= len(template) || template[end] != '}' {
			continue
		}
		value, exists := variables[template[i+1:end]]
		if !exists {
			i = end
			continue
		}
		out.WriteString(template[last:i])
		out.WriteString(strconv.FormatFloat(value, 'f', 0, 64))
		last = end + 1
		i = end
	}
	if last == 0 {
		return template
	}
	out.WriteString(template[last:])
	return out.String()
}

func isWordChar(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func Filter[T any](slice []T, predicate func(T) bool) []T {
	var result []T
	for _, item := range slice {
		if predicate(item) {
			result = append(result, item)
		}
	}
	return result
}

func RoundFloat(value float64, precision int) float64 {
	if precision < 0 {
		return value
	}
	pow := math.Pow(10, float64(precision))
	return math.Round(value*pow) / pow
}

func SortSlice[T any](slice []T, less func(i, j int) bool) {
	sort.Slice(slice, less)
}

// GetHexColor turns Hypixel's "r,g,b" into hex, or "" when there is no usable color.
func GetHexColor(color string) string {
	var r, g, b int
	if _, err := fmt.Sscanf(color, "%d,%d,%d", &r, &g, &b); err != nil {
		return ""
	}
	return fmt.Sprintf("%02X%02X%02X", r, g, b)
}
