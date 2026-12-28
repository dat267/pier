package coding

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dat267/pier/internal/jsnum"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// Port of core/settings-manager.ts (with the config constants it uses from
// config.ts and the HTTP timeout helpers from core/http-dispatcher.ts).

// ConfigDirName is the project config directory name (upstream CONFIG_DIR_NAME).
const ConfigDirName = ".pi"

// DefaultHTTPIdleTimeoutMS matches DEFAULT_HTTP_IDLE_TIMEOUT_MS.
const DefaultHTTPIdleTimeoutMS = 300_000

// DefaultCompactionReserveTokens and DefaultCompactionKeepRecentTokens are the
// built-in compaction token defaults.
const (
	DefaultCompactionReserveTokens    = 16384
	DefaultCompactionKeepRecentTokens = 20000
)

// GetAgentDir resolves the agent directory (upstream getAgentDir): the
// PI_CODING_AGENT_DIR override, else ~/.pi/agent.
func GetAgentDir() string {
	if envDir := os.Getenv("PI_CODING_AGENT_DIR"); envDir != "" {
		return NormalizePath(envDir, PathInputOptions{})
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(ConfigDirName, "agent")
	}
	return filepath.Join(home, ConfigDirName, "agent")
}

// ParseHTTPIdleTimeoutMS parses a timeout setting (upstream
// parseHttpIdleTimeoutMs): "disabled" -> 0, numeric strings and numbers floor,
// invalid -> absent.
func ParseHTTPIdleTimeoutMS(value any) (int64, bool) {
	switch typed := value.(type) {
	case string:
		trimmed := ai.JSTrim(typed)
		if ai.JSLower(trimmed) == "disabled" {
			return 0, true
		}
		if trimmed == "" {
			return 0, false
		}
		parsed, ok := ai.ParseJSNumberString(trimmed)
		if !ok {
			return 0, false
		}
		return ParseHTTPIdleTimeoutMS(parsed)
	case json.Number:
		number, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		return ParseHTTPIdleTimeoutMS(number)
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed < 0 {
			return 0, false
		}
		if typed >= float64(math.MaxInt64) { // D335: preserve nonnegative timeout for out-of-range finite values.
			return math.MaxInt64, true
		}
		return int64(typed), true
	case int:
		if typed < 0 {
			return 0, false
		}
		return int64(typed), true
	case int64:
		if typed < 0 {
			return 0, false
		}
		return typed, true
	default:
		return 0, false
	}
}

// settingsTimeoutNull and settingsTimeoutInfinity keep a parsed timeout setting
// that JSON.parse admits but the typed field cannot hold as a JSON number:
// explicit null and an out-of-range literal that became ±Infinity. Upstream's
// parseTimeoutSetting rejects all of them with String(value), so the value must
// stay present through scope merge, cloning and reload before the getter names
// it. They marshal as JSON null (what JSON.stringify does for Infinity too).
type settingsTimeoutNull struct{}

func (settingsTimeoutNull) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

type settingsTimeoutInfinity struct{ negative bool }

func (settingsTimeoutInfinity) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

func isSettingsTimeoutField(name string) bool {
	return name == "httpIdleTimeoutMs" || name == "websocketConnectTimeoutMs"
}

func isSettingsTimeoutSentinel(value any) bool {
	switch value.(type) {
	case settingsTimeoutNull, settingsTimeoutInfinity:
		return true
	default:
		return false
	}
}

func settingsTimeoutValueText(value any) string {
	switch typed := value.(type) {
	case settingsTimeoutNull:
		return "null"
	case settingsTimeoutInfinity:
		if typed.negative {
			return "-Infinity"
		}
		return "Infinity"
	default:
		return ai.JSValueToString(value)
	}
}

// SettingsCompactionOverride are per-model compaction token overrides.
type SettingsCompactionOverride struct {
	ReserveTokens        *int64 `json:"reserveTokens,omitempty"`
	KeepRecentTokens     *int64 `json:"keepRecentTokens,omitempty"`
	reserveTokensNull    bool
	keepRecentTokensNull bool
	entryNull            bool
	// entryText, reserveTokensText and keepRecentTokensText hold the raw JSON of
	// a member the field cannot store, so the getter can name it in the
	// invalid-setting error and a save writes it back unchanged.
	entryText            string
	reserveTokensText    string
	keepRecentTokensText string
}

// UnmarshalJSON keeps explicit null distinct from omission for validated token settings.
func (override *SettingsCompactionOverride) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*override = SettingsCompactionOverride{entryNull: true}
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("invalid compaction model override")
	}
	var parsed SettingsCompactionOverride
	if raw, ok := fields["reserveTokens"]; ok {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			parsed.reserveTokensNull = true
		} else if value, ok := decodeSettingsTokenCount(raw); ok {
			parsed.ReserveTokens = &value
		} else {
			// Present but unusable: the getter must report the value rather than
			// fall back to the default (settings-manager.ts getCompactionTokenSetting).
			parsed.reserveTokensText = string(bytes.TrimSpace(raw))
		}
	}
	if raw, ok := fields["keepRecentTokens"]; ok {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			parsed.keepRecentTokensNull = true
		} else if value, ok := decodeSettingsTokenCount(raw); ok {
			parsed.KeepRecentTokens = &value
		} else {
			parsed.keepRecentTokensText = string(bytes.TrimSpace(raw))
		}
	}
	*override = parsed
	return nil
}

func (override SettingsCompactionOverride) MarshalJSON() ([]byte, error) {
	if override.entryText != "" {
		return []byte(override.entryText), nil
	}
	if override.entryNull {
		return []byte("null"), nil
	}
	var builder strings.Builder
	builder.WriteByte('{')
	first := true
	for _, field := range []struct {
		name  string
		text  string
		value *int64
		null  bool
	}{
		{"reserveTokens", override.reserveTokensText, override.ReserveTokens, override.reserveTokensNull},
		{"keepRecentTokens", override.keepRecentTokensText, override.KeepRecentTokens, override.keepRecentTokensNull},
	} {
		value := any(field.value)
		if field.null {
			value = nil
		}
		if field.text != "" {
			value = json.RawMessage(field.text)
		} else if !field.null && field.value == nil {
			continue
		}
		if err := appendSettingsJSONField(&builder, &first, field.name, value, field.null); err != nil {
			return nil, err
		}
	}
	builder.WriteByte('}')
	return []byte(builder.String()), nil
}

// SettingsCompaction are the compaction settings.
type SettingsCompaction struct {
	Enabled              *bool                                 `json:"enabled,omitempty"`
	ReserveTokens        *int64                                `json:"reserveTokens,omitempty"`
	KeepRecentTokens     *int64                                `json:"keepRecentTokens,omitempty"`
	ModelOverrides       map[string]SettingsCompactionOverride `json:"modelOverrides,omitempty"`
	enabledNull          bool
	reserveTokensNull    bool
	keepRecentTokensNull bool
	modelOverridesNull   bool
	// modelOverridesOrder is the member's file key order, so a save writes the
	// keys as JSON.stringify would instead of Go's sorted map order (D717).
	modelOverridesOrder []string
	// reserveTokensText and keepRecentTokensText hold the raw JSON of a value the
	// field cannot store (a fraction, a string, an object) so the getter can name
	// it in the invalid-setting error, as the reference does, and a save writes it
	// back unchanged.
	reserveTokensText    string
	keepRecentTokensText string
	// enabledText and modelOverridesText hold wrong-typed values so a project
	// scope masks the inherited global value and falls back to the typed default
	// (D277).
	enabledText        string
	modelOverridesText string
}

// decodeSettingsTokenCount reads a token-count member the way the reference's
// JSON.parse does: any JSON number is a number, and 1e6 is 1000000. A value that
// is not a number, is not finite, or does not fit an int64 reports false; a
// fractional value reports false too, because the reference rejects it as a
// non-safe integer and the port must not silently truncate it.
func decodeSettingsTokenCount(raw []byte) (int64, bool) {
	var number float64
	if json.Unmarshal(raw, &number) != nil {
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, false
	}
	if number >= 9223372036854775808.0 || number < -9223372036854775808.0 {
		return 0, false
	}
	if number != math.Trunc(number) {
		return 0, false
	}
	return int64(number), true
}

// jsSettingsText renders a raw JSON member the way the reference interpolates
// it into an invalid-setting error: String(value) is a string as itself, a
// number through JSNumberToString, an array as its items joined by commas and an
// object as "[object Object]".
func jsSettingsText(raw string) string {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return raw
	}
	return ai.JSValueToString(jsSettingsNumberValues(value))
}

// jsSettingsNumberValues converts json.Number tokens to the JavaScript numbers
// JSON.parse produces, including ±Infinity for out-of-range literals, so
// String(value) can render them.
func jsSettingsNumberValues(value any) any {
	switch typed := value.(type) {
	case json.Number:
		number, err := strconv.ParseFloat(string(typed), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return string(typed)
		}
		return number
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = jsSettingsNumberValues(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, member := range typed {
			out[key] = jsSettingsNumberValues(member)
		}
		return out
	default:
		return value
	}
}

// rawSettingsNumberInfinity reports whether a raw JSON member is a number
// literal outside float64 range, which JSON.parse turns into ±Infinity.
func rawSettingsNumberInfinity(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9') {
		return false
	}
	_, err := strconv.ParseFloat(trimmed, 64)
	return errors.Is(err, strconv.ErrRange)
}

func settingsInfinityValue(raw string) (settingsTimeoutInfinity, bool) {
	if !rawSettingsNumberInfinity(raw) {
		return settingsTimeoutInfinity{}, false
	}
	return settingsTimeoutInfinity{negative: strings.HasPrefix(strings.TrimSpace(raw), "-")}, true
}

// settingsRawValueWithInfinity replaces non-finite numbers and their sentinels
// with JSON number tokens outside float64 range, so standard encoding reaches
// custom unmarshalers with the same value JSON.parse would have produced.
func settingsRawValueWithInfinity(value any) any {
	switch typed := value.(type) {
	case settingsTimeoutInfinity:
		if typed.negative {
			return json.RawMessage("-1e400")
		}
		return json.RawMessage("1e400")
	case float64:
		if math.IsInf(typed, 0) {
			if typed < 0 {
				return json.RawMessage("-1e400")
			}
			return json.RawMessage("1e400")
		}
		return typed
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, member := range typed {
			out[key] = settingsRawValueWithInfinity(member)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, member := range typed {
			out[index] = settingsRawValueWithInfinity(member)
		}
		return out
	default:
		return value
	}
}

// decodeSettingsCompactionRaw decodes a raw compaction object with JSON.parse
// number semantics, preserving out-of-range literals as text for the getter.
func decodeSettingsCompactionRaw(raw any) (*SettingsCompaction, bool) {
	if _, ok := raw.(map[string]any); !ok {
		return nil, false
	}
	encoded, err := json.Marshal(settingsRawValueWithInfinity(raw))
	if err != nil {
		return nil, false
	}
	var compaction SettingsCompaction
	if err := json.Unmarshal(encoded, &compaction); err != nil {
		return nil, false
	}
	return &compaction, true
}

// stampCompactionInfinity keeps a decoded Infinity text field visible through
// the settings map roundtrip used by merge and clone.
func stampCompactionInfinity(raw map[string]any, compaction *SettingsCompaction) {
	if compaction == nil {
		return
	}
	compactionMap, ok := raw["compaction"].(map[string]any)
	if !ok {
		compactionMap = map[string]any{}
		raw["compaction"] = compactionMap
	}
	if sentinel, ok := settingsInfinityValue(compaction.reserveTokensText); ok {
		compactionMap["reserveTokens"] = sentinel
	}
	if sentinel, ok := settingsInfinityValue(compaction.keepRecentTokensText); ok {
		compactionMap["keepRecentTokens"] = sentinel
	}
	if len(compaction.ModelOverrides) == 0 {
		return
	}
	overrides, _ := compactionMap["modelOverrides"].(map[string]any)
	if overrides == nil {
		overrides = map[string]any{}
		compactionMap["modelOverrides"] = overrides
	}
	for key, entry := range compaction.ModelOverrides {
		if sentinel, ok := settingsInfinityValue(entry.entryText); ok {
			overrides[key] = sentinel
			continue
		}
		reserveInfinity, hasReserveInfinity := settingsInfinityValue(entry.reserveTokensText)
		keepInfinity, hasKeepInfinity := settingsInfinityValue(entry.keepRecentTokensText)
		if !hasReserveInfinity && !hasKeepInfinity {
			continue
		}
		entryMap, ok := overrides[key].(map[string]any)
		if !ok {
			entryMap = map[string]any{}
			overrides[key] = entryMap
		}
		if hasReserveInfinity {
			entryMap["reserveTokens"] = reserveInfinity
		}
		if hasKeepInfinity {
			entryMap["keepRecentTokens"] = keepInfinity
		}
	}
}

func (settings *SettingsCompaction) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*settings = SettingsCompaction{}
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return errors.New("invalid compaction settings")
	}
	var parsed SettingsCompaction
	if raw, ok := fields["enabled"]; ok {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			parsed.enabledNull = true
		} else {
			var value bool
			if json.Unmarshal(raw, &value) == nil {
				parsed.Enabled = &value
			} else {
				parsed.enabledText = string(bytes.TrimSpace(raw))
			}
		}
	}
	// A token count is a JSON number, so 1e6 is 1000000; json.Unmarshal into
	// int64 rejects exponent notation and dropped the member, which made the
	// getter fall back to the default. A fraction or an out-of-range number is
	// kept as text so the getter can report it, as the reference's
	// Number.isSafeInteger check does.
	if raw, ok := fields["reserveTokens"]; ok {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			parsed.reserveTokensNull = true
		} else if value, ok := decodeSettingsTokenCount(raw); ok {
			parsed.ReserveTokens = &value
		} else {
			parsed.reserveTokensText = string(bytes.TrimSpace(raw))
		}
	}
	if raw, ok := fields["keepRecentTokens"]; ok {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			parsed.keepRecentTokensNull = true
		} else if value, ok := decodeSettingsTokenCount(raw); ok {
			parsed.KeepRecentTokens = &value
		} else {
			parsed.keepRecentTokensText = string(bytes.TrimSpace(raw))
		}
	}
	if raw, ok := fields["modelOverrides"]; ok {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			parsed.modelOverridesNull = true
		} else {
			var entries map[string]json.RawMessage
			if json.Unmarshal(raw, &entries) == nil {
				// Decode entry by entry: an entry that is not an object must not
				// discard its siblings, and the getter reports it.
				parsed.ModelOverrides = make(map[string]SettingsCompactionOverride, len(entries))
				for key, entryRaw := range entries {
					var entry SettingsCompactionOverride
					if json.Unmarshal(entryRaw, &entry) != nil {
						entry = SettingsCompactionOverride{entryText: string(bytes.TrimSpace(entryRaw))}
					}
					parsed.ModelOverrides[key] = entry
				}
				// Record the file's order: JSON.stringify writes a plain object
				// with array-index keys first, then its own order, and a save
				// round-trips this member (D717).
				if keys, _, err := readJSONObjectOrdered(raw); err == nil {
					parsed.modelOverridesOrder = jsnum.ObjectKeyOrder(keys)
				}
			} else {
				parsed.modelOverridesText = string(bytes.TrimSpace(raw))
			}
		}
	}
	*settings = parsed
	return nil
}

func (settings SettingsCompaction) MarshalJSON() ([]byte, error) {
	var builder strings.Builder
	builder.WriteByte('{')
	first := true
	// A numeric value the field could not store is written back verbatim, so a
	// save round-trip keeps reporting the invalid setting the reference would
	// keep re-reading from its own file.
	reserveTokens := any(settings.ReserveTokens)
	if settings.reserveTokensText != "" {
		reserveTokens = json.RawMessage(settings.reserveTokensText)
	}
	keepRecentTokens := any(settings.KeepRecentTokens)
	if settings.keepRecentTokensText != "" {
		keepRecentTokens = json.RawMessage(settings.keepRecentTokensText)
	}
	enabled := any(settings.Enabled)
	if settings.enabledText != "" {
		enabled = json.RawMessage(settings.enabledText)
	}
	modelOverrides := any(settings.orderedModelOverrides())
	if settings.modelOverridesText != "" {
		modelOverrides = json.RawMessage(settings.modelOverridesText)
	}
	for _, field := range []struct {
		name  string
		value any
		null  bool
	}{
		{"enabled", enabled, settings.enabledNull},
		{"reserveTokens", reserveTokens, settings.reserveTokensNull},
		{"keepRecentTokens", keepRecentTokens, settings.keepRecentTokensNull},
		{"modelOverrides", modelOverrides, settings.modelOverridesNull},
	} {
		if !field.null && isNilSettingsValue(field.value) {
			continue
		}
		if err := appendSettingsJSONField(&builder, &first, field.name, field.value, field.null); err != nil {
			return nil, err
		}
	}
	builder.WriteByte('}')
	return []byte(builder.String()), nil
}

// orderedModelOverrides renders the override map with its recorded file order.
// A map with no recorded order (built in memory rather than decoded) falls back to
// jsnum.ObjectKeyOrder over whatever keys it holds, which is what JSON.stringify
// would do for an object assembled in that order.
func (settings SettingsCompaction) orderedModelOverrides() any {
	if settings.ModelOverrides == nil {
		return settings.ModelOverrides
	}
	order := settings.modelOverridesOrder
	if len(order) == 0 {
		order = jsnum.ObjectKeyOrder(slices.Collect(maps.Keys(settings.ModelOverrides)))
	}
	var builder strings.Builder
	builder.WriteByte('{')
	first := true
	written := make(map[string]bool, len(settings.ModelOverrides))
	emit := func(key string) {
		value, ok := settings.ModelOverrides[key]
		if !ok || written[key] {
			return
		}
		written[key] = true
		if !first {
			builder.WriteByte(',')
		}
		first = false
		encodedKey, keyErr := ai.MarshalJSON(key)
		if keyErr != nil {
			encodedKey = []byte(`""`)
		}
		builder.Write(encodedKey)
		builder.WriteByte(':')
		encoded, err := ai.MarshalJSON(value)
		if err != nil {
			encoded = []byte("{}")
		}
		builder.Write(encoded)
	}
	for _, key := range order {
		emit(key)
	}
	for _, key := range jsnum.ObjectKeyOrder(slices.Collect(maps.Keys(settings.ModelOverrides))) {
		emit(key)
	}
	builder.WriteByte('}')
	return json.RawMessage(builder.String())
}

func isNilSettingsValue(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}

func appendSettingsJSONField(builder *strings.Builder, first *bool, name string, value any, explicitNull bool) error {
	key, err := ai.MarshalJSON(name)
	if err != nil {
		return err
	}
	encoded := []byte("null")
	if !explicitNull {
		encoded, err = ai.MarshalJSON(value)
		if err != nil {
			return err
		}
	}
	if !*first {
		builder.WriteByte(',')
	}
	*first = false
	builder.Write(key)
	builder.WriteByte(':')
	builder.Write(encoded)
	return nil
}

// SettingsBranchSummary are the branch-summary settings.
type SettingsBranchSummary struct {
	ReserveTokens *int64 `json:"reserveTokens,omitempty"`
	SkipPrompt    *bool  `json:"skipPrompt,omitempty"`
}

// SettingsProviderRetry are the provider-level retry settings.
type SettingsProviderRetry struct {
	TimeoutMS       *int64   `json:"timeoutMs,omitempty"`
	MaxRetries      *float64 `json:"maxRetries,omitempty"`
	MaxRetryDelayMS *int64   `json:"maxRetryDelayMs,omitempty"`
}

// SettingsRetry are the agent retry settings.
type SettingsRetry struct {
	Enabled *bool `json:"enabled,omitempty"`
	// MaxRetries is a float64 because the reference's schema is
	// `Type.Number()`, not an integer type, and `agent-session.ts` compares the
	// attempt count against it directly. A stored `2.7` therefore retries once
	// more than a truncated `2`: `_retryAttempt >= maxRetries` stops at 3, where
	// `>= 2` stops at 2.
	MaxRetries      *float64               `json:"maxRetries,omitempty"`
	BaseDelayMS     *int64                 `json:"baseDelayMs,omitempty"`
	MaxAgentDelayMS *int64                 `json:"maxAgentDelayMs,omitempty"`
	Provider        *SettingsProviderRetry `json:"provider,omitempty"`
}

// SettingsTerminal are the terminal/TUI settings.
type SettingsTerminal struct {
	ShowImages           *bool `json:"showImages,omitempty"`
	ImageWidthCells      *int  `json:"imageWidthCells,omitempty"`
	ClearOnShrink        *bool `json:"clearOnShrink,omitempty"`
	ShowTerminalProgress *bool `json:"showTerminalProgress,omitempty"`
	// Hyperlinks is a bool or the string "auto".
	Hyperlinks any `json:"hyperlinks,omitempty"`
	// Images is "kitty" | "iterm2" | "auto" | false.
	Images any `json:"images,omitempty"`
	// TrueColor is a bool or the string "auto".
	TrueColor any `json:"trueColor,omitempty"`
}

// SettingsImages are the image settings.
type SettingsImages struct {
	AutoResize  *bool `json:"autoResize,omitempty"`
	BlockImages *bool `json:"blockImages,omitempty"`
}

// SettingsThinkingBudgets are per-level thinking token budgets.
type SettingsThinkingBudgets struct {
	Minimal *int64 `json:"minimal,omitempty"`
	Low     *int64 `json:"low,omitempty"`
	Medium  *int64 `json:"medium,omitempty"`
	High    *int64 `json:"high,omitempty"`
}

// SettingsMarkdown are the markdown rendering settings.
type SettingsMarkdown struct {
	CodeBlockIndent *string `json:"codeBlockIndent,omitempty"`
	Mermaid         *string `json:"mermaid,omitempty"`
	ShowLinkUrls    *bool   `json:"showLinkUrls,omitempty"`
}

// SettingsWarnings are the warning toggles.
type SettingsWarnings struct {
	AnthropicExtraUsage *bool `json:"anthropicExtraUsage,omitempty"`
}

// SettingsNotices is upstream's NoticeSettings as stored: one optional toggle
// per transcript notice (pi v1.6.1 settings-schema.ts NoticeSettingsSchema).
type SettingsNotices struct {
	CacheMisses     *bool `json:"cacheMisses,omitempty"`
	CacheWarming    *bool `json:"cacheWarming,omitempty"`
	CompactionCosts *bool `json:"compactionCosts,omitempty"`
	ReasoningDrops  *bool `json:"reasoningDrops,omitempty"`
}

// NoticeSettings is upstream's Required<NoticeSettings>: every transcript
// notice with its default (all off) filled in.
type NoticeSettings struct {
	CacheMisses     bool `json:"cacheMisses"`
	CacheWarming    bool `json:"cacheWarming"`
	CompactionCosts bool `json:"compactionCosts"`
	ReasoningDrops  bool `json:"reasoningDrops"`
}

// NoticeKeys lists the transcript notices in their settings order.
var NoticeKeys = []string{"cacheMisses", "cacheWarming", "compactionCosts", "reasoningDrops"}

// QuietStartupSetting is upstream's QuietStartup: the boolean toggle or the
// "header" mode that keeps only the startup header. Unknown values read as
// false so one odd value can never fail the whole settings parse, and the raw
// value stays in the file until the setting is modified.
type QuietStartupSetting struct {
	// Enabled is the value `true` (silence everything).
	Enabled bool
	// Header is the value `"header"` (keep only the startup header).
	Header bool
}

// MarshalJSON writes the union the way upstream serializes it.
func (q QuietStartupSetting) MarshalJSON() ([]byte, error) {
	if q.Header {
		return []byte(`"header"`), nil
	}
	if q.Enabled {
		return []byte("true"), nil
	}
	return []byte("false"), nil
}

// UnmarshalJSON accepts a boolean or "header"; anything else reads as false.
func (q *QuietStartupSetting) UnmarshalJSON(data []byte) error {
	var boolean bool
	if err := json.Unmarshal(data, &boolean); err == nil {
		q.Enabled = boolean
		q.Header = false
		return nil
	}
	var text string
	if err := json.Unmarshal(data, &text); err == nil && text == "header" {
		q.Header = true
		q.Enabled = false
	}
	return nil
}

// QuietStartupValueString renders the union for the settings selector row
// (upstream's String(config.quietStartup)).
func QuietStartupValueString(setting QuietStartupSetting) string {
	if setting.Header {
		return "header"
	}
	if setting.Enabled {
		return "true"
	}
	return "false"
}

// QuietStartupFromString parses a settings-selector value.
func QuietStartupFromString(value string) QuietStartupSetting {
	switch value {
	case "true":
		return QuietStartupSetting{Enabled: true}
	case "header":
		return QuietStartupSetting{Header: true}
	}
	return QuietStartupSetting{}
}

// Settings is the settings document (upstream Settings). Optional fields are
// pointers so absent settings stay absent in the persisted JSON.
type Settings struct {
	LastChangelogVersion *string `json:"lastChangelogVersion,omitempty"`
	// CacheWarming is the prompt-cache warming mode; global only because each
	// refresh costs money (default "streaming").
	CacheWarming         *string `json:"cacheWarming,omitempty"`
	DefaultProvider      *string `json:"defaultProvider,omitempty"`
	DefaultModel         *string `json:"defaultModel,omitempty"`
	DefaultThinkingLevel *string `json:"defaultThinkingLevel,omitempty"`
	// ModelThinkingLevels maps "provider/modelId" to a level.
	ModelThinkingLevels map[string]string      `json:"modelThinkingLevels,omitempty"`
	Transport           *string                `json:"transport,omitempty"`
	SteeringMode        *string                `json:"steeringMode,omitempty"`
	FollowUpMode        *string                `json:"followUpMode,omitempty"`
	Theme               *string                `json:"theme,omitempty"`
	Compaction          *SettingsCompaction    `json:"compaction,omitempty"`
	BranchSummary       *SettingsBranchSummary `json:"branchSummary,omitempty"`
	Retry               *SettingsRetry         `json:"retry,omitempty"`
	HideThinkingBlock   *bool                  `json:"hideThinkingBlock,omitempty"`
	ExternalEditor      *string                `json:"externalEditor,omitempty"`
	ShellPath           *string                `json:"shellPath,omitempty"`
	QuietStartup        *QuietStartupSetting   `json:"quietStartup,omitempty"`
	DefaultProjectTrust *string                `json:"defaultProjectTrust,omitempty"`
	ShellCommandPrefix  *string                `json:"shellCommandPrefix,omitempty"`
	NpmCommand          []string               `json:"npmCommand,omitempty"`
	CollapseChangelog   *bool                  `json:"collapseChangelog,omitempty"`
	EnableAnalytics     *bool                  `json:"enableAnalytics,omitempty"`
	TrackingID          *string                `json:"trackingId,omitempty"`
	// DeviceID is this installation's stable UUID, created on first use for
	// the agent-host id (Sign in with ChatGPT). Global only, so a committed
	// project settings file cannot pin every clone to the same id.
	DeviceID *string `json:"deviceId,omitempty"`
	// Packages is an array of strings or package source filter objects.
	Packages            []any    `json:"packages,omitempty"`
	Extensions          []string `json:"extensions,omitempty"`
	Skills              []string `json:"skills,omitempty"`
	Prompts             []string `json:"prompts,omitempty"`
	Themes              []string `json:"themes,omitempty"`
	EnableSkillCommands *bool    `json:"enableSkillCommands,omitempty"`
	// GoalFeature enables the builtin session-goal controller and its tools
	// (get_goal, set_goal); pier-only and opt-in (D496). Global only, so a
	// committed project file cannot turn a clone's agent goal work on or off.
	GoalFeature *bool `json:"goalFeature,omitempty"`
	LoopFeature *bool `json:"loopFeature,omitempty"`
	// BackgroundToolCalls names how long a foreground tool call may run before the
	// harness backgrounds it: "off", or a Go duration such as "1m" (D538).
	BackgroundToolCalls        *string                  `json:"backgroundToolCalls,omitempty"`
	Terminal                   *SettingsTerminal        `json:"terminal,omitempty"`
	Images                     *SettingsImages          `json:"images,omitempty"`
	EnabledModels              []string                 `json:"enabledModels,omitempty"`
	DefaultTools               []string                 `json:"defaultTools,omitempty"`
	DoubleEscapeAction         *string                  `json:"doubleEscapeAction,omitempty"`
	TreeFilterMode             *string                  `json:"treeFilterMode,omitempty"`
	ThinkingBudgets            *SettingsThinkingBudgets `json:"thinkingBudgets,omitempty"`
	EditorPaddingX             *int                     `json:"editorPaddingX,omitempty"`
	OutputPad                  *int                     `json:"outputPad,omitempty"`
	AutocompleteMaxVisible     *int                     `json:"autocompleteMaxVisible,omitempty"`
	ShowHardwareCursor         *bool                    `json:"showHardwareCursor,omitempty"`
	Markdown                   *SettingsMarkdown        `json:"markdown,omitempty"`
	Warnings                   *SettingsWarnings        `json:"warnings,omitempty"`
	Notices                    *SettingsNotices         `json:"notices,omitempty"`
	SessionDir                 *string                  `json:"sessionDir,omitempty"`
	HTTPProxy                  *string                  `json:"httpProxy,omitempty"`
	HTTPIdleTimeoutMS          any                      `json:"httpIdleTimeoutMs,omitempty"`
	WebsocketConnectTimeoutMS  any                      `json:"websocketConnectTimeoutMs,omitempty"`
	TuiMode                    *string                  `json:"tuiMode,omitempty"`
	FullscreenExitOutput       *string                  `json:"fullscreenExitOutput,omitempty"`
	FullscreenScrollbar        *string                  `json:"fullscreenScrollbar,omitempty"`
	FullscreenCopyOnSelect     *bool                    `json:"fullscreenCopyOnSelect,omitempty"`
	FullscreenWheelScrollLines *tui.WheelScrollLines    `json:"fullscreenWheelScrollLines,omitempty"`
}

// SettingsScope names one settings scope.
type SettingsScope = string

const (
	SettingsScopeGlobal  SettingsScope = "global"
	SettingsScopeProject SettingsScope = "project"
)

// SettingsStorage is the locked settings storage contract.
type SettingsStorage interface {
	// WithLock runs fn under the scope's lock; the returned string (when
	// non-nil) replaces the stored content.
	WithLock(scope SettingsScope, fn func(current *string) *string) error
}

// SettingsError is one recorded settings failure.
type SettingsError struct {
	Scope SettingsScope
	Path  string
	Error error
}

// FileSettingsStorage persists global and project settings files.
type FileSettingsStorage struct {
	GlobalSettingsPath  string
	ProjectSettingsPath string
}

// NewFileSettingsStorage builds file storage for a cwd and agent dir. The
// reference constructor resolves both against the process cwd for the same
// reason resolvePath does.
func NewFileSettingsStorage(cwd, agentDir string) *FileSettingsStorage {
	resolvedCwd := ResolvePath(cwd, "", PathInputOptions{})
	resolvedAgentDir := ResolvePath(agentDir, "", PathInputOptions{})
	return &FileSettingsStorage{
		GlobalSettingsPath:  filepath.Join(resolvedAgentDir, "settings.json"),
		ProjectSettingsPath: filepath.Join(resolvedCwd, ConfigDirName, "settings.json"),
	}
}

// WithLock reads, optionally writes, and unlocks one settings file.
func (s *FileSettingsStorage) WithLock(scope SettingsScope, fn func(current *string) *string) error {
	path := s.GlobalSettingsPath
	if scope == SettingsScopeProject {
		path = s.ProjectSettingsPath
	}
	// D283: unlike JS's synchronous withLock callbacks, Go callers can race
	// even on the first write. Create the parent and lock before reading,
	// including read-only loads, rather than invoking the callback unlocked.
	// D300: global settings share a directory with credentials and trust data,
	// so harden it even when an older process created it with broad permissions.
	var dirErr error
	if scope == SettingsScopeGlobal {
		dirErr = ensurePrivateDirectory(filepath.Dir(path))
	} else if !PathExists(filepath.Dir(path)) {
		// D283 (amended): a missing project config directory is not created for a
		// read, so opening a workspace leaves no .pi/ behind. The settings file
		// cannot exist either, so a callback with nothing to write needs no lock.
		next := fn(nil)
		if next == nil {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			return err
		}
		// A writer that created the file in between wins the lock first: its
		// content is the current state, so the callback runs again on it.
		return lockedSettingsUpdate(scope, path, func(current *string) *string {
			if current == nil {
				return next
			}
			return fn(current)
		})
	} else {
		dirErr = os.MkdirAll(filepath.Dir(path), 0o777)
	}
	if dirErr != nil {
		return dirErr
	}
	return lockedSettingsUpdate(scope, path, fn)
}

// lockedSettingsUpdate locks one settings file, reads it, and writes what fn
// returns (nothing when fn returns nil).
func lockedSettingsUpdate(scope SettingsScope, path string, fn func(current *string) *string) error {
	lock, err := acquireLockWithRetry(path)
	if err != nil {
		return err
	}
	defer lock.release()

	var current *string
	content, err := os.ReadFile(path)
	if err == nil {
		text := string(content)
		current = &text
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	next := fn(current)
	if next == nil {
		return nil
	}
	// A suspended holder may resume after its stale lock was reclaimed. Do not
	// let it commit over the settings being written by the successor.
	if !lock.stillOwned() {
		return fmt.Errorf("settings lock was lost before committing %s", path)
	}
	return saveSettingsContent(scope, path, *next)
}

// saveSettingsContent writes one settings file for its scope: the global file
// is private (0600), a project file keeps the shared mode it always had (0666,
// masked by the umask).
func saveSettingsContent(scope SettingsScope, path, content string) error {
	if scope == SettingsScopeGlobal {
		return writePrivateFile(path, []byte(content))
	}
	return replaceFileAtomically(path, []byte(content), 0o666)
}

type settingsFileLock struct {
	path  string
	owned os.FileInfo
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
}

func (lock *settingsFileLock) stillOwned() bool {
	current, err := os.Stat(lock.path)
	return err == nil && os.SameFile(lock.owned, current)
}

func (lock *settingsFileLock) release() {
	lock.once.Do(func() {
		close(lock.stop)
		<-lock.done
		if lock.stillOwned() {
			_ = os.Remove(lock.path)
		}
	})
}

// acquireLockWithRetry mirrors proper-lockfile's lockSync plus upstream's
// 10 attempts with 20ms delays.
func acquireLockWithRetry(path string) (*settingsFileLock, error) {
	const maxAttempts = 10
	const delay = 20 * time.Millisecond
	lockPath := path + ".lock"
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		err := os.Mkdir(lockPath, 0o700)
		if errors.Is(err, os.ErrExist) {
			info, statErr := os.Stat(lockPath)
			if statErr == nil && time.Since(info.ModTime()) > 10*time.Second {
				// Remove only the stale artifact, never its contents. Regular
				// files are locks left by older Pier versions.
				if removeErr := os.Remove(lockPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					return nil, removeErr
				}
				err = os.Mkdir(lockPath, 0o700)
			}
		}
		if err == nil {
			return maintainSettingsLock(lockPath)
		}
		if !errors.Is(err, os.ErrExist) || attempt == maxAttempts {
			return nil, err
		}
		lastErr = err
		time.Sleep(delay)
	}
	return nil, lastErr
}

// maintainSettingsLock mirrors proper-lockfile's five-second lease refresh.
// Stop and join the refresher before removal, so it cannot touch a later owner.
func maintainSettingsLock(path string) (*settingsFileLock, error) {
	owned, err := os.Stat(path)
	if err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	lock := &settingsFileLock{path: path, owned: owned, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(lock.done)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-lock.stop:
				return
			case now := <-ticker.C:
				if !lock.stillOwned() {
					return
				}
				if err := os.Chtimes(path, now, now); err != nil {
					return
				}
			}
		}
	}()
	return lock, nil
}

// InMemorySettingsStorage is the process-local storage backend.
type InMemorySettingsStorage struct {
	mu      sync.Mutex
	global  *string
	project *string
}

// WithLock runs fn against the in-memory content.
func (s *InMemorySettingsStorage) WithLock(scope SettingsScope, fn func(current *string) *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.global
	if scope == SettingsScopeProject {
		current = s.project
	}
	next := fn(current)
	if next == nil {
		return nil
	}
	if scope == SettingsScopeProject {
		s.project = next
	} else {
		s.global = next
	}
	return nil
}

// SettingsManagerCreateOptions configure a manager.
type SettingsManagerCreateOptions struct {
	// ProjectTrusted defaults to true.
	ProjectTrusted *bool
	// PersistQueue, when non-nil, moves settings persistence off the calling
	// goroutine through the internal/offloop uniform mechanism: the storage
	// roundtrip (lock retries, file read and write) runs on the queue's worker
	// in submission order. Interactive mode wires one here because its callers
	// are the UI loop, which must never block; nil (the default) keeps
	// persistence synchronous for one-shot consumers. A manager with a queue
	// must have FlushPersists called before process exit.
	PersistQueue *offloop.Queue
}

// SettingsManager is the scoped settings facade (upstream SettingsManager).
//
// Upstream serializes writes through a promise queue because its storage is
// asynchronous; Go storage is synchronous, so writes run inline under the
// manager lock and failures are recorded (never thrown from save), matching the
// observable behavior (errors surface through DrainErrors). With a PersistQueue
// the storage roundtrip moves off the calling goroutine (the UI loop), ordered
// by the queue; the snapshot and modified sets are still taken under the
// manager lock, so the in-memory view stays authoritative the moment SetX
// returns.
type SettingsManager struct {
	mu sync.Mutex

	storage         SettingsStorage
	persistQueue    *offloop.Queue
	globalSettings  *Settings
	projectSettings *Settings
	// settings is the merged view. It is replaced, never mutated in place
	// (each merge builds a fresh deep copy), so setMerged also publishes it
	// to merged, which getters read without taking mu.
	settings       *Settings
	merged         atomic.Pointer[Settings]
	projectTrusted bool
	// projectBinding separates dirty-state acknowledgments across RebindProject.
	projectBinding uint64

	modifiedFields        map[string]bool
	modifiedNestedFields  map[string]map[string]bool
	modifiedProjectFields map[string]bool
	modifiedProjectNested map[string]map[string]bool
	// nestedOrder records the order nested keys were set, per field and scope.
	// Upstream assigns into the parsed JSON object, so a new nested key lands
	// after the ones the file already had, in the order it was set.
	nestedOrder        map[string][]string
	nestedProjectOrder map[string][]string

	globalSettingsLoadError  error
	projectSettingsLoadError error
	// projectRejected lists project setting paths whose JSON null or unsupported
	// value cannot be represented directly; they mask inherited global values.
	projectRejected []string
	// globalRejected records the same paths for the global scope, so getters
	// such as GetDefaultTools can tell null apart from an absent member.
	globalRejected []string
	errors         []SettingsError
	settingsPaths  map[SettingsScope]string

	// cwd and agentDir are the resolved scope roots: with them the manager can be
	// re-pointed at another project (RebindProject).
	cwd      string
	agentDir string
}

// setMerged replaces the merged view (caller holds mu).
func (m *SettingsManager) setMerged(settings *Settings) {
	m.settings = settings
	m.merged.Store(settings)
}

// Cwd is the project directory this manager's project scope belongs to. It is
// empty for a manager built over arbitrary storage (in-memory or a test's).
func (m *SettingsManager) Cwd() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cwd
}

// NewSettingsManagerFromFiles loads settings from the standard paths.
func NewSettingsManagerFromFiles(cwd, agentDir string, options SettingsManagerCreateOptions) *SettingsManager {
	if agentDir == "" {
		agentDir = GetAgentDir()
	}
	resolvedCwd := ResolvePath(cwd, "", PathInputOptions{})
	resolvedAgentDir := ResolvePath(agentDir, "", PathInputOptions{})
	storage := NewFileSettingsStorage(resolvedCwd, resolvedAgentDir)
	manager := newSettingsManagerFromStorage(storage, options, settingsPathsFor(resolvedCwd, resolvedAgentDir))
	manager.cwd = resolvedCwd
	manager.agentDir = resolvedAgentDir
	return manager
}

// settingsPathsFor is where the two scopes' files live for a cwd and agent dir.
func settingsPathsFor(resolvedCwd, resolvedAgentDir string) map[SettingsScope]string {
	return map[SettingsScope]string{
		SettingsScopeGlobal:  filepath.Join(resolvedAgentDir, "settings.json"),
		SettingsScopeProject: filepath.Join(resolvedCwd, ConfigDirName, "settings.json"),
	}
}

// RebindProject points the manager at another cwd's project settings, under that
// cwd's trust decision, keeping the global scope.
//
// Upstream builds a whole settings manager per cwd — main.ts's createRuntime runs
// once per session runtime, so switching to a session from another directory
// gets that directory's settings, resources and trust. This port has one manager
// per process (D160), so the project half is re-pointed here instead; the
// callers that cache the manager keep working, and there is no holder to miss.
func (m *SettingsManager) RebindProject(cwd string, trusted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	resolvedCwd := ResolvePath(cwd, "", PathInputOptions{})
	resolvedAgentDir := m.agentDir
	if resolvedAgentDir == "" {
		resolvedAgentDir = ResolvePath(GetAgentDir(), "", PathInputOptions{})
	}
	m.cwd = resolvedCwd
	m.agentDir = resolvedAgentDir
	m.storage = NewFileSettingsStorage(resolvedCwd, resolvedAgentDir)
	m.settingsPaths = settingsPathsFor(resolvedCwd, resolvedAgentDir)
	m.projectBinding++
	m.applyProjectTrustLocked(trusted)
}

func newSettingsManagerFromStorage(storage SettingsStorage, options SettingsManagerCreateOptions, paths map[SettingsScope]string) *SettingsManager {
	projectTrusted := true
	if options.ProjectTrusted != nil {
		projectTrusted = *options.ProjectTrusted
	}
	globalLoad, globalRejected, globalErr := tryLoadFromStorageWithRejects(storage, SettingsScopeGlobal, true)
	projectLoad, projectRejected, projectErr := tryLoadFromStorageWithRejects(storage, SettingsScopeProject, projectTrusted)

	manager := &SettingsManager{
		storage:                  storage,
		persistQueue:             options.PersistQueue,
		globalSettings:           globalLoad,
		projectSettings:          projectLoad,
		projectTrusted:           projectTrusted,
		modifiedFields:           map[string]bool{},
		modifiedNestedFields:     map[string]map[string]bool{},
		modifiedProjectFields:    map[string]bool{},
		modifiedProjectNested:    map[string]map[string]bool{},
		globalSettingsLoadError:  globalErr,
		projectSettingsLoadError: projectErr,
		projectRejected:          projectRejected,
		globalRejected:           globalRejected,
		settingsPaths:            paths,
	}
	manager.setMerged(mergeSettingsWithRejects(manager.globalSettings, manager.projectSettings, manager.projectRejected))
	if globalErr != nil {
		manager.recordError(SettingsScopeGlobal, globalErr)
	}
	if projectErr != nil {
		manager.recordError(SettingsScopeProject, projectErr)
	}
	return manager
}

// NewInMemorySettingsManager builds a manager with in-memory settings.
func NewInMemorySettingsManager(settings *Settings, options SettingsManagerCreateOptions) *SettingsManager {
	storage := &InMemorySettingsStorage{}
	initial := MigrateSettings(settings)
	content := marshalSettingsIndent(initial)
	_ = storage.WithLock(SettingsScopeGlobal, func(*string) *string { return &content })
	return newSettingsManagerFromStorage(storage, options, nil)
}

// loadFromStorageWithRejects loads one scope and reports the known members the
// typed settings could not hold.
func loadFromStorageWithRejects(storage SettingsStorage, scope SettingsScope, projectTrusted bool) (*Settings, []string, error) {
	if scope == SettingsScopeProject && !projectTrusted {
		return &Settings{}, nil, nil
	}
	var content *string
	if err := storage.WithLock(scope, func(current *string) *string {
		content = current
		return nil
	}); err != nil {
		return nil, nil, err
	}
	if content == nil || *content == "" {
		return &Settings{}, nil, nil
	}
	// The reference reads this file with JSON.parse (settings-manager.ts:382),
	// so a number outside float64 range becomes Infinity and only the member
	// that cannot hold it is dropped. encoding/json would reject the whole
	// document and discard every real setting (D844).
	raw, err := parseSettingsRecord(*content)
	if err != nil {
		return nil, nil, err
	}
	settings, rejected := migrateSettingsRawWithRejects(raw)
	return settings, rejected, nil
}

// parseSettingsRecord reads a settings document the way JSON.parse does, so an
// out-of-range number becomes Infinity instead of failing the whole document.
// It keeps the reference's two distinct failures: malformed JSON versus valid
// JSON that is not an object.
func parseSettingsRecord(content string) (map[string]any, error) {
	text := StripBom(content)
	if raw, ok := ai.ParseJavaScriptRecord([]byte(text)); ok {
		return raw, nil
	}
	var probe any
	if err := json.Unmarshal([]byte(text), &probe); err != nil {
		return nil, err
	}
	return nil, errors.New("Invalid settings: expected an object")
}

// tryLoadFromStorageWithRejects loads the settings and reports the rejected
// member names.
func tryLoadFromStorageWithRejects(storage SettingsStorage, scope SettingsScope, projectTrusted bool) (*Settings, []string, error) {
	settings, rejected, err := loadFromStorageWithRejects(storage, scope, projectTrusted)
	if err != nil {
		return &Settings{}, nil, err
	}
	return settings, rejected, nil
}

// StripBom removes a leading UTF-8 BOM.
func StripBom(content string) string {
	_, text := SplitBom(content)
	return text
}

// MigrateSettings applies the legacy-format migrations to a settings value.
//
// Upstream mutates a JS object; the Go port round-trips through a JSON map so
// unknown and future keys survive the migration untouched.
func MigrateSettings(settings *Settings) *Settings {
	if settings == nil {
		return &Settings{}
	}
	raw := settingsToMap(settings)
	return MigrateSettingsRaw(raw)
}

// MigrateSettingsRaw parses a raw settings object after the legacy-key
// migrations (upstream migrateSettings). Decoding is member by member, so a
// value the typed struct cannot hold (for example `"enabled": "yes"`) only
// leaves that member at its zero value instead of discarding the whole file,
// which is what the reference's per-member defaults do.
func MigrateSettingsRaw(settings map[string]any) *Settings {
	migrated, _ := migrateSettingsRawWithRejects(settings)
	return migrated
}

// migrateSettingsRawWithRejects is MigrateSettingsRaw plus the known member
// names whose value the typed struct could not hold.
func migrateSettingsRawWithRejects(settings map[string]any) (*Settings, []string) {
	settings = migrateSettingsMap(settings)
	// JSON.parse admits ±Infinity in a member the typed settings do not read,
	// but ai.MarshalJSON cannot encode it; dropping those members keeps every
	// real setting instead of abandoning the whole document (D844).
	encoded, err := ai.MarshalJSON(stripNonFiniteNumbers(settings))
	if err != nil {
		return &Settings{}, nil
	}
	out := &Settings{}
	rejected := decodeSettingsTolerantWithRejects(encoded, out)
	// Preserve present timeout values that the JSON encoder had to drop or turn
	// into null: explicit null and ±Infinity become sentinels the getter names.
	for _, name := range []string{"httpIdleTimeoutMs", "websocketConnectTimeoutMs"} {
		value, present := settings[name]
		if !present {
			continue
		}
		field := &out.HTTPIdleTimeoutMS
		if name == "websocketConnectTimeoutMs" {
			field = &out.WebsocketConnectTimeoutMS
		}
		switch typed := value.(type) {
		case settingsTimeoutNull, settingsTimeoutInfinity:
			*field = typed
		case nil:
			*field = settingsTimeoutNull{}
		case float64:
			if math.IsInf(typed, 0) {
				*field = settingsTimeoutInfinity{negative: typed < 0}
			}
		}
	}
	if rawCompaction, present := settings["compaction"]; present {
		if restored, ok := decodeSettingsCompactionRaw(rawCompaction); ok {
			out.Compaction = restored
		}
	}
	return out, rejected
}

// mergeSettingsWithRejects merges the scopes, then zeroes the members a project
// value shadowed without being representable: upstream's project value overrides
// the global one and the getter falls back to its default.
func mergeSettingsWithRejects(global, project *Settings, rejected []string) *Settings {
	merged := DeepMergeSettings(global, project)
	for _, name := range rejected {
		clearSettingsMember(merged, name)
	}
	return merged
}

// migrateSettingsMap applies the legacy-key migrations to a raw settings
// object (the map half of upstream migrateSettings). The port's persist path
// merges into this map rather than re-marshalling the typed struct, so a value
// the struct cannot represent survives a save.
func migrateSettingsMap(settings map[string]any) map[string]any {
	if settings == nil {
		settings = map[string]any{}
	}
	// queueMode -> steeringMode
	if _, ok := settings["queueMode"]; ok {
		if _, hasSteering := settings["steeringMode"]; !hasSteering {
			settings["steeringMode"] = settings["queueMode"]
			delete(settings, "queueMode")
		}
	}
	// legacy websockets boolean -> transport enum
	if _, hasTransport := settings["transport"]; !hasTransport {
		if websockets, ok := settings["websockets"].(bool); ok {
			if websockets {
				settings["transport"] = "websocket"
			} else {
				settings["transport"] = "sse"
			}
			delete(settings, "websockets")
		}
	}
	// showCacheMissNotices -> notices.*; keys already set in notices win
	// (settings-manager.ts, pi v1.6.1). The legacy key is dropped even when it
	// is not a boolean.
	if shown, ok := settings["showCacheMissNotices"].(bool); ok {
		notices, _ := settings["notices"].(map[string]any)
		merged := map[string]any{}
		for _, key := range NoticeKeys {
			merged[key] = shown
		}
		maps.Copy(merged, notices)
		settings["notices"] = merged
	}
	delete(settings, "showCacheMissNotices")
	// legacy skills object -> array
	if rawSkills, ok := settings["skills"]; ok {
		if skillsSettings, isObject := rawSkills.(map[string]any); isObject {
			if enable, hasEnable := skillsSettings["enableSkillCommands"]; hasEnable {
				if _, hasTopLevel := settings["enableSkillCommands"]; !hasTopLevel {
					settings["enableSkillCommands"] = enable
				}
			}
			if directories, isArray := skillsSettings["customDirectories"].([]any); isArray && len(directories) > 0 {
				settings["skills"] = directories
			} else {
				delete(settings, "skills")
			}
		}
	}
	// retry.maxDelayMs -> retry.provider.maxRetryDelayMs
	if rawRetry, ok := settings["retry"].(map[string]any); ok {
		provider, _ := rawRetry["provider"].(map[string]any)
		if maxDelay, isNumber := rawRetry["maxDelayMs"].(float64); isNumber {
			var hasProviderMax bool
			if provider != nil {
				if value, has := provider["maxRetryDelayMs"]; has && value != nil {
					hasProviderMax = true
				}
			}
			if !hasProviderMax {
				merged := map[string]any{}
				maps.Copy(merged, provider)
				merged["maxRetryDelayMs"] = maxDelay
				rawRetry["provider"] = merged
			}
		}
		delete(rawRetry, "maxDelayMs")
	}
	return settings
}

func settingsToMap(settings *Settings) map[string]any {
	encoded, err := settings.marshalOrdered()
	if err != nil {
		return map[string]any{}
	}
	var raw map[string]any
	if err := json.Unmarshal(encoded, &raw); err != nil {
		return map[string]any{}
	}
	for _, timeout := range []struct {
		key   string
		value any
	}{
		{"httpIdleTimeoutMs", settings.HTTPIdleTimeoutMS},
		{"websocketConnectTimeoutMs", settings.WebsocketConnectTimeoutMS},
	} {
		if isSettingsTimeoutSentinel(timeout.value) {
			raw[timeout.key] = timeout.value
			continue
		}
		if number, ok := timeout.value.(float64); ok && math.IsInf(number, 0) {
			raw[timeout.key] = settingsTimeoutInfinity{negative: number < 0}
		}
	}
	stampCompactionInfinity(raw, settings.Compaction)
	return raw
}

func mapToSettings(raw map[string]any) *Settings {
	httpTimeout := raw["httpIdleTimeoutMs"]
	wsTimeout := raw["websocketConnectTimeoutMs"]
	encoded, err := ai.MarshalJSON(raw)
	if err != nil {
		return &Settings{}
	}
	var out Settings
	if err := json.Unmarshal(encoded, &out); err != nil {
		return &Settings{}
	}
	if isSettingsTimeoutSentinel(httpTimeout) {
		out.HTTPIdleTimeoutMS = httpTimeout
	}
	if isSettingsTimeoutSentinel(wsTimeout) {
		out.WebsocketConnectTimeoutMS = wsTimeout
	}
	if rawCompaction, present := raw["compaction"]; present {
		if restored, ok := decodeSettingsCompactionRaw(rawCompaction); ok {
			out.Compaction = restored
		}
	}
	return &out
}

// DefaultToolNames are the tools enabled at startup when defaultTools does not
// change them (upstream DEFAULT_TOOL_NAMES).
var DefaultToolNames = []string{"read", "bash", "edit", "write"}

func isToolModifier(entry string) bool {
	return strings.HasPrefix(entry, "+") || strings.HasPrefix(entry, "-")
}

func overridesOnlyToolModifiers(entries []string) bool {
	for _, entry := range entries {
		if !isToolModifier(entry) {
			return false
		}
	}
	return true
}

func toolListError(entries []string) string {
	modifiers := 0
	for _, entry := range entries {
		if isToolModifier(entry) {
			modifiers++
		}
	}
	if modifiers == 0 {
		return ""
	}
	if modifiers < len(entries) {
		return "tool names cannot be mixed with +name or -name entries"
	}
	for _, entry := range entries {
		if strings.Contains(entry, "*") {
			return fmt.Sprintf("+name and -name entries take exact tool names, not patterns: %s", entry)
		}
	}
	return ""
}

func applyToolModifiers(base, entries []string) []string {
	tools := append([]string{}, base...)
	for _, entry := range entries {
		if !isToolModifier(entry) {
			continue
		}
		name := entry[1:]
		index := indexOf(tools, name)
		if strings.HasPrefix(entry, "+") && index == -1 && name != "" {
			tools = append(tools, name)
		} else if strings.HasPrefix(entry, "-") && index != -1 {
			tools = append(tools[:index], tools[index+1:]...)
		}
	}
	return tools
}

// mergeDefaultTools merges two defaultTools layers: a list of only +name/-name
// entries appends to the inherited list, anything else replaces it, and a layer
// that does not set defaultTools keeps the inherited one (upstream
// mergeDefaultTools checks `overrides === undefined` first). callers assign the
// result only when it is non-nil, so returning nil here would drop the base.
func mergeDefaultTools(base, overrides []string) []string {
	if overrides == nil {
		return base
	}
	if !overridesOnlyToolModifiers(overrides) {
		return overrides
	}
	return append(append([]string{}, base...), overrides...)
}

// resolveDefaultTools resolves a merged defaultTools list: plain names replace
// DefaultToolNames, then +name adds and -name removes a tool in list order
// (upstream resolveDefaultTools).
func resolveDefaultTools(entries []string) []string {
	plain := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !isToolModifier(entry) {
			plain = append(plain, entry)
		}
	}
	base := plain
	if len(plain) == 0 && len(entries) > 0 {
		base = DefaultToolNames
	}
	return applyToolModifiers(base, entries)
}

// DeepMergeSettings deep-merges overrides onto base; nested objects merge
// recursively and arrays/primitives replace (upstream deepMergeSettings).
func DeepMergeSettings(base, overrides *Settings) *Settings {
	if base == nil {
		base = &Settings{}
	}
	if overrides == nil {
		return cloneSettings(base)
	}
	merged := deepMergeObjects(settingsToMap(base), settingsToMap(overrides))
	result := mapToSettings(merged)
	// defaultTools is the one array that merges: a modifier-only override layers
	// on the inherited selection instead of replacing it.
	if tools := mergeDefaultTools(base.DefaultTools, overrides.DefaultTools); tools != nil {
		result.DefaultTools = tools
	}
	return result
}

func deepMergeObjects(base, overrides map[string]any) map[string]any {
	result := make(map[string]any, len(base)+len(overrides))
	maps.Copy(result, base)
	for key, overrideValue := range overrides {
		baseValue, has := result[key]
		baseObject, baseIsObject := baseValue.(map[string]any)
		overrideObject, overrideIsObject := overrideValue.(map[string]any)
		if has && baseIsObject && overrideIsObject {
			result[key] = deepMergeObjects(baseObject, overrideObject)
			continue
		}
		result[key] = overrideValue
	}
	return result
}

func cloneSettings(settings *Settings) *Settings {
	return mapToSettings(settingsToMap(settings))
}

// marshalOrdered renders settings as a JSON object in declaration order,
// omitting unset optional fields but keeping explicitly false/0/"" values and
// empty arrays (upstream distinguishes undefined from falsy settings).
//
// Settings' JSON tags are the single schema for field names and ordering.
// Persistence separately retains the existing file's key order when merging.
func (s *Settings) marshalOrdered() ([]byte, error) {
	if s == nil {
		return []byte("{}"), nil
	}
	object := orderedObject{}
	value := reflect.ValueOf(s).Elem()
	for i, key := range settingsDeclarationOrder() {
		raw := value.Field(i).Interface()
		// JSON.stringify turns a non-finite number (allowed in a Go typed
		// setting such as httpIdleTimeoutMs) into null instead of failing; a
		// raw null keeps the member where setAny would otherwise omit it.
		sanitized := sanitizeSettingsPersistValue(raw)
		if sanitized == nil && raw != nil {
			sanitized = json.RawMessage("null")
		}
		object.setAny(key, sanitized)
	}
	return object.marshal()
}

// orderedObject builds a JSON object in insertion order.
type orderedObject struct {
	keys   []string
	values []any
}

func (o *orderedObject) set(key string, value any) {
	o.keys = append(o.keys, key)
	o.values = append(o.values, value)
}

func (o *orderedObject) setAny(key string, value any) {
	if value == nil {
		return
	}
	// A typed nil (a nil *SettingsCompaction, a nil []any) stored in an `any`
	// is not `== nil`, so json.Marshal would write `null`. Optional settings
	// must be omitted, never null: the whole document is rewritten on every
	// persist, so a null re-adds a key the user never set (upstream merges into
	// the parsed file and never writes it at all).
	switch rv := reflect.ValueOf(value); rv.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Interface, reflect.Func, reflect.Chan:
		if rv.IsNil() {
			return
		}
	}
	o.set(key, value)
}

// MarshalJSON lets a nested ordered object keep its key order inside a parent
// object that is marshaled by the standard library.
func (o *orderedObject) MarshalJSON() ([]byte, error) { return o.marshal() }

func (o *orderedObject) marshal() ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for index, key := range o.keys {
		if index > 0 {
			buffer.WriteByte(',')
		}
		encodedKey, err := ai.MarshalJSON(key)
		if err != nil {
			return nil, err
		}
		buffer.Write(encodedKey)
		buffer.WriteByte(':')
		encodedValue, err := ai.MarshalJSON(o.values[index])
		if err != nil {
			return nil, err
		}
		buffer.Write(encodedValue)
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

// marshalSettingsIndent renders settings like JSON.stringify(value, null, 2).
func marshalSettingsIndent(settings *Settings) string {
	ordered, err := settings.marshalOrdered()
	if err != nil {
		return "{}"
	}
	indented, err := ai.MarshalIndentJSON(json.RawMessage(ordered))
	if err != nil {
		return "{}"
	}
	return string(indented)
}

// settingsOrderNode is one JSON value's property order from the file being
// rewritten: keys already in place in JavaScript enumeration order, object
// members by name, and array elements by index.
type settingsOrderNode struct {
	keys     []string
	members  map[string]*settingsOrderNode
	elements []*settingsOrderNode
}

func (node *settingsOrderNode) member(key string) *settingsOrderNode {
	if node == nil || node.members == nil {
		return nil
	}
	return node.members[key]
}

func (node *settingsOrderNode) element(index int) *settingsOrderNode {
	if node == nil || index >= len(node.elements) {
		return nil
	}
	return node.elements[index]
}

// parseSettingsOrderNode reads the file's key order at every depth, so a save
// keeps nested objects in JSON.stringify's order instead of Go's sorted map.
func parseSettingsOrderNode(raw []byte) *settingsOrderNode {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	switch trimmed[0] {
	case '{':
		keys, values, err := readJSONObjectOrdered(trimmed)
		if err != nil {
			return nil
		}
		node := &settingsOrderNode{keys: jsnum.ObjectKeyOrder(keys), members: map[string]*settingsOrderNode{}}
		for _, key := range node.keys {
			node.members[key] = parseSettingsOrderNode(values[key])
		}
		return node
	case '[':
		var elements []json.RawMessage
		if json.Unmarshal(trimmed, &elements) != nil {
			return nil
		}
		node := &settingsOrderNode{elements: make([]*settingsOrderNode, len(elements))}
		for index, element := range elements {
			node.elements[index] = parseSettingsOrderNode(element)
		}
		return node
	default:
		return &settingsOrderNode{}
	}
}

// orderSettingsValue wraps nested objects and arrays in file order at every
// depth, delegating to the recorded order node when the file had the value.
func orderSettingsValue(value any, node *settingsOrderNode) any {
	switch typed := value.(type) {
	case map[string]any:
		ordered := orderedObject{}
		seen := map[string]bool{}
		add := func(key string) {
			if seen[key] {
				return
			}
			if _, present := typed[key]; !present {
				return
			}
			seen[key] = true
			ordered.set(key, orderSettingsValue(typed[key], node.member(key)))
		}
		if node != nil {
			for _, key := range node.keys {
				add(key)
			}
		}
		remaining := make([]string, 0, len(typed)-len(ordered.keys))
		for key := range typed {
			if !seen[key] {
				remaining = append(remaining, key)
			}
		}
		slices.Sort(remaining)
		for _, key := range remaining {
			add(key)
		}
		return &ordered
	case []any:
		out := make([]any, len(typed))
		for index, element := range typed {
			out[index] = orderSettingsValue(element, node.element(index))
		}
		return out
	default:
		return value
	}
}

// orderArrayElements keeps each object element's keys in the order the file had
// them, then any remaining key sorted; non-object elements pass through with
// nested objects ordered recursively.
func orderArrayElements(elements []any, orders [][]string, node *settingsOrderNode) []any {
	out := make([]any, 0, len(elements))
	for index, element := range elements {
		elementNode := node.element(index)
		object, ok := element.(map[string]any)
		if !ok {
			out = append(out, orderSettingsValue(element, elementNode))
			continue
		}
		keys := make([]string, 0, len(object))
		seen := map[string]bool{}
		add := func(key string) {
			if seen[key] {
				return
			}
			if _, present := object[key]; !present {
				return
			}
			seen[key] = true
			keys = append(keys, key)
		}
		if index < len(orders) {
			for _, key := range orders[index] {
				add(key)
			}
		}
		remaining := make([]string, 0, len(object)-len(keys))
		for key := range object {
			if !seen[key] {
				remaining = append(remaining, key)
			}
		}
		slices.Sort(remaining)
		for _, key := range remaining {
			add(key)
		}
		ordered := orderedObject{}
		for _, key := range keys {
			ordered.set(key, orderSettingsValue(object[key], elementNode.member(key)))
		}
		out = append(out, &ordered)
	}
	return out
}

// arrayFieldOrders returns the per-element key order the file recorded for each
// top-level array field present in merged.
func arrayFieldOrders(text string, merged map[string]any) map[string][][]string {
	orders := map[string][][]string{}
	for field, value := range merged {
		if _, ok := value.([]any); !ok {
			continue
		}
		if order := settingsRawArrayElementOrders(text, field); order != nil {
			orders[field] = order
		}
	}
	return orders
}

// nestedKeyOrder orders each nested object the way the reference's save leaves
// it: the keys the file already had in file order, then the keys set this
// session in the order they were set, then any remaining key sorted.
func nestedKeyOrder(text string, merged map[string]any, setOrder map[string][]string) map[string][]string {
	orders := map[string][]string{}
	for field, value := range merged {
		object, ok := value.(map[string]any)
		if !ok || len(object) == 0 {
			continue
		}
		keys := make([]string, 0, len(object))
		seen := map[string]bool{}
		add := func(key string) {
			if seen[key] {
				return
			}
			if _, present := object[key]; !present {
				return
			}
			seen[key] = true
			keys = append(keys, key)
		}
		for _, key := range settingsRawNestedKeyOrder(text, field) {
			add(key)
		}
		for _, key := range setOrder[field] {
			add(key)
		}
		remaining := make([]string, 0, len(object)-len(keys))
		for key := range object {
			if !seen[key] {
				remaining = append(remaining, key)
			}
		}
		slices.Sort(remaining)
		for _, key := range remaining {
			add(key)
		}
		orders[field] = keys
	}
	return orders
}

// settingsRawArrayElementOrders returns, for one top-level array field, the key
// order of each object element in the settings text. A non-object element has an
// empty order.
func settingsRawArrayElementOrders(text string, field string) [][]string {
	raw := settingsRawFieldValue(text, field)
	if len(raw) == 0 {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		return nil
	}
	var orders [][]string
	for decoder.More() {
		var element json.RawMessage
		if err := decoder.Decode(&element); err != nil {
			return orders
		}
		orders = append(orders, settingsRawKeyOrder(string(element)))
	}
	return orders
}

// settingsRawFieldValue returns one top-level field's raw JSON from the settings
// text, or nil when the field is absent.
func settingsRawFieldValue(text string, field string) json.RawMessage {
	if text == "" {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil
		}
		if key == field {
			return raw
		}
	}
	return nil
}

// settingsRawNestedKeyOrder returns the key order of one nested object in the
// settings text, or nil when the field is absent or not an object.
func settingsRawNestedKeyOrder(text string, field string) []string {
	if text == "" {
		return nil
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil
		}
		if key != field {
			var skip json.RawMessage
			if err := decoder.Decode(&skip); err != nil {
				return nil
			}
			continue
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil
		}
		return settingsRawKeyOrder(string(raw))
	}
	return nil
}

// settingsRawKeyOrder returns the top-level keys of a JSON settings object in
// the order the reference writes them back: upstream merges into the object
// JSON.parse produced, whose enumeration puts array-index keys first in numeric
// order (`"1"`, `"2"`, `"10"`), then the remaining keys in file order.
func settingsRawKeyOrder(text string) []string {
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil
	}
	keys := []string{}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return keys
		}
		key, ok := keyToken.(string)
		if !ok {
			return keys
		}
		keys = append(keys, key)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return keys
		}
	}
	return jsnum.ObjectKeyOrder(keys)
}

// settingsDeclarationOrder is the order the typed writer emits known fields.
func settingsDeclarationOrder() []string {
	schema := reflect.TypeFor[Settings]()
	keys := make([]string, schema.NumField())
	for i := range keys {
		keys[i], _, _ = strings.Cut(schema.Field(i).Tag.Get("json"), ",")
	}
	return keys
}

// marshalSettingsMapIndent renders a merged settings object like
// JSON.stringify(value, null, 2). The file's keys keep their positions, then
// the remaining known fields follow in declaration order, then any other key
// (a value the typed settings cannot represent, kept verbatim).
func marshalSettingsMapIndent(fileKeys []string, merged map[string]any, nestedOrders map[string][]string, arrayOrders map[string][][]string, tree *settingsOrderNode) string {
	ordered := orderedObject{}
	seen := map[string]bool{}
	add := func(key string) {
		if seen[key] {
			return
		}
		value, ok := merged[key]
		if !ok {
			return
		}
		seen[key] = true
		fieldNode := tree.member(key)
		if order, isObject := nestedOrders[key]; isObject {
			if object, ok := value.(map[string]any); ok {
				nested := orderedObject{}
				for _, nestedKey := range order {
					nested.set(nestedKey, orderSettingsValue(object[nestedKey], fieldNode.member(nestedKey)))
				}
				ordered.set(key, &nested)
				return
			}
		}
		if orders, isArray := arrayOrders[key]; isArray {
			if elements, ok := value.([]any); ok {
				ordered.set(key, orderArrayElements(elements, orders, fieldNode))
				return
			}
		}
		ordered.set(key, orderSettingsValue(value, fieldNode))
	}
	for _, key := range fileKeys {
		add(key)
	}
	for _, key := range settingsDeclarationOrder() {
		add(key)
	}
	remaining := make([]string, 0, len(merged)-len(ordered.keys))
	for key := range merged {
		if !seen[key] {
			remaining = append(remaining, key)
		}
	}
	slices.Sort(remaining)
	for _, key := range remaining {
		add(key)
	}
	encoded, err := ordered.marshal()
	if err != nil {
		return "{}"
	}
	indented, err := ai.MarshalIndentJSON(json.RawMessage(encoded))
	if err != nil {
		return "{}"
	}
	return string(indented)
}

// GetGlobalSettings returns a copy of the global scope.
func (m *SettingsManager) GetGlobalSettings() *Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneSettings(m.globalSettings)
}

// GetProjectSettings returns a copy of the project scope.
func (m *SettingsManager) GetProjectSettings() *Settings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneSettings(m.projectSettings)
}

// IsProjectTrusted reports whether project settings may be loaded and written.
func (m *SettingsManager) IsProjectTrusted() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.projectTrusted
}

// SetProjectTrusted switches project trust, reloading or dropping project
// settings.
func (m *SettingsManager) SetProjectTrusted(trusted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.projectTrusted == trusted {
		return
	}
	m.applyProjectTrustLocked(trusted)
}

// applyProjectTrustLocked records the trust decision and drops or reloads the
// project scope (the body of upstream setProjectTrusted, which RebindProject
// also runs against its new storage). The caller holds m.mu.
func (m *SettingsManager) applyProjectTrustLocked(trusted bool) {
	m.projectTrusted = trusted
	m.modifiedProjectFields = map[string]bool{}
	m.modifiedProjectNested = map[string]map[string]bool{}
	if !trusted {
		m.projectSettings = &Settings{}
		m.projectSettingsLoadError = nil
		m.projectRejected = nil
		m.setMerged(mergeSettingsWithRejects(m.globalSettings, m.projectSettings, nil))
		return
	}
	projectLoad, projectRejected, projectErr := tryLoadFromStorageWithRejects(m.storage, SettingsScopeProject, trusted)
	m.projectSettings = projectLoad
	m.projectSettingsLoadError = projectErr
	m.projectRejected = projectRejected
	if projectErr != nil {
		m.recordErrorLocked(SettingsScopeProject, projectErr)
	}
	m.setMerged(mergeSettingsWithRejects(m.globalSettings, m.projectSettings, m.projectRejected))
}

// Reload re-reads both scopes from storage.
func (m *SettingsManager) Reload() {
	m.FlushPersists()
	m.mu.Lock()
	defer m.mu.Unlock()
	globalLoad, globalRejected, globalErr := tryLoadFromStorageWithRejects(m.storage, SettingsScopeGlobal, true)
	if globalErr == nil {
		m.globalSettings = globalLoad
		m.globalSettingsLoadError = nil
		m.globalRejected = globalRejected
	} else {
		m.globalSettingsLoadError = globalErr
		m.recordErrorLocked(SettingsScopeGlobal, globalErr)
	}
	m.modifiedFields = map[string]bool{}
	m.modifiedNestedFields = map[string]map[string]bool{}
	m.modifiedProjectFields = map[string]bool{}
	m.modifiedProjectNested = map[string]map[string]bool{}
	m.nestedOrder = nil
	m.nestedProjectOrder = nil

	projectLoad, projectRejected, projectErr := tryLoadFromStorageWithRejects(m.storage, SettingsScopeProject, m.projectTrusted)
	if projectErr == nil {
		m.projectSettings = projectLoad
		m.projectSettingsLoadError = nil
		m.projectRejected = projectRejected
	} else {
		m.projectSettingsLoadError = projectErr
		m.recordErrorLocked(SettingsScopeProject, projectErr)
	}
	m.setMerged(mergeSettingsWithRejects(m.globalSettings, m.projectSettings, m.projectRejected))
}

// ApplyOverrides layers additional settings over the current view.
func (m *SettingsManager) ApplyOverrides(overrides *Settings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setMerged(DeepMergeSettings(m.settings, overrides))
}

// DrainErrors returns and clears the recorded settings errors.
func (m *SettingsManager) DrainErrors() []SettingsError {
	m.mu.Lock()
	defer m.mu.Unlock()
	drained := append([]SettingsError{}, m.errors...)
	m.errors = nil
	return drained
}

// recordError records a settings failure from any goroutine (the persist
// queue's worker reports persistence failures here).
func (m *SettingsManager) recordError(scope SettingsScope, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.recordErrorLocked(scope, err)
}

// recordErrorLocked is recordError for callers already holding m.mu.
func (m *SettingsManager) recordErrorLocked(scope SettingsScope, err error) {
	if err == nil {
		return
	}
	path := m.settingsPaths[scope]
	m.errors = append(m.errors, SettingsError{Scope: scope, Path: path, Error: err})
}

func (m *SettingsManager) markModified(field string, nestedKey string) {
	m.modifiedFields[field] = true
	if nestedKey != "" {
		if m.modifiedNestedFields[field] == nil {
			m.modifiedNestedFields[field] = map[string]bool{}
		}
		m.modifiedNestedFields[field][nestedKey] = true
		m.nestedOrder = recordNestedOrder(m.nestedOrder, field, nestedKey)
	}
}

func (m *SettingsManager) markProjectModified(field string, nestedKey string) {
	m.modifiedProjectFields[field] = true
	if nestedKey != "" {
		if m.modifiedProjectNested[field] == nil {
			m.modifiedProjectNested[field] = map[string]bool{}
		}
		m.modifiedProjectNested[field][nestedKey] = true
		m.nestedProjectOrder = recordNestedOrder(m.nestedProjectOrder, field, nestedKey)
	}
}

// recordNestedOrder appends a nested key the first time it is set.
func recordNestedOrder(order map[string][]string, field, nestedKey string) map[string][]string {
	if order == nil {
		order = map[string][]string{}
	}
	if slices.Contains(order[field], nestedKey) {
		return order
	}
	order[field] = append(order[field], nestedKey)
	return order
}

// copyNestedOrder snapshots the recorded set order for a queued write.
func copyNestedOrder(order map[string][]string) map[string][]string {
	if len(order) == 0 {
		return nil
	}
	out := make(map[string][]string, len(order))
	for field, keys := range order {
		out[field] = append([]string(nil), keys...)
	}
	return out
}

// clearModifiedScope drops the scope's modified flags; the caller holds m.mu
// (the sync save path under the mutator's lock, or the queue worker's closure).
func (m *SettingsManager) clearModifiedScope(scope SettingsScope) {
	if scope == SettingsScopeGlobal {
		m.modifiedFields = map[string]bool{}
		m.modifiedNestedFields = map[string]map[string]bool{}
		return
	}
	m.modifiedProjectFields = map[string]bool{}
	m.modifiedProjectNested = map[string]map[string]bool{}
}

// save merges the scopes and queues the modified global fields for
// persistence. The snapshot and the modified sets are taken synchronously, so
// the caller's in-memory view is authoritative the moment SetX returns; the
// storage roundtrip (lock retries, file read and write) runs on the persist
// queue because the caller is the UI loop in interactive mode.
func (m *SettingsManager) save() {
	m.setMerged(mergeSettingsWithRejects(m.globalSettings, m.projectSettings, m.projectRejected))
	if m.globalSettingsLoadError != nil {
		return
	}
	snapshot := cloneSettings(m.globalSettings)
	modified := copyStringSet(m.modifiedFields)
	nested := copyNestedSet(m.modifiedNestedFields)
	m.persistScoped(SettingsScopeGlobal, snapshot, modified, nested, copyNestedOrder(m.nestedOrder))
}

// persistScoped runs one scoped storage roundtrip: synchronously under the
// manager lock when no queue is wired, otherwise as a queued task. The worker
// persists exactly the submitted state and clears the scope's modified flags
// only on success, so a failed persist keeps its fields marked and the next
// save retries them. Errors surface through DrainErrors as before.
func (m *SettingsManager) persistScoped(scope SettingsScope, snapshot *Settings, modified map[string]bool, nested map[string]map[string]bool, order map[string][]string) {
	// D160: an accepted save belongs to its submission's project binding,
	// even if RebindProject runs before the worker reaches it.
	storage := m.storage
	if m.persistQueue == nil {
		// The caller holds m.mu (the mutator that called save); use the locked
		// variants.
		if err := m.persistScopedSettings(storage, scope, snapshot, modified, nested, order); err != nil {
			m.recordErrorLocked(scope, err)
			return
		}
		m.clearModifiedScope(scope)
		return
	}
	path := m.settingsPaths[scope]
	binding := m.projectBinding
	run := func() {
		if err := m.persistScopedSettings(storage, scope, snapshot, modified, nested, order); err != nil {
			m.mu.Lock()
			m.errors = append(m.errors, SettingsError{Scope: scope, Path: path, Error: err})
			m.mu.Unlock()
			return
		}
		m.mu.Lock()
		if scope == SettingsScopeGlobal || binding == m.projectBinding {
			m.clearPersistedFields(scope, snapshot, modified)
		}
		m.mu.Unlock()
	}
	m.persistQueue.Go(run)
}

// clearPersistedFields retires only fields this successful write submitted,
// and only when their current values still match that snapshot. A later
// mutation must remain dirty if its queued write fails.
// D280: upstream enqueueWrite clears the whole scope after every successful
// task, which can erase dirty fields belonging to a later failed task.
func (m *SettingsManager) clearPersistedFields(scope SettingsScope, snapshot *Settings, modified map[string]bool) {
	var current *Settings
	var dirty map[string]bool
	var nested map[string]map[string]bool
	if scope == SettingsScopeGlobal {
		current, dirty, nested = m.globalSettings, m.modifiedFields, m.modifiedNestedFields
	} else {
		current, dirty, nested = m.projectSettings, m.modifiedProjectFields, m.modifiedProjectNested
	}
	submittedValues := settingsToMap(snapshot)
	currentValues := settingsToMap(current)
	for field := range modified {
		if reflect.DeepEqual(submittedValues[field], currentValues[field]) {
			delete(dirty, field)
			delete(nested, field)
		}
	}
}

// FlushPersists blocks until every queued settings persist has finished. Tests
// use it to observe persisted state; shutdown uses it so a clean exit cannot
// lose the last save.
func (m *SettingsManager) FlushPersists() {
	if m.persistQueue != nil {
		m.persistQueue.Flush()
	}
}

func (m *SettingsManager) saveProjectSettings(settings *Settings) {
	if !m.projectTrusted {
		m.recordErrorLocked(SettingsScopeProject, errors.New("Project is not trusted; refusing to write project settings"))
		return
	}
	m.projectSettings = cloneSettings(settings)
	m.setMerged(mergeSettingsWithRejects(m.globalSettings, m.projectSettings, m.projectRejected))
	if m.projectSettingsLoadError != nil {
		return
	}
	snapshot := cloneSettings(m.projectSettings)
	modified := copyStringSet(m.modifiedProjectFields)
	nested := copyNestedSet(m.modifiedProjectNested)
	m.persistScoped(SettingsScopeProject, snapshot, modified, nested, copyNestedOrder(m.nestedProjectOrder))
}

// updateProjectSettingField writes one field of the workspace settings, marking the
// nested key when the field is an object, so a save rewrites only that key.
func (m *SettingsManager) updateProjectSettingField(field, nestedKey string, update func(*Settings)) {
	if !m.projectTrusted {
		m.recordErrorLocked(SettingsScopeProject, errors.New("Project is not trusted; refusing to write project settings"))
		return
	}
	projectSettings := cloneSettings(m.projectSettings)
	update(projectSettings)
	m.markProjectModified(field, nestedKey)
	m.saveProjectSettings(projectSettings)
}

func (m *SettingsManager) updateProjectSettings(field string, update func(*Settings)) {
	if !m.projectTrusted {
		m.recordErrorLocked(SettingsScopeProject, errors.New("Project is not trusted; refusing to write project settings"))
		return
	}
	projectSettings := cloneSettings(m.projectSettings)
	update(projectSettings)
	m.markProjectModified(field, "")
	m.saveProjectSettings(projectSettings)
}

func (m *SettingsManager) persistScopedSettings(
	storage SettingsStorage,
	scope SettingsScope,
	snapshot *Settings,
	modified map[string]bool,
	modifiedNested map[string]map[string]bool,
	setOrder map[string][]string,
) error {
	var parseErr error
	err := storage.WithLock(scope, func(current *string) *string {
		// The merge base is the raw file object (upstream merges into the parsed
		// JSON, never through its typed view): unknown keys and values the
		// settings type cannot represent survive a save instead of the file
		// being rewritten to just the modified field.
		merged := map[string]any{}
		var fileKeys []string
		text := ""
		if current != nil && *current != "" {
			text = StripBom(*current)
			raw, err := parseSettingsRecord(*current)
			if err != nil {
				parseErr = err
				return nil
			}
			fileKeys = settingsRawKeyOrder(text)
			merged = migrateSettingsMap(raw)
		}
		snapshotMap := settingsToMap(snapshot)
		for field := range modified {
			value, has := snapshotMap[field]
			if !has {
				// Upstream sets the field to undefined, which JSON.stringify drops:
				// a cleared setting is removed from the file rather than kept.
				delete(merged, field)
				continue
			}
			nestedKeys, hasNested := modifiedNested[field]
			valueObject, isObject := value.(map[string]any)
			baseObject, _ := merged[field].(map[string]any)
			if hasNested && isObject {
				mergedNested := map[string]any{}
				maps.Copy(mergedNested, baseObject)
				for nestedKey := range nestedKeys {
					// Upstream assigns the in-memory value, which is undefined for a
					// removed nested field; JSON.stringify drops it, so delete it here
					// rather than writing null.
					if nestedValue, ok := valueObject[nestedKey]; ok {
						mergedNested[nestedKey] = nestedValue
					} else {
						delete(mergedNested, nestedKey)
					}
				}
				merged[field] = mergedNested
				continue
			}
			merged[field] = value
		}
		// JSON.stringify writes NaN/±Infinity (which JSON.parse admits from an
		// out-of-range literal) as null rather than failing the document.
		merged = sanitizeSettingsPersistValue(merged).(map[string]any)
		content := marshalSettingsMapIndent(fileKeys, merged,
			nestedKeyOrder(text, merged, setOrder), arrayFieldOrders(text, merged),
			parseSettingsOrderNode([]byte(text)))
		return &content
	})
	return errors.Join(err, parseErr)
}

// sanitizeSettingsPersistValue converts non-finite numbers to JSON null the way
// JSON.stringify does, recursing through objects and arrays.
func sanitizeSettingsPersistValue(value any) any {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return nil
		}
		return typed
	case map[string]any:
		if typed == nil {
			return typed
		}
		out := make(map[string]any, len(typed))
		for key, member := range typed {
			out[key] = sanitizeSettingsPersistValue(member)
		}
		return out
	case []any:
		if typed == nil {
			return typed
		}
		out := make([]any, len(typed))
		for index, member := range typed {
			out[index] = sanitizeSettingsPersistValue(member)
		}
		return out
	default:
		return value
	}
}

func copyStringSet(source map[string]bool) map[string]bool {
	out := make(map[string]bool, len(source))
	maps.Copy(out, source)
	return out
}

func copyNestedSet(source map[string]map[string]bool) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(source))
	for key, value := range source {
		nested := make(map[string]bool, len(value))
		maps.Copy(nested, value)
		out[key] = nested
	}
	return out
}

// ─── Getters and setters ─────────────────────────────────────────────────────

// GetLastChangelogVersion returns the last seen changelog version.
func (m *SettingsManager) GetLastChangelogVersion() *string {
	settings := m.merged.Load()
	return settings.LastChangelogVersion
}

// SetLastChangelogVersion records the last seen changelog version.
// CacheWarmingMode selects how prompt caches are kept warm.
type CacheWarmingMode = string

const (
	CacheWarmingOff       CacheWarmingMode = "off"
	CacheWarmingStreaming CacheWarmingMode = "streaming"
	CacheWarmingIdle      CacheWarmingMode = "idle"
)

// CacheWarmingModes are the offered modes.
var CacheWarmingModes = []CacheWarmingMode{CacheWarmingOff, CacheWarmingStreaming, CacheWarmingIdle}

// GetCacheWarmingMode returns the warming mode (default "idle"). A stored value
// outside CacheWarmingModes falls back to that default, like upstream's
// getCacheWarmingMode: an unrecognized mode must not reach the warmer, which
// stops idle-phase warming only for "streaming".
func (m *SettingsManager) GetCacheWarmingMode() CacheWarmingMode {
	m.mu.Lock()
	defer m.mu.Unlock()
	// pi v1.5.2 core/settings-defaults.ts: cacheWarming defaults to "idle", and
	// an unrecognized stored value resolves to the same default.
	if m.globalSettings.CacheWarming == nil {
		return CacheWarmingIdle
	}
	mode := *m.globalSettings.CacheWarming
	if !slices.Contains(CacheWarmingModes, mode) {
		return CacheWarmingIdle
	}
	return mode
}

// SetCacheWarmingMode persists the warming mode (global scope only).
func (m *SettingsManager) SetCacheWarmingMode(mode CacheWarmingMode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.CacheWarming = &mode
	m.markModified("cacheWarming", "")
	m.save()
}

func (m *SettingsManager) SetLastChangelogVersion(version string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.LastChangelogVersion = &version
	m.markModified("lastChangelogVersion", "")
	m.save()
}

// GetSessionDir returns the custom session directory.
func (m *SettingsManager) GetSessionDir() *string {
	settings := m.merged.Load()
	if settings.SessionDir == nil || *settings.SessionDir == "" {
		return settings.SessionDir
	}
	normalized := NormalizePath(*settings.SessionDir, PathInputOptions{})
	return &normalized
}

// GetDefaultProvider returns the default provider.
func (m *SettingsManager) GetDefaultProvider() *string {
	settings := m.merged.Load()
	return settings.DefaultProvider
}

// GetDefaultModel returns the default model id.
func (m *SettingsManager) GetDefaultModel() *string {
	settings := m.merged.Load()
	return settings.DefaultModel
}

// SetDefaultProvider stores the default provider.
func (m *SettingsManager) SetDefaultProvider(provider string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.DefaultProvider = &provider
	m.markModified("defaultProvider", "")
	m.save()
}

// SetDefaultModel stores the default model id.
func (m *SettingsManager) SetDefaultModel(modelID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.DefaultModel = &modelID
	m.markModified("defaultModel", "")
	m.save()
}

// SetDefaultModelAndProvider stores both default fields.
func (m *SettingsManager) SetDefaultModelAndProvider(provider, modelID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.DefaultProvider = &provider
	m.globalSettings.DefaultModel = &modelID
	m.markModified("defaultProvider", "")
	m.markModified("defaultModel", "")
	m.save()
}

// GetSteeringMode returns the steering mode (default one-at-a-time). Upstream
// uses `||`, so an empty stored string also resolves to the default.
func (m *SettingsManager) GetSteeringMode() string {
	settings := m.merged.Load()
	if settings.SteeringMode == nil || *settings.SteeringMode == "" {
		return "one-at-a-time"
	}
	return *settings.SteeringMode
}

// SetSteeringMode stores the steering mode.
func (m *SettingsManager) SetSteeringMode(mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("steeringMode", "", func(settings *Settings) {
		settings.SteeringMode = &mode
	})
}

// GetFollowUpMode returns the follow-up mode (default one-at-a-time). Upstream
// uses `||`, so an empty stored string also resolves to the default.
func (m *SettingsManager) GetFollowUpMode() string {
	settings := m.merged.Load()
	if settings.FollowUpMode == nil || *settings.FollowUpMode == "" {
		return "one-at-a-time"
	}
	return *settings.FollowUpMode
}

// SetFollowUpMode stores the follow-up mode.
func (m *SettingsManager) SetFollowUpMode(mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("followUpMode", "", func(settings *Settings) {
		settings.FollowUpMode = &mode
	})
}

// GetThemeSetting returns the raw theme setting.
func (m *SettingsManager) GetThemeSetting() *string {
	settings := m.merged.Load()
	return settings.Theme
}

// GetTheme returns the theme name unless it is a path.
func (m *SettingsManager) GetTheme() *string {
	theme := m.GetThemeSetting()
	if theme == nil || strings.Contains(*theme, "/") {
		return nil
	}
	return theme
}

// SetTheme stores the theme name.
func (m *SettingsManager) SetTheme(theme string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("theme", "", func(settings *Settings) {
		settings.Theme = &theme
	})
}

// GetDefaultThinkingLevel returns the default thinking level.
func (m *SettingsManager) GetDefaultThinkingLevel() *string {
	settings := m.merged.Load()
	return settings.DefaultThinkingLevel
}

// SetDefaultThinkingLevel stores the default thinking level.
func (m *SettingsManager) SetDefaultThinkingLevel(level string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.DefaultThinkingLevel = &level
	m.markModified("defaultThinkingLevel", "")
	m.save()
}

// GetModelThinkingLevel returns one model's thinking level override.
func (m *SettingsManager) GetModelThinkingLevel(provider, modelID string) *string {
	settings := m.merged.Load()
	if settings.ModelThinkingLevels == nil {
		return nil
	}
	if level, ok := settings.ModelThinkingLevels[provider+"/"+modelID]; ok {
		return &level
	}
	return nil
}

// GetAllModelThinkingLevels returns a copy of the model override map.
func (m *SettingsManager) GetAllModelThinkingLevels() map[string]string {
	settings := m.merged.Load()
	out := map[string]string{}
	maps.Copy(out, settings.ModelThinkingLevels)
	return out
}

// SetModelThinkingLevel stores one model's thinking level override.
func (m *SettingsManager) SetModelThinkingLevel(provider, modelID, level string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.globalSettings.ModelThinkingLevels == nil {
		m.globalSettings.ModelThinkingLevels = map[string]string{}
	}
	m.globalSettings.ModelThinkingLevels[provider+"/"+modelID] = level
	m.markModified("modelThinkingLevels", "")
	m.save()
}

// RemoveModelThinkingLevel drops one model's override.
func (m *SettingsManager) RemoveModelThinkingLevel(provider, modelID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.globalSettings.ModelThinkingLevels == nil {
		return
	}
	delete(m.globalSettings.ModelThinkingLevels, provider+"/"+modelID)
	if len(m.globalSettings.ModelThinkingLevels) == 0 {
		m.globalSettings.ModelThinkingLevels = nil
	}
	m.markModified("modelThinkingLevels", "")
	m.save()
}

// GetTransport returns the transport setting (default auto).
func (m *SettingsManager) GetTransport() string {
	settings := m.merged.Load()
	if settings.Transport == nil {
		return "auto"
	}
	return *settings.Transport
}

// SetTransport stores the transport setting.
func (m *SettingsManager) SetTransport(transport string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("transport", "", func(settings *Settings) {
		settings.Transport = &transport
	})
}

// GetCompactionEnabled reports whether compaction is enabled (default true).
func (m *SettingsManager) GetCompactionEnabled() bool {
	settings := m.merged.Load()
	if settings.Compaction == nil || settings.Compaction.Enabled == nil {
		return true
	}
	return *settings.Compaction.Enabled
}

// SetCompactionEnabled stores the compaction toggle.
func (m *SettingsManager) SetCompactionEnabled(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("compaction", "enabled", func(settings *Settings) {
		if settings.Compaction == nil {
			settings.Compaction = &SettingsCompaction{}
		}
		settings.Compaction.Enabled = &enabled
		settings.Compaction.enabledNull = false
		settings.Compaction.enabledText = ""
	})
}

func (m *SettingsManager) compactionTokenSetting(field string, model *ai.Model) (int64, error) {
	compaction := m.settings.Compaction
	var ordinary *int64
	if compaction != nil {
		if field == "reserveTokens" {
			if compaction.reserveTokensText != "" {
				return 0, fmt.Errorf("Invalid compaction.%s setting: %s. Expected a non-negative safe integer.", field, jsSettingsText(compaction.reserveTokensText))
			}
			if compaction.reserveTokensNull {
				return 0, fmt.Errorf("Invalid compaction.%s setting: null. Expected a non-negative safe integer.", field)
			}
			ordinary = compaction.ReserveTokens
		} else {
			if compaction.keepRecentTokensText != "" {
				return 0, fmt.Errorf("Invalid compaction.%s setting: %s. Expected a non-negative safe integer.", field, jsSettingsText(compaction.keepRecentTokensText))
			}
			if compaction.keepRecentTokensNull {
				return 0, fmt.Errorf("Invalid compaction.%s setting: null. Expected a non-negative safe integer.", field)
			}
			ordinary = compaction.KeepRecentTokens
		}
	}
	if ordinary != nil && !isSettingsSafeTokenCount(*ordinary) {
		return 0, fmt.Errorf("Invalid compaction.%s setting: %d. Expected a non-negative safe integer.", field, *ordinary)
	}

	var override *int64
	if model != nil && compaction != nil && compaction.ModelOverrides != nil {
		modelKey := model.Provider + "/" + model.ID
		if entry, ok := compaction.ModelOverrides[modelKey]; ok {
			if entry.entryText != "" {
				return 0, fmt.Errorf("Invalid compaction.modelOverrides[\"%s\"] setting: %s. Expected an object.", modelKey, jsSettingsText(entry.entryText))
			}
			if entry.entryNull {
				return 0, fmt.Errorf("Invalid compaction.modelOverrides[\"%s\"] setting: null. Expected an object.", modelKey)
			}
			if field == "reserveTokens" {
				if entry.reserveTokensText != "" {
					return 0, fmt.Errorf("Invalid compaction.modelOverrides[\"%s\"].%s setting: %s. Expected a non-negative safe integer.", modelKey, field, jsSettingsText(entry.reserveTokensText))
				}
				if entry.reserveTokensNull {
					return 0, fmt.Errorf("Invalid compaction.modelOverrides[\"%s\"].%s setting: null. Expected a non-negative safe integer.", modelKey, field)
				}
				override = entry.ReserveTokens
			} else {
				if entry.keepRecentTokensText != "" {
					return 0, fmt.Errorf("Invalid compaction.modelOverrides[\"%s\"].%s setting: %s. Expected a non-negative safe integer.", modelKey, field, jsSettingsText(entry.keepRecentTokensText))
				}
				if entry.keepRecentTokensNull {
					return 0, fmt.Errorf("Invalid compaction.modelOverrides[\"%s\"].%s setting: null. Expected a non-negative safe integer.", modelKey, field)
				}
				override = entry.KeepRecentTokens
			}
			if override != nil && !isSettingsSafeTokenCount(*override) {
				return 0, fmt.Errorf(
					"Invalid compaction.modelOverrides[\"%s\"].%s setting: %d. Expected a non-negative safe integer.",
					modelKey, field, *override)
			}
		}
	}
	if override != nil {
		return *override, nil
	}
	if ordinary != nil {
		return *ordinary, nil
	}
	if field == "reserveTokens" {
		return DefaultCompactionReserveTokens, nil
	}
	return DefaultCompactionKeepRecentTokens, nil
}

// settingsMaxSafeInteger is JavaScript's Number.MAX_SAFE_INTEGER: the largest
// value a JS number holds exactly. The reference validates these settings with
// Number.isSafeInteger, so a larger value is rejected rather than used.
const settingsMaxSafeInteger = int64(1)<<53 - 1

// isSettingsSafeTokenCount reports a value the reference's Number.isSafeInteger
// accepts and that is not negative.
func isSettingsSafeTokenCount(value int64) bool {
	return value >= 0 && value <= settingsMaxSafeInteger
}

// GetCompactionReserveTokens resolves the reserve-token setting.
func (m *SettingsManager) GetCompactionReserveTokens(model *ai.Model) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.compactionTokenSetting("reserveTokens", model)
}

// GetCompactionKeepRecentTokens resolves the keep-recent-token setting.
func (m *SettingsManager) GetCompactionKeepRecentTokens(model *ai.Model) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.compactionTokenSetting("keepRecentTokens", model)
}

// CompactionSettingsResult is the resolved compaction configuration.
type CompactionSettingsResult struct {
	Enabled          bool  `json:"enabled"`
	ReserveTokens    int64 `json:"reserveTokens"`
	KeepRecentTokens int64 `json:"keepRecentTokens"`
}

// GetCompactionSettings resolves the full compaction configuration.
func (m *SettingsManager) GetCompactionSettings(model *ai.Model) (CompactionSettingsResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	reserve, err := m.compactionTokenSetting("reserveTokens", model)
	if err != nil {
		return CompactionSettingsResult{}, err
	}
	keepRecent, err := m.compactionTokenSetting("keepRecentTokens", model)
	if err != nil {
		return CompactionSettingsResult{}, err
	}
	enabled := true
	if m.settings.Compaction != nil && m.settings.Compaction.Enabled != nil {
		enabled = *m.settings.Compaction.Enabled
	}
	return CompactionSettingsResult{Enabled: enabled, ReserveTokens: reserve, KeepRecentTokens: keepRecent}, nil
}

// BranchSummarySettingsResult is the resolved branch-summary configuration.
type BranchSummarySettingsResult struct {
	ReserveTokens int64 `json:"reserveTokens"`
	SkipPrompt    bool  `json:"skipPrompt"`
}

// GetBranchSummarySettings resolves the branch-summary configuration.
func (m *SettingsManager) GetBranchSummarySettings() BranchSummarySettingsResult {
	settings := m.merged.Load()
	reserve := int64(16384)
	if settings.BranchSummary != nil && settings.BranchSummary.ReserveTokens != nil {
		reserve = *settings.BranchSummary.ReserveTokens
	}
	skip := false
	if settings.BranchSummary != nil && settings.BranchSummary.SkipPrompt != nil {
		skip = *settings.BranchSummary.SkipPrompt
	}
	return BranchSummarySettingsResult{ReserveTokens: reserve, SkipPrompt: skip}
}

// GetBranchSummarySkipPrompt reports the skip-prompt toggle.
func (m *SettingsManager) GetBranchSummarySkipPrompt() bool {
	return m.GetBranchSummarySettings().SkipPrompt
}

// GetRetryMaxRetriesRaw returns the stored retry count as the reference keeps
// it: a JavaScript Number, so a fractional `2.7` stays fractional and the two
// comparisons (`>=` and `>`) behave as `agent-session.ts` does. The integer
// result of GetRetrySettings truncates it for display and event payloads.
func (m *SettingsManager) GetRetryMaxRetriesRaw() float64 {
	settings := m.merged.Load()
	if settings.Retry == nil || settings.Retry.MaxRetries == nil {
		return 3
	}
	return *settings.Retry.MaxRetries
}

// GetRetryEnabled reports whether retries are enabled (default true).
func (m *SettingsManager) GetRetryEnabled() bool {
	settings := m.merged.Load()
	if settings.Retry == nil || settings.Retry.Enabled == nil {
		return true
	}
	return *settings.Retry.Enabled
}

// SetRetryEnabled stores the retry toggle.
func (m *SettingsManager) SetRetryEnabled(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("retry", "enabled", func(settings *Settings) {
		if settings.Retry == nil {
			settings.Retry = &SettingsRetry{}
		}
		settings.Retry.Enabled = &enabled
	})
}

// RetrySettingsResult is the resolved retry configuration.
type RetrySettingsResult struct {
	Enabled         bool  `json:"enabled"`
	MaxRetries      int   `json:"maxRetries"`
	BaseDelayMS     int64 `json:"baseDelayMs"`
	MaxAgentDelayMS int64 `json:"maxAgentDelayMs"`
}

// GetRetrySettings resolves the retry configuration.
func (m *SettingsManager) GetRetrySettings() RetrySettingsResult {
	settings := m.merged.Load()
	enabled := true
	maxRetries := 3 // the default, matching GetRetryMaxRetriesRaw
	baseDelay := int64(2000)
	maxAgentDelay := int64(ai.DefaultMaxAgentRetryDelayMS)
	if settings.Retry != nil {
		if settings.Retry.Enabled != nil {
			enabled = *settings.Retry.Enabled
		}
		if settings.Retry.MaxRetries != nil {
			maxRetries = int(*settings.Retry.MaxRetries)
		}
		if settings.Retry.BaseDelayMS != nil {
			baseDelay = *settings.Retry.BaseDelayMS
		}
		if settings.Retry.MaxAgentDelayMS != nil {
			maxAgentDelay = *settings.Retry.MaxAgentDelayMS
		}
	}
	return RetrySettingsResult{Enabled: enabled, MaxRetries: maxRetries, BaseDelayMS: baseDelay, MaxAgentDelayMS: maxAgentDelay}
}

// GetHTTPIdleTimeoutMS resolves the HTTP idle timeout.
func (m *SettingsManager) GetHTTPIdleTimeoutMS() (int64, error) {
	settings := m.merged.Load()
	value, ok := ParseHTTPIdleTimeoutMS(settings.HTTPIdleTimeoutMS)
	if ok {
		return value, nil
	}
	if settings.HTTPIdleTimeoutMS != nil {
		// Upstream names the value with String(value) (parseTimeoutSetting).
		return 0, fmt.Errorf("Invalid httpIdleTimeoutMs setting: %s", settingsTimeoutValueText(settings.HTTPIdleTimeoutMS))
	}
	return DefaultHTTPIdleTimeoutMS, nil
}

// SetHTTPIdleTimeoutMS stores the HTTP idle timeout.
func (m *SettingsManager) SetHTTPIdleTimeoutMS(timeoutMS int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if timeoutMS < 0 {
		return fmt.Errorf("Invalid httpIdleTimeoutMs setting: %d", timeoutMS)
	}
	m.setSetting("httpIdleTimeoutMs", "", func(settings *Settings) {
		settings.HTTPIdleTimeoutMS = float64(timeoutMS)
	})
	return nil
}

// ProviderRetrySettingsResult is the resolved provider retry configuration.
type ProviderRetrySettingsResult struct {
	TimeoutMS       *int64   `json:"timeoutMs,omitempty"`
	MaxRetries      *float64 `json:"maxRetries,omitempty"`
	MaxRetryDelayMS int64    `json:"maxRetryDelayMs"`
}

// GetProviderRetrySettings resolves the provider retry configuration.
func (m *SettingsManager) GetProviderRetrySettings() ProviderRetrySettingsResult {
	settings := m.merged.Load()
	result := ProviderRetrySettingsResult{MaxRetryDelayMS: 60000}
	if settings.Retry != nil && settings.Retry.Provider != nil {
		result.TimeoutMS = settings.Retry.Provider.TimeoutMS
		result.MaxRetries = settings.Retry.Provider.MaxRetries
		if settings.Retry.Provider.MaxRetryDelayMS != nil {
			result.MaxRetryDelayMS = *settings.Retry.Provider.MaxRetryDelayMS
		}
	}
	return result
}

// GetWebSocketConnectTimeoutMS resolves the WebSocket connect timeout.
// Reference: pi v1.10.0 (23b38e60d) core/settings-manager.ts:988
// getWebSocketConnectTimeoutMs returns parseTimeoutSetting(...), which throws
// for a present but unparseable value, exactly like GetHTTPIdleTimeoutMS.
func (m *SettingsManager) GetWebSocketConnectTimeoutMS() (int64, bool, error) {
	settings := m.merged.Load()
	value, ok := ParseHTTPIdleTimeoutMS(settings.WebsocketConnectTimeoutMS)
	if ok {
		return value, true, nil
	}
	if settings.WebsocketConnectTimeoutMS != nil {
		return 0, false, fmt.Errorf("Invalid websocketConnectTimeoutMs setting: %s", settingsTimeoutValueText(settings.WebsocketConnectTimeoutMS))
	}
	return 0, false, nil
}

// GetHideThinkingBlock reports whether thinking blocks are hidden.
func (m *SettingsManager) GetHideThinkingBlock() bool {
	settings := m.merged.Load()
	return settings.HideThinkingBlock != nil && *settings.HideThinkingBlock
}

// GetNotices reports which transcript notices to show, with defaults filled in
// (upstream getNotices).
func (m *SettingsManager) GetNotices() NoticeSettings {
	settings := m.merged.Load()
	out := NoticeSettings{}
	if notices := settings.Notices; notices != nil {
		out.CacheMisses = notices.CacheMisses != nil && *notices.CacheMisses
		out.CacheWarming = notices.CacheWarming != nil && *notices.CacheWarming
		out.CompactionCosts = notices.CompactionCosts != nil && *notices.CompactionCosts
		out.ReasoningDrops = notices.ReasoningDrops != nil && *notices.ReasoningDrops
	}
	return out
}

// GetExternalEditorCommand resolves the external editor command.
func (m *SettingsManager) GetExternalEditorCommand() string {
	m.mu.Lock()
	configured := m.settings.ExternalEditor
	m.mu.Unlock()
	if configured != nil && ai.JSTrim(*configured) != "" {
		return *configured
	}
	if env := os.Getenv("VISUAL"); env != "" {
		return env
	}
	if env := os.Getenv("EDITOR"); env != "" {
		return env
	}
	if runtime.GOOS == "windows" {
		return "notepad"
	}
	return "nano"
}

// SetHideThinkingBlock stores the thinking-block toggle.
func (m *SettingsManager) SetHideThinkingBlock(hide bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("hideThinkingBlock", "", func(settings *Settings) {
		settings.HideThinkingBlock = &hide
	})
}

// SetNotice shows or hides one transcript notice. It writes only that key, so
// the other notices keep following their defaults (upstream setNotice). An
// unknown key is ignored.
func (m *SettingsManager) SetNotice(key string, shown bool) {
	if !slices.Contains(NoticeKeys, key) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("notices", key, func(settings *Settings) {
		notices := SettingsNotices{}
		if settings.Notices != nil {
			notices = *settings.Notices
		}
		switch key {
		case "cacheMisses":
			notices.CacheMisses = &shown
		case "cacheWarming":
			notices.CacheWarming = &shown
		case "compactionCosts":
			notices.CompactionCosts = &shown
		case "reasoningDrops":
			notices.ReasoningDrops = &shown
		}
		settings.Notices = &notices
	})
}

// GetShellPath returns the configured shell path.
func (m *SettingsManager) GetShellPath() *string {
	settings := m.merged.Load()
	if settings.ShellPath == nil || *settings.ShellPath == "" {
		return settings.ShellPath
	}
	normalized := NormalizePath(*settings.ShellPath, PathInputOptions{})
	return &normalized
}

// SetShellPath stores the shell path.
func (m *SettingsManager) SetShellPath(path *string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.ShellPath = path
	m.markModified("shellPath", "")
	m.save()
}

// GetQuietStartup reports the quiet-startup mode (false unless set).
func (m *SettingsManager) GetQuietStartup() QuietStartupSetting {
	settings := m.merged.Load()
	if settings.QuietStartup == nil {
		return QuietStartupSetting{}
	}
	return *settings.QuietStartup
}

// SetQuietStartup stores the quiet-startup mode.
func (m *SettingsManager) SetQuietStartup(quiet QuietStartupSetting) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("quietStartup", "", func(settings *Settings) {
		settings.QuietStartup = &quiet
	})
}

// GetDefaultProjectTrust returns the default project trust policy.
func (m *SettingsManager) GetDefaultProjectTrust() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.globalSettings.DefaultProjectTrust != nil {
		value := *m.globalSettings.DefaultProjectTrust
		if value == "always" || value == "never" {
			return value
		}
	}
	return "ask"
}

// SetDefaultProjectTrust stores the default project trust policy.
func (m *SettingsManager) SetDefaultProjectTrust(policy string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.DefaultProjectTrust = &policy
	m.markModified("defaultProjectTrust", "")
	m.save()
}

// GetShellCommandPrefix returns the shell command prefix.
func (m *SettingsManager) GetShellCommandPrefix() *string {
	settings := m.merged.Load()
	return settings.ShellCommandPrefix
}

// SetShellCommandPrefix stores the shell command prefix.
func (m *SettingsManager) SetShellCommandPrefix(prefix *string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.ShellCommandPrefix = prefix
	m.markModified("shellCommandPrefix", "")
	m.save()
}

// GetNpmCommand returns a copy of the npm command argv.
func (m *SettingsManager) GetNpmCommand() []string {
	settings := m.merged.Load()
	if settings.NpmCommand == nil {
		return nil
	}
	return append([]string{}, settings.NpmCommand...)
}

// SetNpmCommand stores the npm command argv.
func (m *SettingsManager) SetNpmCommand(command []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if command == nil {
		m.globalSettings.NpmCommand = nil
	} else {
		m.globalSettings.NpmCommand = append([]string{}, command...)
	}
	m.markModified("npmCommand", "")
	m.save()
}

// GetCollapseChangelog reports the collapse-changelog toggle.
func (m *SettingsManager) GetCollapseChangelog() bool {
	settings := m.merged.Load()
	return settings.CollapseChangelog != nil && *settings.CollapseChangelog
}

// SetCollapseChangelog stores the collapse-changelog toggle.
func (m *SettingsManager) SetCollapseChangelog(collapse bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("collapseChangelog", "", func(settings *Settings) {
		settings.CollapseChangelog = &collapse
	})
}

// GetEnableAnalytics reports the analytics opt-in.
func (m *SettingsManager) GetEnableAnalytics() bool {
	settings := m.merged.Load()
	return settings.EnableAnalytics != nil && *settings.EnableAnalytics
}

// GetTrackingID returns the analytics tracking id.
func (m *SettingsManager) GetTrackingID() *string {
	settings := m.merged.Load()
	return settings.TrackingID
}

// GetOrCreateDeviceID returns this installation's stable UUID, creating and
// persisting it on first use. Global only (upstream getOrCreateDeviceId).
func (m *SettingsManager) GetOrCreateDeviceID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.globalSettings.DeviceID == nil || *m.globalSettings.DeviceID == "" {
		id := newTrackingID()
		m.globalSettings.DeviceID = &id
		m.markModified("deviceId", "")
		m.save()
	}
	return *m.globalSettings.DeviceID
}

// SetEnableAnalytics stores the analytics opt-in, generating a tracking id on
// first opt-in.
func (m *SettingsManager) SetEnableAnalytics(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.EnableAnalytics = &enabled
	m.markModified("enableAnalytics", "")
	if enabled && (m.globalSettings.TrackingID == nil || *m.globalSettings.TrackingID == "") {
		id := newTrackingID()
		m.globalSettings.TrackingID = &id
		m.markModified("trackingId", "")
	}
	m.save()
}

func newTrackingID() string {
	// Upstream uses node:crypto randomUUID(); attachment ids reuse the same
	// v4 generator shape via the server package's helper equivalent.
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return fmt.Sprintf("tracking-%d", time.Now().UnixNano())
	}
	random[6] = (random[6] & 0x0f) | 0x40
	random[8] = (random[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", random[0:4], random[4:6], random[6:8], random[8:10], random[10:16])
}

// GetPackages returns a copy of the package sources.
func (m *SettingsManager) GetPackages() []any {
	settings := m.merged.Load()
	return append([]any{}, settings.Packages...)
}

// SetPackages stores the global package sources.
func (m *SettingsManager) SetPackages(packages []any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.Packages = packages
	m.markModified("packages", "")
	m.save()
}

// SetProjectPackages stores the project package sources.
func (m *SettingsManager) SetProjectPackages(packages []any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateProjectSettings("packages", func(settings *Settings) { settings.Packages = packages })
}

// GetExtensionPaths returns the merged extension paths. Merged arrays are
// project-replaces-agent (deepMergeObjects), so a resource loader must read the
// scopes through GetProjectSettings and GetGlobalSettings instead.
func (m *SettingsManager) GetExtensionPaths() []string {
	settings := m.merged.Load()
	return append([]string{}, settings.Extensions...)
}

// SetExtensionPaths stores the global extension paths.
func (m *SettingsManager) SetExtensionPaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.Extensions = paths
	m.markModified("extensions", "")
	m.save()
}

// SetProjectExtensionPaths stores the project extension paths.
func (m *SettingsManager) SetProjectExtensionPaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateProjectSettings("extensions", func(settings *Settings) { settings.Extensions = paths })
}

// SetSkillPaths stores the global skill paths.
func (m *SettingsManager) SetSkillPaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.Skills = paths
	m.markModified("skills", "")
	m.save()
}

// SetProjectSkillPaths stores the project skill paths.
func (m *SettingsManager) SetProjectSkillPaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateProjectSettings("skills", func(settings *Settings) { settings.Skills = paths })
}

// SetPromptTemplatePaths stores the global prompt template paths.
func (m *SettingsManager) SetPromptTemplatePaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.Prompts = paths
	m.markModified("prompts", "")
	m.save()
}

// SetProjectPromptTemplatePaths stores the project prompt template paths.
func (m *SettingsManager) SetProjectPromptTemplatePaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateProjectSettings("prompts", func(settings *Settings) { settings.Prompts = paths })
}

// The array settings (themes, skills, prompts, extensions) have no merged-view
// getter on purpose: deep-merge replaces arrays, so a project list would hide
// the agent's. Read the scopes through GetProjectSettings and
// GetGlobalSettings.

// SetThemePaths stores the global theme paths.
func (m *SettingsManager) SetThemePaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.Themes = paths
	m.markModified("themes", "")
	m.save()
}

// SetProjectThemePaths stores the project theme paths.
func (m *SettingsManager) SetProjectThemePaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updateProjectSettings("themes", func(settings *Settings) { settings.Themes = paths })
}

// GetEnableSkillCommands reports whether skills are registered as commands.
func (m *SettingsManager) GetEnableSkillCommands() bool {
	settings := m.merged.Load()
	if settings.EnableSkillCommands == nil {
		return true
	}
	return *settings.EnableSkillCommands
}

// SetEnableSkillCommands stores the skill-command toggle.
func (m *SettingsManager) SetEnableSkillCommands(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("enableSkillCommands", "", func(settings *Settings) {
		settings.EnableSkillCommands = &enabled
	})
}

// GetGoalFeatureEnabled reports whether the builtin goal feature is on
// (default false: a pier-only feature is opt-in).
func (m *SettingsManager) GetGoalFeatureEnabled() bool {
	settings := m.merged.Load()
	if settings.GoalFeature == nil {
		return false
	}
	return *settings.GoalFeature
}

// SetGoalFeatureEnabled stores the goal-feature toggle.
func (m *SettingsManager) SetGoalFeatureEnabled(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("goalFeature", "", func(settings *Settings) { settings.GoalFeature = &enabled })
}

// setSetting stores one setting in the file that owns it: the workspace settings
// file when the workspace has one and the project is trusted, else the global
// file. Reads merge the workspace value over the global one, so writing the global
// file while a workspace file sets the key left the toggle shadowed: the selector
// showed the old value again and the change landed where the user could not see it
// (D496).
func (m *SettingsManager) setSetting(field, nestedKey string, set func(*Settings)) {
	if m.workspaceSettingsFileExists() {
		m.updateProjectSettingField(field, nestedKey, set)
		return
	}
	set(m.globalSettings)
	m.markModified(field, nestedKey)
	m.save()
}

// workspaceSettingsFileExists reports whether a setting belongs to the workspace:
// the workspace has a settings file and the project is trusted. The key need not
// be there yet; the write adds it, so a project that keeps a settings file keeps
// its settings together in it.
func (m *SettingsManager) workspaceSettingsFileExists() bool {
	if !m.projectTrusted {
		return false
	}
	path := m.settingsPaths[SettingsScopeProject]
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// GetLoopFeatureEnabled reports whether the /loop feature is on (default false:
// a pier-only feature is opt-in).
func (m *SettingsManager) GetLoopFeatureEnabled() bool {
	settings := m.merged.Load()
	if settings.LoopFeature == nil {
		return false
	}
	return *settings.LoopFeature
}

// SetLoopFeatureEnabled stores the loop-feature toggle.
func (m *SettingsManager) SetLoopFeatureEnabled(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("loopFeature", "", func(settings *Settings) { settings.LoopFeature = &enabled })
}

// backgroundToolCallChoices are the values the /features row offers, in order.
// The default is spelled as one of them ("1m"), so Enter on the row cycles from
// the default instead of jumping to the first entry.
var backgroundToolCallChoices = []string{"off", "30s", "1m", "2m", "5m", "10m", "30m"}

// DefaultBackgroundToolCallThreshold is how long a foreground tool call may run
// before the harness backgrounds it, when the setting is unset. Zero: background
// tool calls are opt-in like the other pier-only features.
const DefaultBackgroundToolCallThreshold = 0

// DefaultBackgroundToolCallChoice is DefaultBackgroundToolCallThreshold spelled
// as the /features row's own value, so the row shows the default as a selectable
// entry rather than a value outside its list.
const DefaultBackgroundToolCallChoice = "off"

// GetBackgroundToolCallThreshold returns how long a foreground tool call may run
// before the harness backgrounds it. Zero means the feature is off.
func (m *SettingsManager) GetBackgroundToolCallThreshold() time.Duration {
	settings := m.merged.Load()
	if settings.BackgroundToolCalls == nil {
		return DefaultBackgroundToolCallThreshold
	}
	return ParseBackgroundToolCallThreshold(*settings.BackgroundToolCalls)
}

// ParseBackgroundToolCallThreshold reads a threshold choice. "off" is zero, an
// unreadable value falls back to the default, and anything shorter than a second
// is treated as off rather than as a hair trigger.
func ParseBackgroundToolCallThreshold(value string) time.Duration {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || trimmed == "off" {
		return 0
	}
	parsed, err := time.ParseDuration(trimmed)
	if err != nil || parsed < time.Second {
		if trimmed == "off" {
			return 0
		}
		return DefaultBackgroundToolCallThreshold
	}
	return parsed
}

// SetBackgroundToolCallThreshold stores the threshold choice. An unknown value is
// ignored, so a typo cannot silently disable the feature.
func (m *SettingsManager) SetBackgroundToolCallThreshold(value string) bool {
	trimmed := strings.TrimSpace(value)
	if !slices.Contains(backgroundToolCallChoices, trimmed) {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("backgroundToolCalls", "", func(settings *Settings) { settings.BackgroundToolCalls = &trimmed })
	return true
}

// BackgroundToolCallChoices lists the threshold choices the /features row offers.
func BackgroundToolCallChoices() []string {
	return append([]string{}, backgroundToolCallChoices...)
}

// GetThinkingBudgets returns the thinking budgets.
func (m *SettingsManager) GetThinkingBudgets() *SettingsThinkingBudgets {
	settings := m.merged.Load()
	return settings.ThinkingBudgets
}

// GetShowImages reports the show-images toggle (default true).
func (m *SettingsManager) GetShowImages() bool {
	settings := m.merged.Load()
	if settings.Terminal == nil || settings.Terminal.ShowImages == nil {
		return true
	}
	return *settings.Terminal.ShowImages
}

// SetShowImages stores the show-images toggle.
func (m *SettingsManager) SetShowImages(show bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("terminal", "showImages", func(settings *Settings) {
		if settings.Terminal == nil {
			settings.Terminal = &SettingsTerminal{}
		}
		settings.Terminal.ShowImages = &show
	})
}

// GetImageWidthCells returns the preferred inline image width (default 60).
func (m *SettingsManager) GetImageWidthCells() int {
	settings := m.merged.Load()
	if settings.Terminal == nil || settings.Terminal.ImageWidthCells == nil {
		return 60
	}
	width := *settings.Terminal.ImageWidthCells
	return max(width, 1)
}

// SetImageWidthCells stores the inline image width.
func (m *SettingsManager) SetImageWidthCells(width int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("terminal", "imageWidthCells", func(settings *Settings) {
		if settings.Terminal == nil {
			settings.Terminal = &SettingsTerminal{}
		}
		width = max(width, 1)
		settings.Terminal.ImageWidthCells = &width
	})
}

// TerminalCapabilityOverrides are the terminal capability overrides from the
// settings (upstream getTerminalCapabilityOverrides). HasImages separates
// "images off" (Images nil) from "no override", which a nil Images alone cannot
// say; cmd/main.go installs all three over the detected capabilities.
type TerminalCapabilityOverrides struct {
	Images     any
	HasImages  bool
	TrueColor  *bool
	Hyperlinks *bool
}

// GetTerminalCapabilityOverrides resolves the terminal.trueColor, hyperlinks
// and images overrides (upstream getTerminalCapabilityOverrides).
func (m *SettingsManager) GetTerminalCapabilityOverrides() TerminalCapabilityOverrides {
	settings := m.merged.Load()
	var out TerminalCapabilityOverrides
	terminal := settings.Terminal
	if terminal == nil {
		return out
	}
	switch images := terminal.Images.(type) {
	case string:
		if images == "kitty" || images == "iterm2" {
			out.Images, out.HasImages = images, true
		}
	case bool:
		if !images {
			out.Images, out.HasImages = nil, true
		}
	}
	if trueColor, ok := terminal.TrueColor.(bool); ok {
		value := trueColor
		out.TrueColor = &value
	}
	if hyperlinks, ok := terminal.Hyperlinks.(bool); ok {
		value := hyperlinks
		out.Hyperlinks = &value
	}
	return out
}

// GetClearOnShrink reports the clear-on-shrink toggle (settings, then
// PI_CLEAR_ON_SHRINK, then false).
func (m *SettingsManager) GetClearOnShrink() bool {
	settings := m.merged.Load()
	if settings.Terminal != nil && settings.Terminal.ClearOnShrink != nil {
		return *settings.Terminal.ClearOnShrink
	}
	return os.Getenv("PI_CLEAR_ON_SHRINK") == "1"
}

// SetClearOnShrink stores the clear-on-shrink toggle.
func (m *SettingsManager) SetClearOnShrink(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("terminal", "clearOnShrink", func(settings *Settings) {
		if settings.Terminal == nil {
			settings.Terminal = &SettingsTerminal{}
		}
		settings.Terminal.ClearOnShrink = &enabled
	})
}

// GetShowTerminalProgress reports the terminal-progress toggle.
func (m *SettingsManager) GetShowTerminalProgress() bool {
	settings := m.merged.Load()
	return settings.Terminal != nil && settings.Terminal.ShowTerminalProgress != nil &&
		*settings.Terminal.ShowTerminalProgress
}

// SetShowTerminalProgress stores the terminal-progress toggle.
func (m *SettingsManager) SetShowTerminalProgress(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("terminal", "showTerminalProgress", func(settings *Settings) {
		if settings.Terminal == nil {
			settings.Terminal = &SettingsTerminal{}
		}
		settings.Terminal.ShowTerminalProgress = &enabled
	})
}

// GetTuiMode returns the TUI mode (fullscreen unless explicitly regular).
func (m *SettingsManager) GetTuiMode() string {
	settings := m.merged.Load()
	if settings.TuiMode != nil && *settings.TuiMode == "regular" {
		return "regular"
	}
	return "fullscreen"
}

// SetTuiMode stores the TUI mode.
func (m *SettingsManager) SetTuiMode(mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("tuiMode", "", func(settings *Settings) {
		settings.TuiMode = &mode
	})
}

// GetFullscreenExitOutput returns the fullscreen exit output mode.
func (m *SettingsManager) GetFullscreenExitOutput() string {
	settings := m.merged.Load()
	if settings.FullscreenExitOutput != nil && *settings.FullscreenExitOutput == "resume-hint" {
		return "resume-hint"
	}
	return "transcript"
}

// SetFullscreenExitOutput stores the fullscreen exit output mode.
func (m *SettingsManager) SetFullscreenExitOutput(output string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("fullscreenExitOutput", "", func(settings *Settings) {
		settings.FullscreenExitOutput = &output
	})
}

// GetFullscreenScrollbar returns the fullscreen scrollbar mode.
func (m *SettingsManager) GetFullscreenScrollbar() string {
	settings := m.merged.Load()
	if settings.FullscreenScrollbar != nil {
		value := *settings.FullscreenScrollbar
		if value == "always" || value == "hidden" {
			return value
		}
	}
	return "auto"
}

// SetFullscreenScrollbar stores the fullscreen scrollbar mode.
func (m *SettingsManager) SetFullscreenScrollbar(mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("fullscreenScrollbar", "", func(settings *Settings) {
		settings.FullscreenScrollbar = &mode
	})
}

// GetFullscreenCopyOnSelect reports the copy-on-select toggle (default true).
func (m *SettingsManager) GetFullscreenCopyOnSelect() bool {
	settings := m.merged.Load()
	if settings.FullscreenCopyOnSelect == nil {
		return true
	}
	return *settings.FullscreenCopyOnSelect
}

// SetFullscreenCopyOnSelect stores the copy-on-select toggle.
func (m *SettingsManager) SetFullscreenCopyOnSelect(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("fullscreenCopyOnSelect", "", func(settings *Settings) {
		settings.FullscreenCopyOnSelect = &enabled
	})
}

// GetFullscreenWheelScrollLines returns the fullscreen wheel step (default
// "auto"; a fixed count is clamped 1..100). Upstream
// getFullscreenWheelScrollLines.
func (m *SettingsManager) GetFullscreenWheelScrollLines() tui.WheelScrollLines {
	settings := m.merged.Load()
	value := settings.FullscreenWheelScrollLines
	if value == nil || value.Auto {
		return tui.AutoWheelScrollLines()
	}
	return tui.FixedWheelScrollLines(clampWheelScrollLines(value.Lines))
}

// SetFullscreenWheelScrollLines stores the fullscreen wheel step (global only).
func (m *SettingsManager) SetFullscreenWheelScrollLines(lines tui.WheelScrollLines) {
	if !lines.Auto {
		lines = tui.FixedWheelScrollLines(clampWheelScrollLines(lines.Lines))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("fullscreenWheelScrollLines", "", func(settings *Settings) {
		value := lines
		settings.FullscreenWheelScrollLines = &value
	})
}

// clampWheelScrollLines bounds a fixed wheel step to 1..100 (upstream
// get/setFullscreenWheelScrollLines).
func clampWheelScrollLines(lines int) int { return max(1, min(100, lines)) }

// GetImageAutoResize reports the image auto-resize toggle (default true).
func (m *SettingsManager) GetImageAutoResize() bool {
	settings := m.merged.Load()
	if settings.Images == nil || settings.Images.AutoResize == nil {
		return true
	}
	return *settings.Images.AutoResize
}

// SetImageAutoResize stores the image auto-resize toggle.
func (m *SettingsManager) SetImageAutoResize(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("images", "autoResize", func(settings *Settings) {
		if settings.Images == nil {
			settings.Images = &SettingsImages{}
		}
		settings.Images.AutoResize = &enabled
	})
}

// GetBlockImages reports the block-images toggle.
func (m *SettingsManager) GetBlockImages() bool {
	settings := m.merged.Load()
	return settings.Images != nil && settings.Images.BlockImages != nil && *settings.Images.BlockImages
}

// SetBlockImages stores the block-images toggle.
func (m *SettingsManager) SetBlockImages(blocked bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("images", "blockImages", func(settings *Settings) {
		if settings.Images == nil {
			settings.Images = &SettingsImages{}
		}
		settings.Images.BlockImages = &blocked
	})
}

// GetEnabledModels returns the model patterns for cycling.
func (m *SettingsManager) GetEnabledModels() []string {
	settings := m.merged.Load()
	// The snapshot is shared with every reader; clip the capacity so a caller
	// that appends (addPersistedDefaultToNonEmptyScope) gets its own array
	// instead of writing into the published one.
	return slices.Clip(settings.EnabledModels)
}

// SetEnabledModels stores the model patterns for cycling.
func (m *SettingsManager) SetEnabledModels(patterns []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.globalSettings.EnabledModels = patterns
	m.markModified("enabledModels", "")
	m.save()
}

// GetDefaultTools returns the resolved default tool selection, or nil when no
// settings layer sets defaultTools.
func (m *SettingsManager) GetDefaultTools() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	settings := m.settings
	if settings.DefaultTools != nil {
		return resolveDefaultTools(settings.DefaultTools)
	}
	if slices.Contains(m.projectRejected, "/defaultTools") {
		return []string{}
	}
	if slices.Contains(m.globalRejected, "/defaultTools") {
		if m.projectSettings.DefaultTools == nil {
			return []string{}
		}
		return resolveDefaultTools(m.projectSettings.DefaultTools)
	}
	return nil
}

// GetDoubleEscapeAction returns the double-escape action (default tree).
func (m *SettingsManager) GetDoubleEscapeAction() string {
	settings := m.merged.Load()
	if settings.DoubleEscapeAction == nil {
		return "tree"
	}
	return *settings.DoubleEscapeAction
}

// SetDoubleEscapeAction stores the double-escape action.
func (m *SettingsManager) SetDoubleEscapeAction(action string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("doubleEscapeAction", "", func(settings *Settings) {
		settings.DoubleEscapeAction = &action
	})
}

// GetTreeFilterMode returns the tree filter mode (default default).
func (m *SettingsManager) GetTreeFilterMode() string {
	settings := m.merged.Load()
	if settings.TreeFilterMode != nil {
		value := *settings.TreeFilterMode
		if slices.Contains([]string{"default", "no-tools", "user-only", "labeled-only", "all"}, value) {
			return value
		}
	}
	return "default"
}

// SetTreeFilterMode stores the tree filter mode.
func (m *SettingsManager) SetTreeFilterMode(mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("treeFilterMode", "", func(settings *Settings) {
		settings.TreeFilterMode = &mode
	})
}

// GetShowHardwareCursor reports the hardware-cursor toggle (settings, then
// PI_HARDWARE_CURSOR).
func (m *SettingsManager) GetShowHardwareCursor() bool {
	settings := m.merged.Load()
	if settings.ShowHardwareCursor != nil {
		return *settings.ShowHardwareCursor
	}
	return os.Getenv("PI_HARDWARE_CURSOR") == "1"
}

// SetShowHardwareCursor stores the hardware-cursor toggle.
func (m *SettingsManager) SetShowHardwareCursor(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("showHardwareCursor", "", func(settings *Settings) {
		settings.ShowHardwareCursor = &enabled
	})
}

// GetEditorPaddingX returns the editor padding (clamped 0..3).
func (m *SettingsManager) GetEditorPaddingX() int {
	settings := m.merged.Load()
	if settings.EditorPaddingX == nil {
		return 0
	}
	return *settings.EditorPaddingX
}

// SetEditorPaddingX stores the editor padding.
func (m *SettingsManager) SetEditorPaddingX(padding int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("editorPaddingX", "", func(settings *Settings) {
		padding = max(0, min(3, padding))
		settings.EditorPaddingX = &padding
	})
}

// GetOutputPad returns the output padding (0 or 1).
func (m *SettingsManager) GetOutputPad() int {
	settings := m.merged.Load()
	if settings.OutputPad != nil && *settings.OutputPad == 0 {
		return 0
	}
	return 1
}

// SetOutputPad stores the output padding.
func (m *SettingsManager) SetOutputPad(padding int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("outputPad", "", func(settings *Settings) {
		settings.OutputPad = &padding
	})
}

// GetAutocompleteMaxVisible returns the autocomplete item limit (default 5).
func (m *SettingsManager) GetAutocompleteMaxVisible() int {
	settings := m.merged.Load()
	if settings.AutocompleteMaxVisible == nil {
		return 5
	}
	return *settings.AutocompleteMaxVisible
}

// SetAutocompleteMaxVisible stores the autocomplete item limit.
func (m *SettingsManager) SetAutocompleteMaxVisible(maxVisible int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("autocompleteMaxVisible", "", func(settings *Settings) {
		maxVisible = max(3, min(20, maxVisible))
		settings.AutocompleteMaxVisible = &maxVisible
	})
}

// GetCodeBlockIndent returns the markdown code block indent (default two spaces).
func (m *SettingsManager) GetCodeBlockIndent() string {
	settings := m.merged.Load()
	if settings.Markdown == nil || settings.Markdown.CodeBlockIndent == nil {
		return "  "
	}
	return *settings.Markdown.CodeBlockIndent
}

// GetMermaidRenderingMode returns the mermaid rendering mode.
func (m *SettingsManager) GetMermaidRenderingMode() string {
	settings := m.merged.Load()
	if settings.Markdown != nil && settings.Markdown.Mermaid != nil {
		value := *settings.Markdown.Mermaid
		if value == "off" || value == "final" {
			return value
		}
	}
	return "streaming"
}

// SetMermaidRenderingMode stores the mermaid rendering mode.
func (m *SettingsManager) SetMermaidRenderingMode(mode string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("markdown", "mermaid", func(settings *Settings) {
		if settings.Markdown == nil {
			settings.Markdown = &SettingsMarkdown{}
		}
		settings.Markdown.Mermaid = &mode
	})
}

// GetShowLinkUrls reports whether Markdown link targets are printed next to
// clickable links (default false; pi v1.11.0 119d5c9e1 settings-manager.ts).
func (m *SettingsManager) GetShowLinkUrls() bool {
	settings := m.merged.Load()
	return settings.Markdown != nil && settings.Markdown.ShowLinkUrls != nil && *settings.Markdown.ShowLinkUrls
}

// SetShowLinkUrls stores the global Markdown showLinkUrls flag.
func (m *SettingsManager) SetShowLinkUrls(show bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("markdown", "showLinkUrls", func(settings *Settings) {
		if settings.Markdown == nil {
			settings.Markdown = &SettingsMarkdown{}
		}
		settings.Markdown.ShowLinkUrls = &show
	})
}

// GetWarnings returns a copy of the warning toggles.
func (m *SettingsManager) GetWarnings() SettingsWarnings {
	settings := m.merged.Load()
	out := SettingsWarnings{}
	if settings.Warnings != nil {
		out = *settings.Warnings
	}
	return out
}

// SetWarnings stores the warning toggles.
func (m *SettingsManager) SetWarnings(warnings SettingsWarnings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setSetting("warnings", "", func(settings *Settings) {
		copied := warnings
		settings.Warnings = &copied
	})
}
