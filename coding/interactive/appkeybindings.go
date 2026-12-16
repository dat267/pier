package interactive

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of src/core/keybindings.ts: the coding-agent keybinding table (the TUI
// bindings plus the app.* bindings), the platform-specific defaults, the
// legacy-name migration, the user config file, and the manager.

// UseWindowsKeybindings reports whether the Windows keybinding variants apply
// (Windows or WSL).
func UseWindowsKeybindings(goos string, env func(string) string) bool {
	return useWindowsKeybindings(goos, env, nil)
}

// useWindowsKeybindings is UseWindowsKeybindings with an injectable /proc reader.
// It shares coding.IsWSL with the clipboard path instead of testing the WSL
// variables by hand: those are only set in shells started through `wsl.exe`, so a
// terminal running as a systemd user service inside WSL has none of them and
// silently kept the plain Linux defaults (pi v1.8.0 e4ed3d610, utils/wsl.ts).
func useWindowsKeybindings(goos string, env func(string) string, readFile func(string) ([]byte, error)) bool {
	if goos == "windows" {
		return true
	}
	if goos != "linux" {
		return false
	}
	return coding.IsWSL(env, readFile)
}

// AppKeybindingNames are the app-level keybinding identifiers.
var AppKeybindingNames = []string{
	"app.interrupt", "app.clear", "app.exit", "app.suspend", "app.thinking.cycle",
	"app.thinking.save", "app.model.cycleForward", "app.model.cycleBackward", "app.model.select",
	"app.tools.expand", "app.thinking.toggle", "app.session.toggleNamedFilter", "app.editor.external",
	"app.message.copy", "app.message.followUp", "app.message.dequeue", "app.clipboard.pasteImage",
	"app.session.new", "app.session.tree", "app.session.fork", "app.session.resume",
	"app.tree.foldOrUp", "app.tree.unfoldOrDown", "app.tree.editLabel", "app.tree.toggleLabelTimestamp",
	"app.session.togglePath", "app.session.toggleSort", "app.session.rename", "app.session.delete",
	"app.session.deleteNoninvasive", "app.models.save", "app.models.enableAll", "app.models.clearAll",
	"app.models.toggleProvider", "app.models.reorderUp", "app.models.reorderDown",
	"app.tree.filter.default", "app.tree.filter.noTools", "app.tree.filter.userOnly",
	"app.tree.filter.labeledOnly", "app.tree.filter.all", "app.tree.filter.cycleForward",
	"app.tree.filter.cycleBackward",
}

// Keybindings builds the merged keybinding table for the current platform.
func Keybindings() (map[string]tui.KeybindingDefinition, []string) {
	return KeybindingsFor(runtime.GOOS, os.Getenv)
}

// KeybindingsFor builds the merged table for a platform (testable).
func KeybindingsFor(goos string, env func(string) string) (map[string]tui.KeybindingDefinition, []string) {
	definitions := map[string]tui.KeybindingDefinition{}
	order := make([]string, 0, len(tui.TUIKeybindings)+len(AppKeybindingNames))
	maps.Copy(definitions, tui.TUIKeybindings)
	order = append(order, tui.TUIKeybindingOrder()...)

	windows := UseWindowsKeybindings(goos, env)

	override := func(key string, keys []string, description string) {
		definitions[key] = tui.KeybindingDefinition{DefaultKeys: keys, Description: description}
	}

	undoKeys := []string{"ctrl+-"}
	if goos == "windows" {
		undoKeys = []string{"ctrl+z"}
	} else if windows {
		undoKeys = []string{"alt+z"}
	}
	override("tui.editor.undo", undoKeys, definitions["tui.editor.undo"].Description)

	previousPromptKeys := []string{"ctrl+shift+up", "ctrl+up"}
	if windows {
		previousPromptKeys = []string{"ctrl+up"}
	}
	override("tui.altScreen.previousPrompt", previousPromptKeys, definitions["tui.altScreen.previousPrompt"].Description)

	nextPromptKeys := []string{"ctrl+shift+down", "ctrl+down"}
	if windows {
		nextPromptKeys = []string{"ctrl+down"}
	}
	override("tui.altScreen.nextPrompt", nextPromptKeys, definitions["tui.altScreen.nextPrompt"].Description)

	searchKeys := []string{"ctrl+shift+f"}
	if windows {
		searchKeys = []string{"ctrl+f"}
	}
	override("tui.altScreen.search", searchKeys, definitions["tui.altScreen.search"].Description)

	suspendKeys := []string{"ctrl+z"}
	if goos == "windows" {
		suspendKeys = nil
	}
	cycleBackward := []string{"shift+ctrl+p"}
	if windows {
		cycleBackward = []string{"alt+p"}
	}
	foldOrUp := []string{"ctrl+left", "alt+left"}
	unfoldOrDown := []string{"ctrl+right", "alt+right"}
	if goos == "darwin" {
		foldOrUp = []string{"alt+left", "ctrl+left"}
		unfoldOrDown = []string{"alt+right", "ctrl+right"}
	}
	appDefaults := map[string]tui.KeybindingDefinition{
		"app.interrupt":                 {DefaultKeys: []string{"escape"}, Description: "Cancel or abort"},
		"app.clear":                     {DefaultKeys: []string{"ctrl+c"}, Description: "Clear editor"},
		"app.exit":                      {DefaultKeys: []string{"ctrl+d"}, Description: "Exit when editor is empty"},
		"app.suspend":                   {DefaultKeys: suspendKeys, Description: "Suspend to background"},
		"app.thinking.cycle":            {DefaultKeys: []string{"shift+tab"}, Description: "Cycle thinking level"},
		"app.thinking.save":             {DefaultKeys: []string{"ctrl+s"}, Description: "Save thinking level"},
		"app.model.cycleForward":        {DefaultKeys: []string{"ctrl+p"}, Description: "Cycle to next model"},
		"app.model.cycleBackward":       {DefaultKeys: cycleBackward, Description: "Cycle to previous model"},
		"app.model.select":              {DefaultKeys: []string{"ctrl+l"}, Description: "Open model selector"},
		"app.tools.expand":              {DefaultKeys: []string{"ctrl+o"}, Description: "Toggle tool output"},
		"app.thinking.toggle":           {DefaultKeys: []string{"ctrl+t"}, Description: "Toggle thinking blocks"},
		"app.session.toggleNamedFilter": {DefaultKeys: []string{"ctrl+n"}, Description: "Toggle named session filter"},
		"app.editor.external":           {DefaultKeys: []string{"ctrl+g"}, Description: "Open external editor"},
		"app.message.copy":              {DefaultKeys: []string{"ctrl+x"}, Description: "Copy selection or last assistant message"},
		"app.message.followUp":          {DefaultKeys: followUpKeys(windows), Description: "Queue follow-up message"},
		"app.message.dequeue":           {DefaultKeys: dequeueKeys(windows), Description: "Restore queued messages"},
		"app.clipboard.pasteImage":      {DefaultKeys: pasteImageKeys(windows), Description: "Paste files on macOS, images, or text from clipboard"},
		"app.session.new":               {DefaultKeys: nil, Description: "Start a new session"},
		"app.session.tree":              {DefaultKeys: nil, Description: "Open session tree"},
		"app.session.fork":              {DefaultKeys: nil, Description: "Fork current session"},
		"app.session.resume":            {DefaultKeys: nil, Description: "Resume a session"},
		"app.tree.foldOrUp":             {DefaultKeys: foldOrUp, Description: "Fold tree branch or move up"},
		"app.tree.unfoldOrDown":         {DefaultKeys: unfoldOrDown, Description: "Unfold tree branch or move down"},
		"app.tree.editLabel":            {DefaultKeys: []string{"shift+l"}, Description: "Edit tree label"},
		"app.tree.toggleLabelTimestamp": {DefaultKeys: []string{"shift+t"}, Description: "Toggle tree label timestamps"},
		"app.session.togglePath":        {DefaultKeys: []string{"ctrl+p"}, Description: "Toggle session path display"},
		"app.session.toggleSort":        {DefaultKeys: []string{"ctrl+s"}, Description: "Toggle session sort mode"},
		"app.session.rename":            {DefaultKeys: []string{"ctrl+r"}, Description: "Rename session"},
		"app.session.delete":            {DefaultKeys: []string{"ctrl+d"}, Description: "Delete session"},
		"app.session.deleteNoninvasive": {DefaultKeys: []string{"ctrl+backspace"}, Description: "Delete session when query is empty"},
		"app.models.save":               {DefaultKeys: []string{"ctrl+s"}, Description: "Save model selection"},
		"app.models.enableAll":          {DefaultKeys: []string{"ctrl+a"}, Description: "Enable all models"},
		"app.models.clearAll":           {DefaultKeys: []string{"ctrl+x"}, Description: "Clear all models"},
		"app.models.toggleProvider":     {DefaultKeys: []string{"ctrl+p"}, Description: "Toggle all models for provider"},
		"app.models.reorderUp":          {DefaultKeys: []string{"alt+up"}, Description: "Move model up in order"},
		"app.models.reorderDown":        {DefaultKeys: []string{"alt+down"}, Description: "Move model down in order"},
		"app.tree.filter.default":       {DefaultKeys: []string{"ctrl+d"}, Description: "Tree filter: default view"},
		"app.tree.filter.noTools":       {DefaultKeys: []string{"ctrl+t"}, Description: "Tree filter: hide tool results"},
		"app.tree.filter.userOnly":      {DefaultKeys: []string{"ctrl+u"}, Description: "Tree filter: user messages only"},
		"app.tree.filter.labeledOnly":   {DefaultKeys: []string{"ctrl+l"}, Description: "Tree filter: labeled entries only"},
		"app.tree.filter.all":           {DefaultKeys: []string{"ctrl+a"}, Description: "Tree filter: show all entries"},
		"app.tree.filter.cycleForward":  {DefaultKeys: []string{"ctrl+o"}, Description: "Tree filter: cycle forward"},
		"app.tree.filter.cycleBackward": {DefaultKeys: []string{"shift+ctrl+o"}, Description: "Tree filter: cycle backward"},
	}

	for _, name := range AppKeybindingNames {
		definitions[name] = appDefaults[name]
		order = append(order, name)
	}
	return definitions, order
}

func followUpKeys(windows bool) []string {
	if windows {
		return []string{"ctrl+q"}
	}
	return []string{"alt+enter"}
}

func dequeueKeys(windows bool) []string {
	if windows {
		return []string{"alt+q"}
	}
	return []string{"alt+up"}
}

// pasteImageKeys keeps both keys on Windows/WSL, as the reference does: its
// `app.clipboard.pasteImage` default is `["alt+v", "ctrl+v"]` there.
func pasteImageKeys(windows bool) []string {
	if windows {
		return []string{"alt+v", "ctrl+v"}
	}
	return []string{"ctrl+v"}
}

// KeybindingNameMigrations maps legacy keybinding names to their modern ids.
var KeybindingNameMigrations = map[string]string{
	"cursorUp": "tui.editor.cursorUp", "cursorDown": "tui.editor.cursorDown",
	"cursorLeft": "tui.editor.cursorLeft", "cursorRight": "tui.editor.cursorRight",
	"cursorWordLeft": "tui.editor.cursorWordLeft", "cursorWordRight": "tui.editor.cursorWordRight",
	"cursorLineStart": "tui.editor.cursorLineStart", "cursorLineEnd": "tui.editor.cursorLineEnd",
	"jumpForward": "tui.editor.jumpForward", "jumpBackward": "tui.editor.jumpBackward",
	"pageUp": "tui.editor.pageUp", "pageDown": "tui.editor.pageDown",
	"deleteCharBackward": "tui.editor.deleteCharBackward", "deleteCharForward": "tui.editor.deleteCharForward",
	"deleteWordBackward": "tui.editor.deleteWordBackward", "deleteWordForward": "tui.editor.deleteWordForward",
	"deleteToLineStart": "tui.editor.deleteToLineStart", "deleteToLineEnd": "tui.editor.deleteToLineEnd",
	"yank": "tui.editor.yank", "yankPop": "tui.editor.yankPop", "undo": "tui.editor.undo",
	"newLine": "tui.input.newLine", "submit": "tui.input.submit", "tab": "tui.input.tab",
	"copy": "tui.input.copy", "selectUp": "tui.select.up", "selectDown": "tui.select.down",
	"selectPageUp": "tui.select.pageUp", "selectPageDown": "tui.select.pageDown",
	"selectConfirm": "tui.select.confirm", "selectCancel": "tui.select.cancel",
	"interrupt": "app.interrupt", "clear": "app.clear", "exit": "app.exit", "suspend": "app.suspend",
	"cycleThinkingLevel": "app.thinking.cycle", "cycleModelForward": "app.model.cycleForward",
	"cycleModelBackward": "app.model.cycleBackward", "selectModel": "app.model.select",
	"expandTools": "app.tools.expand", "toggleThinking": "app.thinking.toggle",
	"toggleSessionNamedFilter": "app.session.toggleNamedFilter", "externalEditor": "app.editor.external",
	"followUp": "app.message.followUp", "dequeue": "app.message.dequeue", "pasteImage": "app.clipboard.pasteImage",
	"newSession": "app.session.new", "tree": "app.session.tree", "fork": "app.session.fork",
	"resume": "app.session.resume", "treeFoldOrUp": "app.tree.foldOrUp",
	"treeUnfoldOrDown": "app.tree.unfoldOrDown", "treeEditLabel": "app.tree.editLabel",
	"treeToggleLabelTimestamp": "app.tree.toggleLabelTimestamp", "toggleSessionPath": "app.session.togglePath",
	"toggleSessionSort": "app.session.toggleSort", "renameSession": "app.session.rename",
	"deleteSession": "app.session.delete", "deleteSessionNoninvasive": "app.session.deleteNoninvasive",
}

// MigrateKeybindingsConfig rewrites legacy keybinding names.
func MigrateKeybindingsConfig(rawConfig map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	config := map[string]json.RawMessage{}
	migrated := false
	for key, value := range rawConfig {
		nextKey := key
		if mapped, ok := KeybindingNameMigrations[key]; ok {
			nextKey = mapped
		}
		if nextKey != key {
			migrated = true
		}
		if key != nextKey {
			if _, exists := rawConfig[nextKey]; exists {
				migrated = true
				continue
			}
		}
		config[nextKey] = value
	}
	return OrderKeybindingsConfig(config), migrated
}

// OrderKeybindingsConfig orders the config by the keybinding table order.
func OrderKeybindingsConfig(config map[string]json.RawMessage) map[string]json.RawMessage {
	_, order := Keybindings()
	ordered := map[string]json.RawMessage{}
	for _, key := range order {
		if value, ok := config[key]; ok {
			ordered[key] = value
		}
	}
	var extras []string
	for key := range config {
		if _, ok := ordered[key]; !ok {
			extras = append(extras, key)
		}
	}
	// The reference is `.sort()` with no comparator, which compares UTF-16 code
	// units rather than bytes (D738).
	sort.Slice(extras, func(i, j int) bool { return coding.CompareUTF16(extras[i], extras[j]) < 0 })
	for _, key := range extras {
		ordered[key] = config[key]
	}
	return ordered
}

// ToKeybindingsConfig keeps only string and string-array values.
func ToKeybindingsConfig(value map[string]json.RawMessage) map[string][]string {
	config := map[string][]string{}
	for key, raw := range value {
		if key == "$schema" {
			continue
		}
		trimmed := strings.TrimSpace(string(raw))
		if strings.HasPrefix(trimmed, `"`) {
			var single string
			if err := json.Unmarshal(raw, &single); err == nil && tui.IsValidKeyID(single) {
				config[key] = []string{single}
			}
			continue
		}
		// Only a JSON array is a key list: decoding `null` into a slice succeeds
		// with a nil slice, which would resolve the action to no keys and silently
		// unbind it where the reference's KeybindingValueSchema drops the value
		// and keeps the default (core/keybindings.ts:270-276).
		if !strings.HasPrefix(trimmed, "[") {
			continue
		}
		var list []string
		if err := json.Unmarshal(raw, &list); err == nil {
			valid := true
			for _, keyID := range list {
				if !tui.IsValidKeyID(keyID) {
					valid = false
					break
				}
			}
			if valid {
				config[key] = list
			}
		}
	}
	return config
}

// rawKeybindingsConfig is the outcome of reading one keybindings.json
// (upstream RawConfigLoadResult): config is nil for a missing or unusable file,
// and loadError explains a malformed one.
type rawKeybindingsConfig struct {
	config    map[string]json.RawMessage
	loadError string
}

// loadRawKeybindingsConfig reads a keybindings.json file, keeping the reason a
// file cannot be used apart from a missing file (upstream loadRawConfig).
func loadRawKeybindingsConfig(path string) rawKeybindingsConfig {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rawKeybindingsConfig{}
		}
		return rawKeybindingsConfig{loadError: err.Error()}
	}
	content := []byte(stripBOMString(string(data)))
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(content, &parsed); err != nil {
		// V8 reports valid JSON that is not an object as "expected a JSON
		// object"; Go's type error names the Go type instead.
		if json.Valid(content) {
			return rawKeybindingsConfig{loadError: "expected a JSON object"}
		}
		return rawKeybindingsConfig{loadError: err.Error()}
	}
	if parsed == nil {
		return rawKeybindingsConfig{loadError: "expected a JSON object"}
	}
	return rawKeybindingsConfig{config: parsed}
}

// LoadRawKeybindingsConfig reads a keybindings.json file, treating a missing or
// unusable file as empty (the migration step writes nothing then).
func LoadRawKeybindingsConfig(path string) (map[string]json.RawMessage, bool) {
	raw := loadRawKeybindingsConfig(path)
	return raw.config, raw.loadError == "" && raw.config != nil
}

// AppKeybindingsManager is the coding-agent keybindings manager.
type AppKeybindingsManager struct {
	*tui.KeybindingsManager

	configPath string
	loadError  string
}

// NewAppKeybindingsManager creates a manager with the merged table.
func NewAppKeybindingsManager(userBindings map[string][]string, configPath string) *AppKeybindingsManager {
	definitions, order := Keybindings()
	return &AppKeybindingsManager{
		KeybindingsManager: tui.NewKeybindingsManagerOrdered(definitions, order, userBindings),
		configPath:         configPath,
	}
}

// CreateAppKeybindings creates the manager from the agent directory. A legacy
// keybindings.json is rewritten in place first (upstream runMigrations ->
// migrateKeybindingsConfigFile); malformed files are ignored like upstream's
// surrounding try/catch.
func CreateAppKeybindings(agentDir string) *AppKeybindingsManager {
	configPath := filepath.Join(agentDir, "keybindings.json")
	MigrateKeybindingsFile(configPath)
	bindings, loadError := loadKeybindingsFile(configPath)
	manager := NewAppKeybindingsManager(bindings, configPath)
	manager.loadError = loadError
	return manager
}

// MigrateKeybindingsFile rewrites a legacy keybindings.json to namespaced ids
// when any name changes, with the two-space-indented JSON and trailing newline
// upstream writes. It reports whether the file was rewritten.
func MigrateKeybindingsFile(path string) bool {
	raw, ok := LoadRawKeybindingsConfig(path)
	if !ok {
		return false
	}
	migrated, changed := MigrateKeybindingsConfig(raw)
	if !changed {
		return false
	}
	encoded, err := marshalOrderedKeybindings(migrated)
	if err != nil {
		return false
	}
	// Published by a rename, so a failed migration cannot truncate the user's
	// bindings (D454).
	return coding.ReplaceFileAtomically(path, encoded, 0o644) == nil
}

// marshalOrderedKeybindings renders the migrated config in table order (then
// sorted extras) with two-space indentation, matching
// JSON.stringify(config, null, 2) plus a trailing newline.
func marshalOrderedKeybindings(config map[string]json.RawMessage) ([]byte, error) {
	_, order := Keybindings()
	keys := make([]string, 0, len(config))
	for _, key := range order {
		if _, ok := config[key]; ok {
			keys = append(keys, key)
		}
	}
	var extras []string
	seen := map[string]bool{}
	for _, key := range keys {
		seen[key] = true
	}
	for key := range config {
		if !seen[key] {
			extras = append(extras, key)
		}
	}
	// The reference is `.sort()` with no comparator, which compares UTF-16 code
	// units rather than bytes (D738).
	sort.Slice(extras, func(i, j int) bool { return coding.CompareUTF16(extras[i], extras[j]) < 0 })
	keys = append(keys, extras...)

	var out strings.Builder
	out.WriteString("{")
	for index, key := range keys {
		if index > 0 {
			out.WriteString(",")
		}
		out.WriteString("\n  ")
		keyJSON, err := ai.MarshalJSON(key)
		if err != nil {
			return nil, err
		}
		out.Write(keyJSON)
		out.WriteString(": ")
		valueJSON, err := ai.MarshalJSON(config[key])
		if err != nil {
			return nil, err
		}
		indentJSON(&out, valueJSON, 1)
	}
	if len(keys) > 0 {
		out.WriteString("\n}")
	} else {
		out.WriteString("}")
	}
	out.WriteString("\n")
	return []byte(out.String()), nil
}

// indentJSON writes compact JSON with two-space indentation starting one level in,
// the shape JSON.stringify(value, null, 2) produces for a property value.
//
// It defers to json.Indent on the CANONICAL compact form rather than splicing the
// caller's text: JSON.stringify re-serializes from the parsed value, so every level is
// re-indented and a member's spacing is normalised. Splitting the source text at its
// top-level commas left a nested container on one line with its original spacing
// (`"keys":["escape","ctrl+c"]`), which JSON.stringify never emits.
func indentJSON(out *strings.Builder, raw json.RawMessage, depth int) {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 {
		out.WriteString("null")
		return
	}
	if trimmed[0] != '{' && trimmed[0] != '[' {
		out.WriteString(trimmed)
		return
	}
	// json.Indent keeps the first line unindented and prefixes the rest, so render at
	// depth 0 and shift the continuation lines by the caller's depth.
	var buffer bytes.Buffer
	if err := json.Indent(&buffer, []byte(trimmed), "", "  "); err != nil {
		out.WriteString(trimmed)
		return
	}
	prefix := strings.Repeat("  ", depth)
	for index, line := range strings.Split(buffer.String(), "\n") {
		if index > 0 {
			out.WriteString("\n")
			out.WriteString(prefix)
		}
		out.WriteString(line)
	}
}

// Reload re-reads the user config file.
func (m *AppKeybindingsManager) Reload() {
	if m.configPath == "" {
		return
	}
	bindings, loadError := loadKeybindingsFile(m.configPath)
	m.loadError = loadError
	m.SetUserBindings(bindings)
}

// GetLoadError is the warning for a keybindings file that could not be used,
// or "" when it loaded or does not exist (upstream getLoadError).
func (m *AppKeybindingsManager) GetLoadError() string {
	return m.loadError
}

// GetEffectiveConfig returns the resolved bindings, shaped like upstream's
// getResolvedBindings: a bare string for a single key, otherwise a key list.
func (m *AppKeybindingsManager) GetEffectiveConfig() map[string]any {
	return m.GetResolvedBindings()
}

func loadKeybindingsFile(path string) (map[string][]string, string) {
	raw := loadRawKeybindingsConfig(path)
	if raw.loadError != "" {
		return nil, "Invalid keybindings file " + path + ": " + raw.loadError
	}
	if raw.config == nil {
		return nil, ""
	}
	migrated, _ := MigrateKeybindingsConfig(raw.config)
	return ToKeybindingsConfig(migrated), ""
}
