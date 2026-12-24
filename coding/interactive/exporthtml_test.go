package interactive

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// pi v1.4.0 (4a080252), core/export-html/index.ts exportFromFile applies
// normalizePath to an explicit outputPath, including home-directory expansion.
func TestExportFromFileExpandsHomeOutputPath(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{SessionDir: dir})
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}})
	manager.AppendMessage(&ai.AssistantMessage{
		Content: ai.ContentList{ai.TextContent{Text: "hello"}}, StopReason: ai.StopStop,
	})

	got, err := ExportFromFile(manager.GetSessionFile(), "~/export.html", "dark")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "export.html")
	if got != want {
		t.Fatalf("output path = %q, want %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expanded export missing: %v", err)
	}
}

// pi v1.10.0 23b38e60d core/agent-session.ts exportToHtml picks the export
// theme from [options.themeName, settingsManager.getTheme()] and only accepts
// a candidate getThemeByName can load; when neither loads, getResolvedThemeColors
// falls back to the current theme. The interactive /export and RPC paths pass
// the raw settings value, which can be an auto setting like "light/dark", so
// the export must validate the candidate and fall back to the session setting
// or active theme instead of emitting an empty theme variable block.
func TestExportSessionToHTMLValidatesThemeNameLikeAgentSession(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	darkColors, err := GetResolvedThemeColors("dark")
	if err != nil {
		t.Fatal(err)
	}
	lightColors, err := GetResolvedThemeColors("light")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{SessionDir: t.TempDir()})
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}})
	settings := coding.NewSettingsManagerFromFiles(dir, t.TempDir(), coding.SettingsManagerCreateOptions{})
	session, err := coding.NewAgentSession(&coding.SessionConfig{
		Cwd: dir, Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
		Control: &coding.AgentSessionControl{Settings: settings},
	})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	defer session.Dispose()
	session.Sessions = manager

	export := func(themeName string) string {
		t.Helper()
		path, err := ExportSessionToHTML(session, filepath.Join(t.TempDir(), "export.html"), themeName)
		if err != nil {
			t.Fatalf("export themeName=%q: %v", themeName, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	invalid := export("light/dark")
	if want := "--accent: " + darkColors["accent"] + ";"; !strings.Contains(invalid, want) {
		t.Fatalf("invalid option theme exported without the active theme accent %q", want)
	}
	settings.SetTheme("light")
	fromSettings := export("")
	if want := "--accent: " + lightColors["accent"] + ";"; !strings.Contains(fromSettings, want) {
		t.Fatalf("empty option theme exported without the session setting accent %q", want)
	}
}

// pi v1.4.0 (4a080252), core/export-html/index.ts exportSessionToHtml uses
// the same normalizePath rule for the live /export and RPC export_html paths.
func TestExportSessionToHTMLExpandsHomeOutputPath(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{SessionDir: dir})
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}})
	manager.AppendMessage(&ai.AssistantMessage{
		Content: ai.ContentList{ai.TextContent{Text: "hello"}}, StopReason: ai.StopStop,
	})
	session, err := coding.NewAgentSession(&coding.SessionConfig{
		Cwd: dir, Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	session.Sessions = manager
	got, err := ExportSessionToHTML(session, "~/export.html", "dark")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "export.html")
	if got != want {
		t.Fatalf("output path = %q, want %q", got, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("expanded export missing: %v", err)
	}
}

// TestAnsiToHTML pins the converter against upstream ansi-to-html.ts
// semantics: SGR styling spans, 256-color and RGB extensions, resets, and
// HTML escaping of the payload text.
func TestAnsiToHTML(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain escapes nothing", "hello", "hello"},
		{"escapes html", `a<b>&"c"`, "a&lt;b&gt;&amp;&quot;c&quot;"},
		{"bold", "\x1b[1mbold\x1b[0m", `<span style="font-weight:bold">bold</span>`},
		{"standard fg", "\x1b[31mred\x1b[0m", `<span style="color:#800000">red</span>`},
		{"bright fg", "\x1b[91mbright\x1b[0m", `<span style="color:#ff0000">bright</span>`},
		{"bg", "\x1b[41;37mrev\x1b[0m", `<span style="color:#c0c0c0;background-color:#800000">rev</span>`},
		{"256 color", "\x1b[38;5;208morange\x1b[0m", `<span style="color:#ff8700">orange</span>`},
		{"rgb", "\x1b[38;2;12;34;56mx\x1b[0m", `<span style="color:rgb(12,34,56)">x</span>`},
		{"dim italic underline", "\x1b[2;3;4ms\x1b[0m", `<span style="opacity:0.6;font-style:italic;text-decoration:underline">s</span>`},
		{"reset between", "\x1b[1ma\x1b[0mb", `<span style="font-weight:bold">a</span>b`},
		{"empty reset only", "\x1b[0m", ""},
		// Reference: pi v1.10.0 23b38e60d core/export-html/ansi-to-html.ts
		// color256ToHex. Only `index < 16` and `index < 232` are bounded; any
		// larger index takes the grayscale ramp, whose hex is padded but never
		// clamped, so 1000 emits gray = 8 + (1000-232)*10 = 7688 as "1e08" per
		// channel. The port clamped it to black instead.
		{"256 color past the table", "\x1b[38;5;1000mx\x1b[0m", `<span style="color:#1e081e081e08">x</span>`},
	}
	for _, testCase := range cases {
		if got := AnsiToHTML(testCase.in); got != testCase.want {
			t.Errorf("%s: got %q want %q", testCase.name, got, testCase.want)
		}
	}
	if got := AnsiLinesToHTML([]string{"a", ""}); got != `<div class="ansi-line">a</div><div class="ansi-line">&nbsp;</div>` {
		t.Errorf("lines: %q", got)
	}
}

// pi v1.4.0 packages/coding-agent/src/modes/interactive/theme/theme-schema.ts
// accepts string export colors, packages/coding-agent/src/modes/interactive/theme/theme.ts
// returns them raw, and packages/coding-agent/src/core/export-html/index.ts
// inserts them into a style element. Guard that context.
func TestGenerateSessionHTMLEscapesCustomExportCSS(t *testing.T) {
	dir := t.TempDir()
	SetCustomThemesDir(dir)
	SetRegisteredThemes(nil)
	t.Cleanup(func() {
		SetCustomThemesDir("")
		SetRegisteredThemes(nil)
	})
	colors := make(map[string]string, len(requiredThemeColors))
	for _, key := range requiredThemeColors {
		colors[key] = "#123456"
	}
	document, err := json.Marshal(map[string]any{
		"name":   "hostile-export-color",
		"colors": colors,
		"export": map[string]string{
			"pageBg": `#123456</style><script>window.injected=1</script><style>`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hostile.json"), document, 0o600); err != nil {
		t.Fatal(err)
	}
	got := GenerateSessionHTML(&exportSessionData{}, "hostile-export-color")
	if strings.Contains(got, `</style><script>window.injected=1</script>`) {
		t.Fatal("custom export color escaped the style element")
	}
}

// pi v1.4.0 packages/coding-agent/src/modes/interactive/theme/theme.ts
// catches invalid export color resolution instead of crashing the HTML export.
func TestGetThemeExportColorsInvalidVariableReturnsEmpty(t *testing.T) {
	dir := t.TempDir()
	SetCustomThemesDir(dir)
	SetRegisteredThemes(nil)
	t.Cleanup(func() {
		SetCustomThemesDir("")
		SetRegisteredThemes(nil)
	})
	colors := make(map[string]string, len(requiredThemeColors))
	for _, key := range requiredThemeColors {
		colors[key] = "#123456"
	}
	document, err := json.Marshal(map[string]any{
		"name":   "invalid-export-color",
		"colors": colors,
		"export": map[string]string{"pageBg": "missing-variable"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "invalid.json"), document, 0o600); err != nil {
		t.Fatal(err)
	}
	pageBg, cardBg, infoBg, err := GetThemeExportColors("invalid-export-color")
	if err != nil {
		t.Fatal(err)
	}
	if pageBg != "" || cardBg != "" || infoBg != "" {
		t.Fatalf("invalid export colors = %q %q %q, want all empty", pageBg, cardBg, infoBg)
	}
}

// pi v1.4.0 packages/coding-agent/src/modes/interactive/theme/theme-schema.ts
// rejects unknown color keys; packages/coding-agent/src/core/export-html/index.ts
// emits accepted keys as CSS vars.
func TestGenerateSessionHTMLRejectsUnknownThemeColorKey(t *testing.T) {
	dir := t.TempDir()
	SetCustomThemesDir(dir)
	SetRegisteredThemes(nil)
	t.Cleanup(func() {
		SetCustomThemesDir("")
		SetRegisteredThemes(nil)
	})
	colors := make(map[string]string, len(requiredThemeColors)+1)
	for _, key := range requiredThemeColors {
		colors[key] = "#123456"
	}
	colors[`bad</style><script>window.injected=2</script><style>`] = "#123456"
	document, err := json.Marshal(map[string]any{
		"name":   "unknown-color-key",
		"colors": colors,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unknown.json"), document, 0o600); err != nil {
		t.Fatal(err)
	}
	got := GenerateSessionHTML(&exportSessionData{}, "unknown-color-key")
	if strings.Contains(got, `</style><script>window.injected=2</script>`) {
		t.Fatal("unknown theme color key escaped into the HTML style element")
	}
}

// TestExportSessionToHTML drives a real session file through the exporter
// and pins the document structure plus the embedded session payload.
func TestExportSessionToHTML(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: new(true)})
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"}
	agentSession, sessionErr := coding.NewAgentSession(&coding.SessionConfig{
		Cwd: dir, Model: model, StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
	})
	if sessionErr != nil {
		t.Fatalf("session: %v", sessionErr)
	}
	agentSession.Sessions = manager
	userMessage := &ai.UserMessage{Content: ai.StringOrBlocks{Text: "export me"}}
	manager.AppendMessage(userMessage)
	assistant := &ai.AssistantMessage{Content: ai.ContentList{ai.TextContent{Text: "here you go"}}, StopReason: ai.StopStop}
	manager.AppendMessage(assistant)

	session := &AppSession{AgentSession: agentSession}
	// Upstream's default output path is a relative file in process.cwd().
	defaultOutput, err := session.ExportSessionToHTML("", "dark")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	wantName := coding.AppName + "-session-" + strings.TrimSuffix(filepath.Base(manager.GetSessionFile()), ".jsonl") + ".html"
	if defaultOutput != wantName {
		t.Fatalf("output = %q want %q", defaultOutput, wantName)
	}
	if err := os.Remove(defaultOutput); err != nil {
		t.Fatal(err)
	}

	output := filepath.Join(dir, "export.html")
	if _, err := session.ExportSessionToHTML(output, "dark"); err != nil {
		t.Fatalf("export: %v", err)
	}
	html, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	document := string(html)
	for _, placeholder := range []string{"{{CSS}}", "{{JS}}", "{{SESSION_DATA}}", "{{MARKED_JS}}", "{{MARKED_CJK_FRIENDLY_JS}}", "{{HIGHLIGHT_JS}}", "{{THEME_VARS}}", "{{BODY_BG}}"} {
		if strings.Contains(document, placeholder) {
			t.Errorf("placeholder %s not substituted", placeholder)
		}
	}
	// JS String.replace expands `$` patterns in the replacement, and the pinned
	// bundles contain them, so the reference's own export loses bytes: its
	// highlight bundle's `$&` becomes the literal "{{HIGHLIGHT_JS}}" and its
	// footer `$${totalCost.toFixed(3)}` collapses to `${...}`, an undefined
	// identifier. Pier substitutes literally (D386).
	if !strings.Contains(document, `[-+*\/?!$&|:<=>@^~]`) {
		t.Error("export lost the highlight bundle's $& selector to replacement expansion")
	}
	if !strings.Contains(document, "$${totalCost.toFixed(3)}") {
		t.Error("export lost the footer's literal $${totalCost} to replacement expansion")
	}
	// The pinned export bundles Marked's CJK-friendly tokenizer override, which
	// its template.js applies to emStrong; without it exported emphasis next to
	// CJK text renders differently from the reference.
	if !strings.Contains(document, "marked-cjk-friendly v0.1.2") {
		t.Error("export document does not embed the CJK-friendly Marked bundle")
	}
	if !strings.Contains(document, "markedCjkFriendly().tokenizer.emStrong") {
		t.Error("export document does not apply the CJK-friendly emStrong override")
	}
	// Decode the embedded payload and check the session data round-trips.
	payload := []byte(decodeExportPayload(t, document))
	var data struct {
		Header  json.RawMessage `json:"header"`
		Entries []struct {
			Type    string          `json:"type"`
			Message json.RawMessage `json:"message"`
		} `json:"entries"`
		LeafID        *string                    `json:"leafId"`
		SystemPrompt  string                     `json:"systemPrompt"`
		RenderedTools map[string]json.RawMessage `json:"renderedTools"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	if data.Header == nil || len(data.Entries) != 2 || data.LeafID == nil {
		t.Fatalf("payload shape: header=%v entries=%d leaf=%v", data.Header, len(data.Entries), data.LeafID)
	}
	if role, text := exportPayloadMessage(t, data.Entries[0].Message); role != "user" || text != "export me" {
		t.Fatalf("first entry = %q %q, want user %q", role, text, "export me")
	}
	if role, text := exportPayloadMessage(t, data.Entries[1].Message); role != "assistant" || text != "here you go" {
		t.Fatalf("second entry = %q %q, want assistant %q", role, text, "here you go")
	}
	// Bash/read/write/edit/ls are template-rendered; nothing pre-rendered here.
	if len(data.RenderedTools) != 0 {
		t.Fatalf("renderedTools = %v", data.RenderedTools)
	}
}

// TestExportSessionToHTMLErrors pins the upstream error messages.
func TestExportSessionToHTMLErrors(t *testing.T) {
	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: new(true)})
	session := &AppSession{AgentSession: &coding.AgentSession{Sessions: manager}}
	if _, err := session.ExportSessionToHTML("", ""); err == nil || err.Error() != "Nothing to export yet - start a conversation first" {
		t.Fatalf("err = %v", err)
	}
	empty := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: new(false)})
	bare := &AppSession{AgentSession: &coding.AgentSession{Sessions: empty}}
	if _, err := bare.ExportSessionToHTML("", ""); err == nil || err.Error() != "Cannot export in-memory session to HTML" {
		t.Fatalf("err = %v", err)
	}
}

// TestExportHiddenMessageToggle pins b2bd111f2: the export template grows an H
// toggle for custom messages with display=false, and the entry carries
// display:false into the embedded payload. Upstream adds no test for this.
func TestExportHiddenMessageToggle(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: new(true)})
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}})
	manager.AppendCustomMessageEntry("preset-state", json.RawMessage(`"hidden payload"`), false, nil)

	agentSession, err := coding.NewAgentSession(&coding.SessionConfig{
		Cwd:   dir,
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	agentSession.Sessions = manager

	output := filepath.Join(dir, "hidden.html")
	if _, err := (&AppSession{AgentSession: agentSession}).ExportSessionToHTML(output, "dark"); err != nil {
		t.Fatal(err)
	}
	html, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	document := string(html)
	for _, marker := range []string{
		`data-action="toggle-hidden-messages"`,
		"hook-message-hidden",
		"show-hidden-messages",
		"H toggle hidden messages",
	} {
		if !strings.Contains(document, marker) {
			t.Errorf("export is missing %q", marker)
		}
	}
	payload := decodeExportPayload(t, document)
	var exported struct {
		Entries []struct {
			Type       string `json:"type"`
			CustomType string `json:"customType"`
			Display    *bool  `json:"display"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(payload), &exported); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	found := false
	for _, entry := range exported.Entries {
		if entry.Type != "custom_message" {
			continue
		}
		found = true
		if entry.CustomType != "preset-state" {
			t.Errorf("custom message type = %q, want %q", entry.CustomType, "preset-state")
		}
		if entry.Display == nil || *entry.Display {
			t.Errorf("custom message display = %v, want false", entry.Display)
		}
	}
	if !found {
		t.Fatalf("custom message entry missing from payload: %s", payload)
	}
}

// TestExportFromFile drives a session file that this process never opened,
// which is what `pier --export <file>` does (upstream exportFromFile).
func TestExportFromFile(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: new(true)})
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "export me"}})
	manager.AppendMessage(&ai.AssistantMessage{
		Content: ai.ContentList{ai.TextContent{Text: "here you go"}}, StopReason: ai.StopStop,
	})
	sessionFile := manager.GetSessionFile()
	if sessionFile == "" {
		t.Fatal("no session file was written")
	}
	if _, err := os.Stat(sessionFile); err != nil {
		t.Fatalf("session file: %v", err)
	}

	output := filepath.Join(dir, "from-file.html")
	got, err := ExportFromFile(sessionFile, output, "dark")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if got != output {
		t.Errorf("output = %q, want %q", got, output)
	}
	html, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	// The payload is embedded base64-encoded; decode it and check the entries
	// travelled, rather than matching the whole document.
	if !strings.Contains(string(html), "<!DOCTYPE html>") {
		t.Error("not an HTML document")
	}
	payload := decodeExportPayload(t, string(html))
	// A file-based export carries no system prompt or tool set (the process
	// never had them), which upstream expresses as undefined.
	var data struct {
		SystemPrompt string            `json:"systemPrompt"`
		Tools        []json.RawMessage `json:"tools"`
		Entries      []struct {
			Type    string          `json:"type"`
			Message json.RawMessage `json:"message"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	if data.SystemPrompt != "" || len(data.Tools) != 0 {
		t.Errorf("a file export should carry no prompt or tools: %s", payload)
	}
	if len(data.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(data.Entries))
	}
	wantMessages := []struct{ role, text string }{{"user", "export me"}, {"assistant", "here you go"}}
	for index, want := range wantMessages {
		role, text := exportPayloadMessage(t, data.Entries[index].Message)
		if role != want.role || text != want.text {
			t.Errorf("entry %d = %q %q, want %q %q", index, role, text, want.role, want.text)
		}
	}
}

// decodeExportPayload pulls the base64 session payload out of an export
// document.
func decodeExportPayload(t *testing.T, document string) string {
	t.Helper()
	const tag = `<script id="session-data" type="application/json">`
	start := strings.Index(document, tag)
	if start < 0 {
		t.Fatalf("no session payload in the document")
	}
	start += len(tag)
	end := strings.Index(document[start:], "</script>")
	if end < 0 {
		t.Fatalf("unterminated session payload")
	}
	payload, err := base64.StdEncoding.DecodeString(document[start : start+end])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	return string(payload)
}

func exportPayloadMessage(t *testing.T, raw json.RawMessage) (role, text string) {
	t.Helper()
	var message struct {
		Role    string            `json:"role"`
		Content ai.StringOrBlocks `json:"content"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatalf("message json: %v", err)
	}
	if message.Content.String() {
		return message.Role, message.Content.Text
	}
	parts := make([]string, 0, len(message.Content.Blocks))
	for _, block := range message.Content.Blocks {
		textBlock, ok := block.(ai.TextContent)
		if !ok {
			t.Fatalf("message content block = %T, want text", block)
		}
		parts = append(parts, textBlock.Text)
	}
	return message.Role, strings.Join(parts, "\n")
}

// A file that does not exist is an error naming the resolved path, not a panic
// or an empty document (upstream throws "File not found: <path>").
func TestExportFromFileMissing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.jsonl")
	_, err := ExportFromFile(missing, "", "dark")
	if err == nil {
		t.Fatal("expected an error")
	}
	if want := "File not found: " + missing; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
}

// An empty output path defaults to <app>-session-<basename>.html.
func TestExportFromFileDefaultOutputName(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: new(true)})
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hi"}})
	manager.AppendMessage(&ai.AssistantMessage{
		Content: ai.ContentList{ai.TextContent{Text: "hello"}}, StopReason: ai.StopStop,
	})
	sessionFile := manager.GetSessionFile()

	got, err := ExportFromFile(sessionFile, "", "dark")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Remove(got); err != nil {
			t.Errorf("remove export: %v", err)
		}
	})
	want := coding.AppName + "-session-" + strings.TrimSuffix(filepath.Base(sessionFile), ".jsonl") + ".html"
	if got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// Upstream's live export always carries systemPrompt and tools (JSON.stringify
// keeps "" and []), while the standalone file export leaves them undefined.
func TestExportSessionDataShape(t *testing.T) {
	emptyPrompt := ""
	emptyTools := []exportTool{}
	live, err := ai.MarshalJSON(&exportSessionData{SystemPrompt: &emptyPrompt, Tools: &emptyTools})
	if err != nil {
		t.Fatal(err)
	}
	var liveObject map[string]json.RawMessage
	if err := json.Unmarshal(live, &liveObject); err != nil {
		t.Fatal(err)
	}
	if string(liveObject["systemPrompt"]) != `""` || string(liveObject["tools"]) != `[]` {
		t.Fatalf("live = %s", live)
	}
	standalone, err := ai.MarshalJSON(&exportSessionData{})
	if err != nil {
		t.Fatal(err)
	}
	var standaloneObject map[string]json.RawMessage
	if err := json.Unmarshal(standalone, &standaloneObject); err != nil {
		t.Fatal(err)
	}
	if _, hasPrompt := standaloneObject["systemPrompt"]; hasPrompt {
		t.Fatalf("standalone = %s, want no systemPrompt", standalone)
	}
	if _, hasTools := standaloneObject["tools"]; hasTools {
		t.Fatalf("standalone = %s, want no tools", standalone)
	}
}

// The RPC export_html seam calls the package function directly, without an
// AppSession wrapper (upstream agent-session.exportToHtml).
func TestExportSessionToHTMLPackageFunction(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: new(true)})
	agentSession, err := coding.NewAgentSession(&coding.SessionConfig{
		Cwd: dir, Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
	})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	agentSession.Sessions = manager
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "export me"}})

	output := filepath.Join(dir, "rpc-export.html")
	path, err := ExportSessionToHTML(agentSession, output, "")
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if path != output {
		t.Fatalf("path = %q want %q", path, output)
	}
	if _, err := os.Stat(output); err != nil {
		t.Fatalf("stat: %v", err)
	}
}

// TestExportThemeVarsAreSorted pins D482. core/export-html/index.ts
// generateThemeVars walks Object.entries(getResolvedThemeColors(...)), so the
// reference writes the theme's own key order into the document: "customMessageLabel"
// comes before "customMessageBg" and "mdCode" before "dim". A Go map has no
// order, so the port sorts the names; the declarations are the same set and the
// order of CSS custom properties does not change the rendering.
func TestExportThemeVarsAreSorted(t *testing.T) {
	useBuiltinPierThemeForTest(t)

	vars := generateThemeVars("dark")
	declarations := strings.Split(vars, "\n      ")
	if len(declarations) < 4 {
		t.Fatalf("theme vars = %q", vars)
	}
	colors, err := GetResolvedThemeColors("dark")
	if err != nil {
		t.Fatalf("theme colors: %v", err)
	}

	names := make([]string, 0, len(declarations))
	for _, declaration := range declarations[:len(declarations)-3] {
		name, value, ok := strings.Cut(declaration, ": ")
		if !ok || !strings.HasPrefix(name, "--") || value != colors[strings.TrimPrefix(name, "--")]+";" {
			t.Fatalf("bad declaration %q", declaration)
		}
		names = append(names, strings.TrimPrefix(name, "--"))
	}
	if want := slices.Sorted(maps.Keys(colors)); !slices.Equal(names, want) {
		t.Errorf("theme vars = %v, want %v", names, want)
	}
	pageBg, cardBg, infoBg, err := GetThemeExportColors("dark")
	if err != nil {
		t.Fatal(err)
	}
	wantTail := []string{"--exportPageBg: " + pageBg + ";", "--exportCardBg: " + cardBg + ";", "--exportInfoBg: " + infoBg + ";"}
	if tail := declarations[len(declarations)-3:]; !slices.Equal(tail, wantTail) {
		t.Errorf("export vars = %v, want %v", tail, wantTail)
	}
}

// TestExportWritePublishesAtomically pins: /export wrote its target with
// O_TRUNC, so exporting over an existing file destroyed that file before the new
// HTML was durable. The write now goes through coding.WritePrivateFile, which
// renames a fully written temp file into place.
func TestExportWritePublishesAtomically(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Errorf("restore temp dir mode: %v", err)
		}
	})
	path := filepath.Join(dir, "notes.html")

	previous := []byte("<p>previous export</p>\n")
	if err := coding.WritePrivateFile(path, previous); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	// The successful path publishes the new content and keeps no debris.
	if err := coding.WritePrivateFile(path, []byte("<p>second export</p>\n")); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "<p>second export</p>\n" {
		t.Fatalf("second write left %q (%v)", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "notes.html" {
		t.Errorf("the export left debris beside its target: %v", entries)
	}

	// A write that cannot publish must fail without touching the target.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := coding.WritePrivateFile(path, []byte("<p>third export</p>\n")); err == nil {
		t.Fatalf("a write that cannot create its new file reported success")
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("the failed export removed the target: %v", readErr)
	}
	if string(got) != "<p>second export</p>\n" {
		t.Errorf("the failed export left %q, want the previous content", got)
	}
}

// pi v1.4.0 (4a080252), core/export-html/index.ts generateHtml inserts a
// base64 JSON payload and the embedded assets into the HTML template. In Go,
// every replacement after that insertion copies the entire payload again.
func TestGenerateSessionHTMLBoundsLargePayloadAllocations(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	const size = 2 << 20
	prompt := strings.Repeat("x", size)
	data := &exportSessionData{SystemPrompt: &prompt, Entries: []coding.SessionEntry{}}
	// Warm type/theme metadata, then measure both operations with cold pools
	// and no automatic GC. JSON allocation costs vary under race instrumentation
	// and are not the template-copy overhead this regression bounds.
	GenerateSessionHTML(data, "dark")
	previousGC := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(previousGC)
	runtime.GC()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	payload, err := ai.MarshalJSON(data)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	serializationBytes := after.TotalAlloc - before.TotalAlloc

	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&before)
	document := GenerateSessionHTML(data, "dark")
	runtime.ReadMemStats(&after)
	allocated := after.TotalAlloc - before.TotalAlloc
	overhead := int64(allocated) - int64(serializationBytes)
	// Allow two base64 buffers, one final document, plus headroom for fixed
	// assets and a race-instrumented encoder pool miss (one 4 MiB buffer).
	// Not three additional payload-sized documents.
	budget := int64(3*base64.StdEncoding.EncodedLen(len(payload)) + 7<<20)
	t.Logf("2 MiB prompt: total=%d, serialization=%d, assembly overhead=%d", allocated, serializationBytes, overhead)
	if overhead > budget {
		t.Errorf("export assembly allocated %d bytes beyond serialization, want at most %d", overhead, budget)
	}

	// The whole document must match a small export with only its embedded
	// session data replaced. Asset insertion must not change payload bytes.
	empty := GenerateSessionHTML(&exportSessionData{}, "dark")
	oldPayload := decodeExportPayload(t, empty)
	want := strings.Replace(empty,
		base64.StdEncoding.EncodeToString([]byte(oldPayload)),
		base64.StdEncoding.EncodeToString(payload), 1)
	if document != want {
		t.Fatal("large export changed document or session payload bytes")
	}
}

// OSC 8 hyperlinks become real links in the exported HTML when the URL is http,
// https or mailto; other OSC/CSI/APC sequences and stray ESC characters are
// dropped (ansi-to-html.ts, v1.6.0, #12052).
func TestAnsiToHTMLConvertsOSC8Hyperlinks(t *testing.T) {
	link := "\x1b]8;;https://example.test/a?b=1&c=2\x07label\x1b]8;;\x07"
	if got := AnsiToHTML(link); got != `<a href="https://example.test/a?b=1&amp;c=2">label</a>` {
		t.Fatalf("osc8 link = %q", got)
	}
	// mailto keeps its URL, other schemes lose the link but keep the text.
	if got := AnsiToHTML("\x1b]8;;mailto:dev@example.test\x1b\\post\x1b]8;;\x1b\\"); got != `<a href="mailto:dev@example.test">post</a>` {
		t.Fatalf("mailto link = %q", got)
	}
	if got := AnsiToHTML("\x1b]8;;javascript:alert(1)\x07bad\x1b]8;;\x07"); got != "bad" {
		t.Fatalf("unsafe link = %q, want the text only", got)
	}
	// Other escape sequences and stray ESC bytes do not reach the HTML.
	got := AnsiToHTML("a\x1b[2Kb\x1b]0;title\x07c\x1b_Payload\x1b\\d\x1be")
	if got != "abcde" {
		t.Fatalf("other sequences = %q, want them dropped", got)
	}
	// Style spans nest inside a link.
	styled := AnsiToHTML("\x1b]8;;https://example.test\x07\x1b[31mred\x1b[0m\x1b]8;;\x07")
	if !strings.Contains(styled, `<a href="https://example.test">`) || !strings.Contains(styled, ">red</span>") {
		t.Fatalf("styled link = %q", styled)
	}
}

// A click on a link inside an expandable tool result must not toggle the card:
// the reader is following the link, not collapsing the output
// (export-html/tool-renderer.ts and template.js, v1.6.0, #12052). The pin guards
// only the ansi-rendered card; the port guards every toggle (D863).
func TestExportTemplateDoesNotToggleOnLinkClicks(t *testing.T) {
	data, err := os.ReadFile("exporthtml/template.js")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	count := strings.Count(script, "classList.toggle('expanded')") + strings.Count(script, `classList.toggle(\'expanded\')`)
	if count == 0 {
		t.Fatal("the template has no expandable toggle to guard")
	}
	if guarded := strings.Count(script, "event.target.closest('a')"); guarded < count {
		t.Fatalf("%d of %d toggles ignore a link click", count-guarded, count)
	}
}

// An MCP tool card is pre-rendered into the export: the page's template has no
// branch for a custom tool, so without this it showed the raw arguments as JSON
// (export-html/tool-renderer.ts createToolHtmlRenderer). The built-in tools still
// stay with the template, which renders them itself.
func TestExportPrerendersMcpToolCards(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{Persist: new(true)})
	model := &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"}
	agentSession, err := coding.NewAgentSession(&coding.SessionConfig{
		Cwd: dir, Model: model,
		StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
	})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	agentSession.Sessions = manager
	agentSession.AttachExtraTools([]agent.AgentTool{{
		Name: "mcp__docs__search", Label: "docs/search", Description: "search",
		Parameters: json.RawMessage(`{"type":"object"}`),
	}})
	manager.AppendMessage(&ai.AssistantMessage{Content: ai.ContentList{
		ai.ToolCall{ID: "call-1", Name: "mcp__docs__search", Arguments: json.RawMessage(`{"uri":"file:///tmp/x"}`)},
	}, StopReason: ai.StopToolUse})
	manager.AppendMessage(&ai.ToolResultMessage{ToolCallID: "call-1", ToolName: "mcp__docs__search",
		Content: ai.UserContentList{ai.TextContent{Text: "line one\nline two"}}})

	session := &AppSession{AgentSession: agentSession}
	output := filepath.Join(dir, "export.html")
	if _, err := session.ExportSessionToHTML(output, "dark"); err != nil {
		t.Fatalf("export: %v", err)
	}
	document, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	payload := []byte(decodeExportPayload(t, string(document)))
	var data struct {
		RenderedTools map[string]struct {
			CallHTML            string `json:"callHtml"`
			ResultHTMLCollapsed string `json:"resultHtmlCollapsed"`
			ResultHTMLExpanded  string `json:"resultHtmlExpanded"`
		} `json:"renderedTools"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	tool, ok := data.RenderedTools["call-1"]
	if !ok {
		t.Fatalf("renderedTools = %v, want the MCP call", data.RenderedTools)
	}
	if !strings.Contains(tool.CallHTML, "docs/search") || !strings.Contains(tool.CallHTML, "file:///tmp/x") {
		t.Fatalf("callHtml = %q, want the MCP header", tool.CallHTML)
	}
	if !strings.Contains(tool.ResultHTMLExpanded, "line one") {
		t.Fatalf("resultHtmlExpanded = %q, want the rendered result", tool.ResultHTMLExpanded)
	}
}

// Reference: pi v1.6.0 core/export-html/ansi-to-html.ts strips the C0 controls
// a browser drops from a URL, and the ORDER is trim-then-strip:
// `hyperlink[1].trim().replace(/[\x00-\x1f\x7f]/g, "")` (D831). pier ran the
// strip first and trimmed afterwards, which is not the same function:
//
//	"\x01  https://…"  trim first keeps the interior space ("\x01  https://…"
//	                   trims to itself), then strip leaves " https://…", which
//	                   fails the scheme check, so the reference emits NO link.
//	                   pier stripped to "  https://…", trimmed, and emitted one.
//	"\uFEFFhttps://…"  JavaScript's trim removes U+FEFF, so the reference sees a
//	                   safe URL; pier's isSpaceRune does not, so it was dropped.
//
// Both directions are reproduced below, and the two still-valid shapes stay.
func TestAnsiToHTMLTrimsURLBeforeStrippingControls(t *testing.T) {
	cases := []struct{ name, input, want string }{
		// Trim runs first, so the interior space survives the strip and rejects it.
		{"control then spaces", "l\x1b]8;;\x01  https://example.test\x1b\\x", "lx"},
		{"control then one space", "l\x1b]8;;\x01 https://example.test\x1b\\x", "lx"},
		{"control then mailto", "l\x1b]8;;\x01 mailto:a@b.test\x1b\\x", "lx"},
		// JS trim removes U+FEFF, so this one IS a link.
		{"leading BOM", "l\x1b]8;;\uFEFFhttps://example.test\x1b\\x",
			`l<a href="https://example.test">x</a>`},
		// A URL that is only a control strips to "" and is not a link.
		{"control only", "l\x1b]8;;\x01\x1b\\x", "lx"},
		{"pure control prefix", "l\x1b]8;;\x01\x01https://example.test\x1b\\x",
			`l<a href="https://example.test">x</a>`},
		{"spaces only", "l\x1b]8;;  https://example.test\x1b\\x",
			`l<a href="https://example.test">x</a>`},
		{"trailing control", "l\x1b]8;;https://example.test\x7f\x1b\\x",
			`l<a href="https://example.test">x</a>`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := AnsiToHTML(testCase.input); got != testCase.want {
				t.Fatalf("AnsiToHTML(%q) = %q, want %q", testCase.input, got, testCase.want)
			}
		})
	}
}

// export-html/tool-renderer.ts createRenderContext gives a result render the
// call's recorded args and the result's isError; the port dropped both.
func TestRenderExportResultPassesArgsAndErrorFlag(t *testing.T) {
	var got *ToolRenderContext
	definition := &ToolRenderers{RenderResult: func(_ *SortToolResultContent, _ ToolRenderResultOptions, _ *Theme, context *ToolRenderContext) tui.Component {
		got = context
		return tui.NewText("x", 0, 0, nil)
	}}
	renderExportResult(definition, &SortToolResultContent{IsError: true}, false, nil, "/w", nil, "call-1", "the-args")
	if got == nil || got.Args != "the-args" || !got.IsError {
		t.Fatalf("context = %+v, want Args and IsError carried", got)
	}
}

// export-html/index.ts:208-224 adds a result entry only inside `if (rendered)`,
// after the result render succeeds, so a tool-call id whose result renders
// nothing leaves no member and the page falls back to its structured rendering.
// Pier created `rendered[id] = &renderedToolHTML{}` first and filled it
// afterwards, so an MCP result with empty output (a plain error, or a tool that
// returned nothing) put `"<id>":{}` into the exported JSON — a member the
// reference never writes. D688.
func TestExportedToolHTMLOmitsAResultThatRendersNothing(t *testing.T) {
	newRendererTestTheme(t)
	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{SessionDir: dir})
	session, err := coding.NewAgentSession(&coding.SessionConfig{
		Cwd:   dir,
		Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	session.Sessions = manager

	// An MCP result with no text: its renderer empties the container, so the
	// pre-rendered HTML is "".
	manager.AppendMessage(&ai.ToolResultMessage{
		ToolCallID: "call-empty", ToolName: "mcp__server__tool", Content: nil,
	})
	rendered := renderToolHTMLForExport(session, ActiveTheme(), dir)
	if entry, ok := rendered["call-empty"]; ok {
		t.Fatalf("an empty result produced map member %+v, want none", entry)
	}
}

// D742: the safe-scheme allowlist is /^(?:https?:|mailto:)/i, and JavaScript's
// `i` flag without /u folds ASCII only. Go's `(?i)` applies Unicode simple
// folding, which maps U+017F (LATIN SMALL LETTER LONG S) onto `s`, so the
// scheme "httpſ:" matched here and an OSC 8 hyperlink reached the exported page
// as a live <a href> where the reference emits plain text.
func TestAnsiToHTMLRejectsANonASCIISafeScheme(t *testing.T) {
	// The reference's regexp leaves long-s alone, so this is not a link.
	out := AnsiToHTML("\x1b]8;;http\u017f://evil\x07click\x1b]8;;\x07")
	if strings.Contains(out, "<a href=") {
		t.Fatalf("long-s scheme produced a link: %q", out)
	}
	if !strings.Contains(out, "click") {
		t.Fatalf("link text was dropped: %q", out)
	}
	// The real schemes still link.
	for _, url := range []string{"https://a", "HTTPS://a", "mailto:a@b", "MAILTO:a@b", "http://a"} {
		linked := AnsiToHTML("\x1b]8;;" + url + "\x07x\x1b]8;;\x07")
		if !strings.Contains(linked, `<a href="`) {
			t.Fatalf("%q did not link: %q", url, linked)
		}
	}
}

// D743: export-html/index.ts:52 is
// color.match(/^rgb\s*\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*\)$/), and
// JavaScript's `\s` includes NO-BREAK SPACE and the other Unicode spaces. Go's
// `\s` is ASCII only, so `rgb\u00a0(1, 2, 3)` parsed in the reference and fell
// through unadjusted here.
func TestAdjustBrightnessAcceptsUnicodeSpacesInAnRGBColor(t *testing.T) {
	for _, color := range []string{
		"rgb\u00a0(1, 2, 3)",
		"rgb(1,\u00a02,\u00a03\u00a0)",
		"rgb(\u20031, 2, 3)",
	} {
		if got := adjustBrightness(color, 2); got == color {
			t.Fatalf("%q was not adjusted", color)
		}
	}
	// ASCII spacing still works, and a non-color still passes through.
	if got := adjustBrightness("rgb(1, 2, 3)", 2); got != "rgb(2, 4, 6)" {
		t.Fatalf("got %q", got)
	}
	if got := adjustBrightness("not-a-color", 2); got != "not-a-color" {
		t.Fatalf("got %q", got)
	}
}

// D743 continues: modes/interactive/interactive-mode.ts:986 matches
// /##\s+\[?(\d+\.\d+\.\d+)\]?/ against the whole changelog blob, and JavaScript's
// `\s` includes the Unicode spaces. Go's ASCII-only `\s` fell back to the
// running version, so the collapsed notice named the wrong release.
func TestChangelogLatestVersionAcceptsUnicodeSpace(t *testing.T) {
	for _, blob := range []string{"## \u00a01.2.3\n\nbody", "## \ufeff1.2.3", "## \u20031.2.3"} {
		match := changelogLatestVersionPattern.FindStringSubmatch(blob)
		if match == nil {
			t.Fatalf("%q: no version found", blob)
		}
		if got := match[1] + "." + match[2] + "." + match[3]; got != "1.2.3" {
			t.Fatalf("%q: got %q", blob, got)
		}
	}
}

// TestExportHTMLSubstitutesAssetsLiterally pins D778. The reference substituted
// template placeholders with `String.prototype.replace(placeholder, value)`, whose
// replacement string expands `$$` to `$` and `$&` to the matched text, so the
// viewer script's `$${totalCost…}` and highlight.js's own `$` sequences were
// inserted changed (pi v1.8.0 41da1a524, export-html/index.ts). It passes a
// function instead, which disables that expansion.
//
// Go's strings.Replace has no replacement syntax at all, so pier cannot reproduce
// the bug; this test pins that reason rather than a behaviour change.
func TestExportHTMLSubstitutesAssetsLiterally(t *testing.T) {
	prefix, suffix := sessionHTMLParts("dark")
	if prefix == "" || suffix == "" {
		t.Fatalf("template did not render: prefix=%d suffix=%d bytes", len(prefix), len(suffix))
	}
	document := prefix + suffix
	// The assets carry `$` sequences; an expanding substitution would have
	// collapsed `$$` to `$` and inserted the matched placeholder for `$&`.
	assets := []struct{ name, body string }{
		{"exportTemplateJS", exportTemplateJS},
		{"exportMarkedJS", exportMarkedJS},
		{"exportHighlightJS", exportHighlightJS},
		{"exportTemplateCSS", exportTemplateCSS},
	}
	for _, asset := range assets {
		if asset.body == "" {
			t.Fatalf("%s is empty; the embedded asset is missing", asset.name)
		}
		// Pick the longest run of the asset that survives verbatim, and require it
		// in the document: a changed `$$` would break it.
		if marker := dollarProbe(asset.body); marker != "" && !strings.Contains(document, marker) {
			t.Fatalf("%s did not reach the document verbatim (probe %q)", asset.name, marker)
		}
	}
}

// dollarProbe returns a distinctive slice of body containing `$$`, or "".
func dollarProbe(body string) string {
	if index := strings.Index(body, "$$"); index >= 0 {
		start := max(0, index-8)
		end := min(len(body), index+10)
		return body[start:end]
	}
	return ""
}

// pi v1.10.0 ef2c4592f (export-html/template.js computeStats): the exported
// session header counts every usage /session counts, not only assistant
// replies: tool results, usage entries (cache warming), compactions and branch
// summaries. The viewer renders at view time, so the Go test pins the source.
func TestExportTemplateHeaderCountsAllUsage(t *testing.T) {
	data, err := os.ReadFile("exporthtml/template.js")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	start := strings.Index(script, "function computeStats(entryList) {")
	if start < 0 {
		t.Fatal("template has no computeStats")
	}
	end := strings.Index(script[start:], "const globalStats = computeStats(entries);")
	if end < 0 {
		t.Fatal("computeStats has no caller to bound it")
	}
	body := script[start : start+end]
	if !strings.Contains(body, "function addUsage(usage)") {
		t.Fatal("computeStats has no shared addUsage")
	}
	if n := strings.Count(body, "addUsage(msg.usage);"); n != 2 {
		t.Errorf("%d addUsage(msg.usage) calls, want the assistant reply and the tool result", n)
	}
	if n := strings.Count(body, "addUsage(entry.usage);"); n != 3 {
		t.Errorf("%d addUsage(entry.usage) calls, want usage, compaction and branch summary", n)
	}
}

// Upstream export-html/tool-renderer.ts isBlankRenderedLine uses
// stripAnsiEscapes(line).trim().length === 0 (pi v1.10.0 23b38e60d): a
// U+FEFF-only line is blank, while a U+0085-only line is not.
func TestTrimBlankRenderedLinesUsesJavaScriptTrim(t *testing.T) {
	got := trimBlankRenderedLines([]string{"\ufeff", "keep", "\u0085"})
	if len(got) != 2 || got[0] != "keep" || got[1] != "\u0085" {
		t.Fatalf("trimBlankRenderedLines = %q, want [keep \u0085]", got)
	}
}

// A session reopened from disk keeps message entries as lazy index shells; the
// export pre-renderer must hydrate them before reading their message bytes.
func TestExportPrerendersMcpToolCardsFromALoadedSession(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{SessionDir: dir, Persist: new(true)})
	manager.AppendMessage(&ai.AssistantMessage{Content: ai.ContentList{
		ai.ToolCall{ID: "call-1", Name: "mcp__docs__search", Arguments: json.RawMessage(`{"uri":"file:///tmp/x"}`)},
	}, StopReason: ai.StopToolUse})
	manager.AppendMessage(&ai.ToolResultMessage{ToolCallID: "call-1", ToolName: "mcp__docs__search",
		Content: ai.UserContentList{ai.TextContent{Text: "line one\nline two"}}})
	opened, err := coding.OpenSession(manager.GetSessionFile(), "", "")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer opened.Close()

	agentSession, err := coding.NewAgentSession(&coding.SessionConfig{
		Cwd: dir, Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
	})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	agentSession.Sessions = opened
	agentSession.AttachExtraTools([]agent.AgentTool{{
		Name: "mcp__docs__search", Label: "docs/search", Description: "search",
		Parameters: json.RawMessage(`{"type":"object"}`),
	}})
	rendered := renderToolHTMLForExport(agentSession, ActiveTheme(), dir)
	if rendered["call-1"] == nil || !strings.Contains(rendered["call-1"].CallHTML, "docs/search") {
		t.Fatalf("renderedTools = %+v, want the MCP call from the loaded session", rendered)
	}
}

// Reference: pi v1.11.0 968e93846 core/export-html/index.ts exportSessionToHtml
// passes sm.getEntries() to preRenderCustomTools, so custom tool cards on an
// abandoned branch are pre-rendered too. The port walked only GetBranch("").
func TestExportPrerendersCardsOnAbandonedBranches(t *testing.T) {
	theme := newRendererTestTheme(t)
	dir := t.TempDir()
	manager := coding.NewSessionManager(dir, &coding.SessionManagerOptions{SessionDir: dir, Persist: new(true)})
	manager.AppendMessage(&ai.AssistantMessage{Content: ai.ContentList{
		ai.ToolCall{ID: "call-abandoned", Name: "mcp__docs__search", Arguments: json.RawMessage(`{"uri":"file:///tmp/x"}`)},
	}, StopReason: ai.StopToolUse})
	manager.AppendMessage(&ai.ToolResultMessage{ToolCallID: "call-abandoned", ToolName: "mcp__docs__search",
		Content: ai.UserContentList{ai.TextContent{Text: "abandoned result"}}})
	manager.ResetLeaf()
	manager.AppendMessage(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "new branch"}})
	if branch := manager.GetBranch(""); len(branch) != 1 {
		t.Fatalf("current branch has %d entries, want only the new branch", len(branch))
	}

	agentSession, err := coding.NewAgentSession(&coding.SessionConfig{
		Cwd: dir, Model: &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic"},
		StreamFn: func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return nil
		},
	})
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	defer agentSession.Dispose()
	agentSession.Sessions = manager
	agentSession.AttachExtraTools([]agent.AgentTool{{
		Name: "mcp__docs__search", Label: "docs/search", Description: "search",
		Parameters: json.RawMessage(`{"type":"object"}`),
	}})
	rendered := renderToolHTMLForExport(agentSession, theme, dir)
	if rendered["call-abandoned"] == nil || !strings.Contains(rendered["call-abandoned"].CallHTML, "docs/search") {
		t.Fatalf("renderedTools = %+v, want the abandoned branch's MCP call", rendered)
	}
}
