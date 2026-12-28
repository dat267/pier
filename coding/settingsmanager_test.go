package coding

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/tui"
)

// Tests ported from packages/coding-agent/test/settings-manager.test.ts (and
// the escaping/migration cases from the -bug/-compaction suites).

func decodeSettingsObject(t *testing.T, encoded string) map[string]any {
	t.Helper()
	var document map[string]any
	if err := json.Unmarshal([]byte(encoded), &document); err != nil {
		t.Fatalf("decode settings JSON %q: %v", encoded, err)
	}
	return document
}

func TestSettingsReload(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	settingsPath := filepath.Join(agentDir, "settings.json")
	writeFileMkdir(t, settingsPath, `{"theme":"dark","extensions":["/before.ts"]}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	writeFileMkdir(t, settingsPath, `{"theme":"light","extensions":["/after.ts"],"defaultModel":"claude-sonnet"}`)
	manager.Reload()

	if theme := manager.GetTheme(); theme == nil || *theme != "light" {
		t.Fatalf("theme = %v", theme)
	}
	if paths := manager.GetExtensionPaths(); len(paths) != 1 || paths[0] != "/after.ts" {
		t.Fatalf("extensions = %#v", paths)
	}
	if model := manager.GetDefaultModel(); model == nil || *model != "claude-sonnet" {
		t.Fatalf("defaultModel = %v", model)
	}

	// An invalid file keeps the previous settings and reports the path.
	writeFileMkdir(t, settingsPath, "{ invalid json")
	manager.Reload()
	if theme := manager.GetTheme(); theme == nil || *theme != "light" {
		t.Fatalf("theme after invalid reload = %v", theme)
	}
	errors := manager.DrainErrors()
	if len(errors) != 1 || errors[0].Scope != SettingsScopeGlobal || errors[0].Path != settingsPath {
		t.Fatalf("errors = %+v", errors)
	}
}

// Upstream's getSteeringMode/getFollowUpMode use `||`, so an empty stored
// string resolves to the default mode rather than to an unknown queue mode.
func TestSettingsEmptyQueueModesFallBack(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"steeringMode":"","followUpMode":""}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := manager.GetSteeringMode(); got != "one-at-a-time" {
		t.Fatalf("steering = %q, want one-at-a-time", got)
	}
	if got := manager.GetFollowUpMode(); got != "one-at-a-time" {
		t.Fatalf("follow-up = %q, want one-at-a-time", got)
	}
	manager.SetSteeringMode("all")
	manager.SetFollowUpMode("all")
	if got := manager.GetSteeringMode(); got != "all" {
		t.Fatalf("steering = %q, want all", got)
	}
	if got := manager.GetFollowUpMode(); got != "all" {
		t.Fatalf("follow-up = %q, want all", got)
	}
}

func TestSettingsThemeSetting(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	settingsPath := filepath.Join(agentDir, "settings.json")
	writeFileMkdir(t, settingsPath, `{"theme":"light/dark"}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if theme := manager.GetTheme(); theme != nil {
		t.Fatalf("getTheme() = %v", theme)
	}
	if theme := manager.GetThemeSetting(); theme == nil || *theme != "light/dark" {
		t.Fatalf("getThemeSetting() = %v", theme)
	}
	manager.SetTheme("solarized-light/tokyo-night")
	if saved := readSettingsFile(t, settingsPath); saved["theme"] != "solarized-light/tokyo-night" {
		t.Fatalf("theme = %#v", saved["theme"])
	}
}

func TestSettingsErrorTracking(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	projectPath := filepath.Join(projectDir, ConfigDirName, "settings.json")
	writeFileMkdir(t, globalPath, "{ invalid global json")
	writeFileMkdir(t, projectPath, "{ invalid project json")

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	errors := manager.DrainErrors()
	if len(errors) != 2 {
		t.Fatalf("errors = %+v", errors)
	}
	if errors[0].Scope != SettingsScopeGlobal || errors[0].Path != globalPath {
		t.Fatalf("error 0 = %+v", errors[0])
	}
	if errors[1].Scope != SettingsScopeProject || errors[1].Path != projectPath {
		t.Fatalf("error 1 = %+v", errors[1])
	}
	if drained := manager.DrainErrors(); len(drained) != 0 {
		t.Fatalf("drained = %+v", drained)
	}
}

// Reference: pi v1.10.0 23b38e60d core/settings-manager.ts FileSettingsStorage
// constructor and SettingsManager.create resolve both cwd and agentDir before
// joining settings.json. The port used normalizePath, which keeps relative
// paths, so the stored paths, reported error paths and manager.Cwd stayed
// relative and could point elsewhere after a chdir.
func TestSettingsPathsResolveRelativeDirs(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	storage := NewFileSettingsStorage("project", "agent")
	wantGlobal := filepath.Join(cwd, "agent", "settings.json")
	wantProject := filepath.Join(cwd, "project", ConfigDirName, "settings.json")
	if storage.GlobalSettingsPath != wantGlobal || storage.ProjectSettingsPath != wantProject {
		t.Fatalf("storage paths = %q, %q; want %q, %q",
			storage.GlobalSettingsPath, storage.ProjectSettingsPath, wantGlobal, wantProject)
	}

	writeFileMkdir(t, wantGlobal, `{bad`)
	manager := NewSettingsManagerFromFiles("project", "agent", SettingsManagerCreateOptions{})
	if manager.Cwd() != filepath.Join(cwd, "project") {
		t.Fatalf("manager cwd = %q, want %q", manager.Cwd(), filepath.Join(cwd, "project"))
	}
	diagnostics := manager.DrainErrors()
	if len(diagnostics) != 1 || diagnostics[0].Path != wantGlobal {
		t.Fatalf("error paths = %+v, want %s", diagnostics, wantGlobal)
	}

	manager.RebindProject("other", true)
	if manager.Cwd() != filepath.Join(cwd, "other") {
		t.Fatalf("rebound cwd = %q, want %q", manager.Cwd(), filepath.Join(cwd, "other"))
	}
}

// settings-manager.ts:382 reads settings.json with JSON.parse, so a number
// outside float64 range becomes Infinity and the document survives; only the
// typed member that cannot hold it is dropped. Pier decoded the whole document
// with encoding/json, which rejects it, so one unknown key holding an
// out-of-range number discarded every real setting and reported a load error.
// D844.
func TestSettingsToleratesOutOfRangeNumbers(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	// "theme" is a real setting; "futureKey" is unknown to this version.
	writeFileMkdir(t, globalPath, `{"theme":"dark","futureKey":1e400}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if errors := manager.DrainErrors(); len(errors) != 0 {
		t.Fatalf("errors = %+v, want none (JSON.parse accepts the document)", errors)
	}
	theme := manager.GetTheme()
	if theme == nil || *theme != "dark" {
		t.Fatalf("theme = %v, want dark", theme)
	}
}

// Reference: pi v1.10.0 23b38e60d core/settings-manager.ts persistScopedSettings.
// The reference re-reads the file with JSON.parse, so futureKey: 1e400 is
// Infinity, and JSON.stringify writes it back as null while the modified theme
// saves. The port parsed the current file with encoding/json, which rejected the
// whole document and recorded a write error instead of saving the field.
func TestSettingsSaveToleratesOutOfRangeNumbers(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	writeFileMkdir(t, globalPath, `{"theme":"dark","futureKey":1e400}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	manager.SetTheme("light")
	manager.FlushPersists()
	if errors := manager.DrainErrors(); len(errors) != 0 {
		t.Fatalf("save errors = %+v, want none", errors)
	}
	saved := readSettingsFile(t, globalPath)
	if saved["theme"] != "light" {
		t.Fatalf("theme = %#v, want light", saved["theme"])
	}
	value, present := saved["futureKey"]
	if !present || value != nil {
		t.Fatalf("futureKey = %#v (present=%v), want null", value, present)
	}
}

func TestSettingsProjectTrust(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"theme":"global"}`)
	projectPath := filepath.Join(projectDir, ConfigDirName, "settings.json")
	writeFileMkdir(t, projectPath, `{"theme":"project"}`)

	untrusted := false
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{ProjectTrusted: &untrusted})
	if manager.IsProjectTrusted() {
		t.Fatal("project must be untrusted")
	}
	if theme := manager.GetTheme(); theme == nil || *theme != "global" {
		t.Fatalf("theme = %v", theme)
	}
	if project := manager.GetProjectSettings(); settingsToMap(project)["theme"] != nil {
		t.Fatalf("project settings = %#v", project)
	}

	// Trusting reloads the project scope.
	manager.SetProjectTrusted(true)
	if !manager.IsProjectTrusted() {
		t.Fatal("project must be trusted")
	}
	if theme := manager.GetTheme(); theme == nil || *theme != "project" {
		t.Fatalf("theme = %v", theme)
	}

	// Writes to an untrusted project are refused and recorded: the Go port
	// records the error where upstream throws.
	writeFileMkdir(t, projectPath, `{"packages":["npm:existing"]}`)
	untrustedManager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{ProjectTrusted: &untrusted})
	untrustedManager.SetProjectPackages([]any{"npm:new"})
	errors := untrustedManager.DrainErrors()
	if len(errors) != 1 || errors[0].Error.Error() != "Project is not trusted; refusing to write project settings" {
		t.Fatalf("errors = %+v", errors)
	}
	if saved := readSettingsFile(t, projectPath); len(saved) != 1 || saved["packages"] == nil {
		t.Fatalf("project settings file = %#v", saved)
	}
}

func TestSettingsDefaultProjectTrust(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"defaultProjectTrust":"always"}`)
	writeFileMkdir(t, filepath.Join(projectDir, ConfigDirName, "settings.json"), `{"defaultProjectTrust":"never"}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := manager.GetDefaultProjectTrust(); got != "always" {
		t.Fatalf("defaultProjectTrust = %s", got)
	}

	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"defaultProjectTrust":"sometimes"}`)
	manager = NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := manager.GetDefaultProjectTrust(); got != "ask" {
		t.Fatalf("defaultProjectTrust = %s", got)
	}
}

func TestSettingsProjectDirectoryCreation(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"theme":"dark"}`)
	projectConfigDir := filepath.Join(projectDir, ConfigDirName)
	if err := os.RemoveAll(projectConfigDir); err != nil {
		t.Fatal(err)
	}

	// D283 (amended): a read leaves a missing project config directory alone,
	// as upstream core/settings-manager.ts withLock does; only a write creates it.
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if PathExists(projectConfigDir) {
		t.Fatal("reading project settings must not create the config directory")
	}
	if theme := manager.GetTheme(); theme == nil || *theme != "dark" {
		t.Fatalf("theme = %v", theme)
	}

	// Writing does create it.
	manager.SetProjectPackages([]any{map[string]any{"source": "npm:test-pkg"}})
	if !PathExists(projectConfigDir) {
		t.Fatal("writing project settings must create the config directory")
	}
	if !PathExists(filepath.Join(projectConfigDir, "settings.json")) {
		t.Fatal("writing project settings must create the settings file")
	}
}

func TestSettingsRetryDefaultsAndOverrides(t *testing.T) {
	defaults := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{}).GetRetrySettings()
	if defaults != (RetrySettingsResult{Enabled: true, MaxRetries: 3, BaseDelayMS: 2000, MaxAgentDelayMS: 60000}) {
		t.Fatalf("defaults = %+v", defaults)
	}
	enabled := true
	maxRetries := 10.0
	baseDelay := int64(500)
	maxAgent := int64(5000)
	custom := NewInMemorySettingsManager(&Settings{Retry: &SettingsRetry{
		Enabled: &enabled, MaxRetries: &maxRetries, BaseDelayMS: &baseDelay, MaxAgentDelayMS: &maxAgent,
	}}, SettingsManagerCreateOptions{}).GetRetrySettings()
	if custom != (RetrySettingsResult{Enabled: true, MaxRetries: 10, BaseDelayMS: 500, MaxAgentDelayMS: 5000}) {
		t.Fatalf("custom = %+v", custom)
	}
}

func TestSettingsHTTPIdleTimeout(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	timeout, err := manager.GetHTTPIdleTimeoutMS()
	if err != nil || timeout != DefaultHTTPIdleTimeoutMS {
		t.Fatalf("timeout = %d err = %v", timeout, err)
	}

	// Project settings override global ones.
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"httpIdleTimeoutMs":300000}`)
	writeFileMkdir(t, filepath.Join(projectDir, ConfigDirName, "settings.json"), `{"httpIdleTimeoutMs":0}`)
	manager = NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if timeout, err := manager.GetHTTPIdleTimeoutMS(); err != nil || timeout != 0 {
		t.Fatalf("timeout = %d err = %v", timeout, err)
	}

	// Invalid values are rejected (fresh dirs: the project scope from the
	// previous case would otherwise override the global value). The reference's
	// parseTimeoutSetting names the value with String(value), so an object reads
	// as "[object Object]" and an array as its items joined by commas, not Go's
	// map/slice syntax (settings-manager.ts v1.10.0 23b38e60d).
	for _, testCase := range []struct {
		value string
		err   string
	}{
		{`-1`, "Invalid httpIdleTimeoutMs setting: -1"},
		{`"5s"`, "Invalid httpIdleTimeoutMs setting: 5s"},
		{`{}`, "Invalid httpIdleTimeoutMs setting: [object Object]"},
		{`[1,2]`, "Invalid httpIdleTimeoutMs setting: 1,2"},
		{`[]`, "Invalid httpIdleTimeoutMs setting: "},
		{`null`, "Invalid httpIdleTimeoutMs setting: null"},
		{`1e400`, "Invalid httpIdleTimeoutMs setting: Infinity"},
		{`-1e400`, "Invalid httpIdleTimeoutMs setting: -Infinity"},
	} {
		agentDir, projectDir = settingsDirs(t)
		writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"httpIdleTimeoutMs":`+testCase.value+`}`)
		manager = NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
		_, err := manager.GetHTTPIdleTimeoutMS()
		if err == nil || err.Error() != testCase.err {
			t.Errorf("httpIdleTimeoutMs %s: err = %v, want %q", testCase.value, err, testCase.err)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/settings-manager.ts:989
// getWebSocketConnectTimeoutMs returns parseTimeoutSetting(...), which throws
// `Invalid websocketConnectTimeoutMs setting: ${String(value)}` for a present
// but unparseable value, exactly like getHttpIdleTimeoutMs above. Pier's
// getter returned (0, false) for those, so the value silently vanished.
// A project-scope null or out-of-range timeout overrides a valid global one
// and stays invalid, like deepMergeSettings leaving the raw project value for
// parseTimeoutSetting. The port's sentinel must survive the merge and clone.
func TestSettingsTimeoutProjectNullShadowsGlobal(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"httpIdleTimeoutMs":5000,"websocketConnectTimeoutMs":5000}`)
	writeFileMkdir(t, filepath.Join(projectDir, ConfigDirName, "settings.json"), `{"httpIdleTimeoutMs":null,"websocketConnectTimeoutMs":1e400}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if _, err := manager.GetHTTPIdleTimeoutMS(); err == nil || err.Error() != "Invalid httpIdleTimeoutMs setting: null" {
		t.Fatalf("project null httpIdleTimeoutMs err = %v", err)
	}
	if _, _, err := manager.GetWebSocketConnectTimeoutMS(); err == nil || err.Error() != "Invalid websocketConnectTimeoutMs setting: Infinity" {
		t.Fatalf("project Infinity websocketConnectTimeoutMs err = %v", err)
	}
	// Cloning the project scope through GetProjectSettings keeps the sentinel.
	if restored := mapToSettings(settingsToMap(manager.GetProjectSettings())); restored.HTTPIdleTimeoutMS == nil {
		t.Fatal("project timeout sentinel was lost in the map round-trip")
	}
	// An in-memory manager serializes through JSON.stringify, which turns
	// Infinity into null before the reload reads it back.
	inMemory := NewInMemorySettingsManager(&Settings{HTTPIdleTimeoutMS: math.Inf(1)}, SettingsManagerCreateOptions{})
	if _, err := inMemory.GetHTTPIdleTimeoutMS(); err == nil || err.Error() != "Invalid httpIdleTimeoutMs setting: null" {
		t.Fatalf("in-memory Infinity timeout err = %v", err)
	}
}

func TestSettingsWebSocketConnectTimeoutThrowsOnInvalidValue(t *testing.T) {
	// Absent stays absent, and a valid value resolves.
	agentDir, projectDir := settingsDirs(t)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if value, ok, err := manager.GetWebSocketConnectTimeoutMS(); err != nil || ok || value != 0 {
		t.Fatalf("absent = %d, %v, %v; want 0, false, nil", value, ok, err)
	}
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"websocketConnectTimeoutMs":5000}`)
	manager = NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if value, ok, err := manager.GetWebSocketConnectTimeoutMS(); err != nil || !ok || value != 5000 {
		t.Fatalf("5000 = %d, %v, %v; want 5000, true, nil", value, ok, err)
	}
	for _, testCase := range []struct {
		value string
		err   string
	}{
		{`-1`, "Invalid websocketConnectTimeoutMs setting: -1"},
		{`"5s"`, "Invalid websocketConnectTimeoutMs setting: 5s"},
		{`{}`, "Invalid websocketConnectTimeoutMs setting: [object Object]"},
		{`[1,2]`, "Invalid websocketConnectTimeoutMs setting: 1,2"},
		{`null`, "Invalid websocketConnectTimeoutMs setting: null"},
		{`1e400`, "Invalid websocketConnectTimeoutMs setting: Infinity"},
		{`-1e400`, "Invalid websocketConnectTimeoutMs setting: -Infinity"},
	} {
		agentDir, projectDir = settingsDirs(t)
		writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"websocketConnectTimeoutMs":`+testCase.value+`}`)
		manager = NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
		if _, _, err := manager.GetWebSocketConnectTimeoutMS(); err == nil || err.Error() != testCase.err {
			t.Errorf("websocketConnectTimeoutMs %s: err = %v, want %q", testCase.value, err, testCase.err)
		}
	}
}

// TestSettingsTuiMode mirrors settings-manager.test.ts's "TUI mode" block:
// the mode defaults to fullscreen, an explicit regular mode is persisted, and
// unsupported values (including the retired uiMode key) fall back to
// fullscreen.
func TestSettingsTuiMode(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	settingsPath := filepath.Join(agentDir, "settings.json")

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := manager.GetTuiMode(); got != "fullscreen" {
		t.Fatalf("default tui mode = %q; want fullscreen", got)
	}

	manager.SetTuiMode("regular")
	if got := manager.GetTuiMode(); got != "regular" {
		t.Fatalf("regular tui mode = %q", got)
	}
	if saved := readSettingsFile(t, settingsPath); saved["tuiMode"] != "regular" {
		t.Fatalf("tuiMode = %#v", saved["tuiMode"])
	}

	writeFileMkdir(t, settingsPath, `{"tuiMode":"other"}`)
	unsupported := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := unsupported.GetTuiMode(); got != "fullscreen" {
		t.Fatalf("unsupported tui mode = %q; want fullscreen", got)
	}

	// The retired uiMode key is not read.
	writeFileMkdir(t, settingsPath, `{"uiMode":"regular"}`)
	legacy := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := legacy.GetTuiMode(); got != "fullscreen" {
		t.Fatalf("legacy uiMode tui mode = %q; want fullscreen", got)
	}
}

// TestSettingsQuietStartup covers the QuietStartup union (boolean | "header",
// settings-manager.test.ts): the mode round-trips, and writing it keeps every
// other key — an unrepresentable value used to collapse the file.
func TestSettingsQuietStartup(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	settingsPath := filepath.Join(agentDir, "settings.json")
	writeFileMkdir(t, settingsPath, `{"quietStartup":"header","defaultModel":"claude-sonnet","theme":"dark"}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := manager.GetQuietStartup(); !got.Header || got.Enabled {
		t.Fatalf("getQuietStartup = %+v", got)
	}
	manager.SetQuietStartup(QuietStartupSetting{Enabled: true})
	saved := readSettingsFile(t, settingsPath)
	if saved["quietStartup"] != true || saved["defaultModel"] != "claude-sonnet" || saved["theme"] != "dark" {
		t.Fatalf("saved = %#v", saved)
	}
	manager.SetQuietStartup(QuietStartupSetting{Header: true})
	if saved := readSettingsFile(t, settingsPath); saved["quietStartup"] != "header" {
		t.Fatalf("quietStartup = %#v", saved["quietStartup"])
	}
	// The file's key order survives the write (upstream merges into the parsed
	// object).
	text := string(readFileBytes(t, settingsPath))
	if order := topLevelKeyOrder(text); !slices.Equal(order, []string{"quietStartup", "defaultModel", "theme"}) {
		t.Fatalf("key order = %v, want quietStartup, defaultModel, theme:\n%s", order, text)
	}
}

// TestSettingsPersistKeepsValuesTheTypeCannotRepresent pins the settings
// clobber: the persist path merges into the raw file object (upstream's
// withLock), so a value the typed settings cannot parse survives a save
// instead of the file being rewritten to just the modified field.
func TestSettingsPersistKeepsValuesTheTypeCannotRepresent(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	settingsPath := filepath.Join(agentDir, "settings.json")
	writeFileMkdir(t, settingsPath, `{"outputPad":"wide","defaultModel":"claude-sonnet","tuiMode":"fullscreen"}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	manager.SetHideThinkingBlock(true)
	saved := readSettingsFile(t, settingsPath)
	for _, key := range []string{"outputPad", "defaultModel", "tuiMode"} {
		if _, ok := saved[key]; !ok {
			t.Fatalf("lost %q: %#v", key, saved)
		}
	}
	if saved["outputPad"] != "wide" {
		t.Fatalf("outputPad = %#v", saved["outputPad"])
	}
}

func TestSettingsExternalEditorAndTUISettings(t *testing.T) {
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	manager := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{})
	// settings-manager.ts:995 is process.platform === "win32" ? "notepad" : "nano".
	wantDefault := "nano"
	if runtime.GOOS == "windows" {
		wantDefault = "notepad"
	}
	if got := manager.GetExternalEditorCommand(); got != wantDefault {
		t.Fatalf("editor = %s", got)
	}
	editor := "  custom-editor  "
	configured := NewInMemorySettingsManager(&Settings{ExternalEditor: &editor}, SettingsManagerCreateOptions{})
	if got := configured.GetExternalEditorCommand(); got != "  custom-editor  " {
		t.Fatalf("editor = %q", got)
	}
	t.Setenv("VISUAL", "visual-editor")
	if got := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{}).GetExternalEditorCommand(); got != "visual-editor" {
		t.Fatalf("editor = %q", got)
	}
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "env-editor")
	if got := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{}).GetExternalEditorCommand(); got != "env-editor" {
		t.Fatalf("editor = %q", got)
	}

	// TUI mode, output padding, mermaid, and shell command prefix.
	if got := manager.GetTuiMode(); got != "fullscreen" {
		t.Fatalf("tui mode = %s", got)
	}
	manager.SetTuiMode("regular")
	if got := manager.GetTuiMode(); got != "regular" {
		t.Fatalf("tui mode = %s", got)
	}
	if got := manager.GetOutputPad(); got != 1 {
		t.Fatalf("outputPad = %d", got)
	}
	manager.SetOutputPad(0)
	if got := manager.GetOutputPad(); got != 0 {
		t.Fatalf("outputPad = %d", got)
	}
	if got := manager.GetMermaidRenderingMode(); got != "streaming" {
		t.Fatalf("mermaid = %s", got)
	}
	manager.SetMermaidRenderingMode("final")
	if got := manager.GetMermaidRenderingMode(); got != "final" {
		t.Fatalf("mermaid = %s", got)
	}
	weird := 2
	unsupported := NewInMemorySettingsManager(&Settings{OutputPad: &weird}, SettingsManagerCreateOptions{})
	if got := unsupported.GetOutputPad(); got != 1 {
		t.Fatalf("unsupported outputPad = %d", got)
	}
	sometimes := "sometimes"
	badMermaid := NewInMemorySettingsManager(&Settings{Markdown: &SettingsMarkdown{Mermaid: &sometimes}}, SettingsManagerCreateOptions{})
	if got := badMermaid.GetMermaidRenderingMode(); got != "streaming" {
		t.Fatalf("unsupported mermaid = %s", got)
	}

	prefix := "shopt -s expand_aliases"
	withPrefix := NewInMemorySettingsManager(&Settings{ShellCommandPrefix: &prefix}, SettingsManagerCreateOptions{})
	if got := withPrefix.GetShellCommandPrefix(); got == nil || *got != "shopt -s expand_aliases" {
		t.Fatalf("prefix = %v", got)
	}
	if got := manager.GetShellCommandPrefix(); got != nil {
		t.Fatalf("prefix = %v", got)
	}
}

// TestSettingsDefaultToolModifiers is upstream's "applies +name and -name to the
// default selection" case (30a1d1849).
func TestSettingsDefaultToolModifiers(t *testing.T) {
	manager := NewInMemorySettingsManager(&Settings{DefaultTools: []string{"+codemode", "-write"}}, SettingsManagerCreateOptions{})
	if got := manager.GetDefaultTools(); !slices.Equal(got, []string{"read", "bash", "edit", "codemode"}) {
		t.Fatalf("+codemode -write = %v", got)
	}
	manager = NewInMemorySettingsManager(&Settings{DefaultTools: []string{"read", "+grep", "+read"}}, SettingsManagerCreateOptions{})
	if got := manager.GetDefaultTools(); !slices.Equal(got, []string{"read", "grep"}) {
		t.Fatalf("read +grep +read = %v", got)
	}
}

// TestSettingsDefaultToolsLayerModifiers is upstream's "layers project modifiers
// on top of the global selection" case (30a1d1849).
func TestSettingsDefaultToolsLayerModifiers(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"defaultTools":["read","bash","+codemode"]}`)
	writeFileMkdir(t, filepath.Join(projectDir, ConfigDirName, "settings.json"), `{"defaultTools":["-codemode","+tool_search"]}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := manager.GetDefaultTools(); !slices.Equal(got, []string{"read", "bash", "tool_search"}) {
		t.Fatalf("layered defaultTools = %v", got)
	}
	manager.ApplyOverrides(&Settings{DefaultTools: []string{"+codemode"}})
	if got := manager.GetDefaultTools(); !slices.Equal(got, []string{"read", "bash", "tool_search", "codemode"}) {
		t.Fatalf("override defaultTools = %v", got)
	}
}

// TestSettingsDefaultToolsProjectOnlyModifiers is upstream's "applies project
// modifiers to the built-in defaults without a global setting" case (30a1d1849).
func TestSettingsDefaultToolsProjectOnlyModifiers(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(projectDir, ConfigDirName, "settings.json"), `{"defaultTools":["+codemode"]}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := manager.GetDefaultTools(); !slices.Equal(got, []string{"read", "bash", "edit", "write", "codemode"}) {
		t.Fatalf("project-only modifiers = %v", got)
	}
}

func TestSettingsDefaultToolsAndPaths(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"defaultTools":["read","bash"],"sessionDir":"/tmp/sessions","shellPath":"~"}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	tools := manager.GetDefaultTools()
	if len(tools) != 2 || tools[0] != "read" || tools[1] != "bash" {
		t.Fatalf("defaultTools = %#v", tools)
	}
	// Project settings replace the global array.
	writeFileMkdir(t, filepath.Join(projectDir, ConfigDirName, "settings.json"), `{"defaultTools":["grep"]}`)
	manager = NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if tools := manager.GetDefaultTools(); len(tools) != 1 || tools[0] != "grep" {
		t.Fatalf("defaultTools = %#v", tools)
	}
	// An explicitly empty list survives.
	if tools := NewInMemorySettingsManager(&Settings{DefaultTools: []string{}}, SettingsManagerCreateOptions{}).GetDefaultTools(); tools == nil || len(tools) != 0 {
		t.Fatalf("empty defaultTools = %#v", tools)
	}
	if tools := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{}).GetDefaultTools(); tools != nil {
		t.Fatalf("unset defaultTools = %#v", tools)
	}

	// Shell path expands a bare tilde; sessionDir expands too.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if got := manager.GetShellPath(); got == nil || *got != home {
		t.Fatalf("shellPath = %v (want %s)", got, home)
	}
	if got := manager.GetSessionDir(); got == nil || *got != "/tmp/sessions" {
		t.Fatalf("sessionDir = %v", got)
	}
	relative := "./sessions"
	if got := NewInMemorySettingsManager(&Settings{SessionDir: &relative}, SettingsManagerCreateOptions{}).GetSessionDir(); got == nil || *got != "./sessions" {
		t.Fatalf("relative sessionDir = %v", got)
	}
	if got := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{}).GetSessionDir(); got != nil {
		t.Fatalf("unset sessionDir = %v", got)
	}
}

// TestSettingsCompactionModelOverridesKeepFileOrder pins the reference's key
// ordering for the persisted map: a settings save round-trips modelOverrides
// through JSON.stringify, which keeps array-index keys first in numeric order and
// the rest in the object's own order (settings-manager.ts:641). A Go map has no
// order, so the decode records the file's order on the struct (D717).
func TestSettingsCompactionModelOverridesKeepFileOrder(t *testing.T) {
	in := `{"enabled":true,"modelOverrides":{"zeta":{},"alpha":{},"mid":{}}}`
	var compaction SettingsCompaction
	if err := compaction.UnmarshalJSON([]byte(in)); err != nil {
		t.Fatal(err)
	}
	out, err := compaction.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out), `{"enabled":true,"modelOverrides":{"zeta":{},"alpha":{},"mid":{}}}`; got != want {
		t.Fatalf("round-trip = %s\nwant          %s", got, want)
	}

	// Integer-like keys lead, ascending, whatever their file position.
	mixed := `{"modelOverrides":{"zeta":{},"10":{},"alpha":{},"9":{}}}`
	var indexed SettingsCompaction
	if err := indexed.UnmarshalJSON([]byte(mixed)); err != nil {
		t.Fatal(err)
	}
	indexedOut, err := indexed.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(indexedOut), `{"modelOverrides":{"9":{},"10":{},"zeta":{},"alpha":{}}}`; got != want {
		t.Fatalf("indexed round-trip = %s\nwant                  %s", got, want)
	}
}

// Reference: pi v1.10.0 23b38e60d core/settings-manager.ts persistScopedSettings.
// JSON.parse keeps every nested object's property order and JSON.stringify
// writes it back; a save may only replace the modified members. The port
// ordered top-level keys, one nested level and array elements, then
// alphabetised deeper objects (modelOverrides, retry.provider, package values).
func TestSettingsSavePreservesNestedKeyOrder(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	input := `{"theme":"dark","compaction":{"modelOverrides":{"zeta":{},"alpha":{}}},"retry":{"provider":{"timeoutMs":100,"maxRetries":1.5}},"packages":[{"zeta":1,"alpha":{"b":2,"a":1}}]}`
	writeFileMkdir(t, globalPath, input)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	manager.SetTheme("light")
	manager.FlushPersists()
	if errors := manager.DrainErrors(); len(errors) != 0 {
		t.Fatalf("save errors = %+v, want none", errors)
	}
	want := `{
  "theme": "light",
  "compaction": {
    "modelOverrides": {
      "zeta": {},
      "alpha": {}
    }
  },
  "retry": {
    "provider": {
      "timeoutMs": 100,
      "maxRetries": 1.5
    }
  },
  "packages": [
    {
      "zeta": 1,
      "alpha": {
        "b": 2,
        "a": 1
      }
    }
  ]
}`
	if got := string(readFileBytes(t, globalPath)); got != want {
		t.Fatalf("saved settings =\n%s\nwant =\n%s", got, want)
	}
}

func TestSettingsCompactionTokenResolution(t *testing.T) {
	manager := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{})
	reserve, err := manager.GetCompactionReserveTokens(nil)
	if err != nil || reserve != DefaultCompactionReserveTokens {
		t.Fatalf("reserve = %d err = %v", reserve, err)
	}
	// Model overrides win over ordinary settings, which win over defaults.
	ordinary := int64(4096)
	override := int64(1024)
	manager = NewInMemorySettingsManager(&Settings{Compaction: &SettingsCompaction{
		ReserveTokens:  &ordinary,
		ModelOverrides: map[string]SettingsCompactionOverride{"anthropic/claude-sonnet-4-5": {ReserveTokens: &override}},
	}}, SettingsManagerCreateOptions{})
	model := testModel("claude-sonnet-4-5", "Claude Sonnet 4.5", "anthropic", true)
	value, err := manager.GetCompactionReserveTokens(model)
	if err != nil || value != 1024 {
		t.Fatalf("override = %d err = %v", value, err)
	}
	other := testModel("gpt-4o", "GPT-4o", "openai", false)
	value, err = manager.GetCompactionReserveTokens(other)
	if err != nil || value != 4096 {
		t.Fatalf("ordinary = %d err = %v", value, err)
	}
	// Negative values are rejected.
	negative := int64(-1)
	invalid := NewInMemorySettingsManager(&Settings{Compaction: &SettingsCompaction{ReserveTokens: &negative}}, SettingsManagerCreateOptions{})
	if _, err := invalid.GetCompactionReserveTokens(nil); err == nil ||
		err.Error() != "Invalid compaction.reserveTokens setting: -1. Expected a non-negative safe integer." {
		t.Fatalf("err = %v", err)
	}
}

// settings-defaults.ts autocompleteMaxVisible is 5, and
// settings-manager.ts clamps a stored value to [3, 20] (Math.max(3, Math.min
// (20, ...))). Neither the default nor the clamp was pinned.
func TestAutocompleteMaxVisibleDefaultAndClamp(t *testing.T) {
	manager := NewInMemorySettingsManager(&Settings{}, SettingsManagerCreateOptions{})
	if got := manager.GetAutocompleteMaxVisible(); got != 5 {
		t.Fatalf("default autocomplete items = %d, want 5", got)
	}
	for _, testCase := range []struct{ set, want int }{{1, 3}, {3, 3}, {7, 7}, {20, 20}, {99, 20}} {
		manager.SetAutocompleteMaxVisible(testCase.set)
		if got := manager.GetAutocompleteMaxVisible(); got != testCase.want {
			t.Fatalf("SetAutocompleteMaxVisible(%d) reads %d, want %d", testCase.set, got, testCase.want)
		}
	}
}

func TestSettingsManagerInMemoryRoundTrip(t *testing.T) {
	manager := NewInMemorySettingsManager(&Settings{Theme: new("dark")}, SettingsManagerCreateOptions{})
	manager.SetDefaultModelAndProvider("anthropic", "claude-opus-4-8")
	manager.SetModelThinkingLevel("anthropic", "claude-opus-4-8", "high")
	if level := manager.GetModelThinkingLevel("anthropic", "claude-opus-4-8"); level == nil || *level != "high" {
		t.Fatalf("level = %v", level)
	}
	if all := manager.GetAllModelThinkingLevels(); all["anthropic/claude-opus-4-8"] != "high" {
		t.Fatalf("all = %#v", all)
	}
	manager.RemoveModelThinkingLevel("anthropic", "claude-opus-4-8")
	if level := manager.GetModelThinkingLevel("anthropic", "claude-opus-4-8"); level != nil {
		t.Fatalf("level = %v", level)
	}
	if provider := manager.GetDefaultProvider(); provider == nil || *provider != "anthropic" {
		t.Fatalf("provider = %v", provider)
	}
	// Global scope changes are visible through the merged view.
	if model := manager.GetDefaultModel(); model == nil || *model != "claude-opus-4-8" {
		t.Fatalf("model = %v", model)
	}
	// Overrides apply to the merged view only.
	override := "override"
	manager.ApplyOverrides(&Settings{Theme: &override})
	if theme := manager.GetThemeSetting(); theme == nil || *theme != "override" {
		t.Fatalf("theme = %v", theme)
	}
	if global := manager.GetGlobalSettings(); global.Theme == nil || *global.Theme != "dark" {
		t.Fatalf("global theme = %v", global.Theme)
	}
}

// An unset optional setting must be omitted, never written as null. A typed
// nil inside setAny's `any` is not `== nil`, so a nil *SettingsCompaction or a
// nil []any passed through it serialized as json `null` and the full rewrite
// re-added keys the user never set (compaction, branchSummary, retry, packages,
// terminal, images, thinkingBudgets, markdown, warnings). Upstream merges into
// the parsed file and never emits those keys.
func TestSettingsMarshalOmitsUnsetOptionals(t *testing.T) {
	encoded, err := (&Settings{}).marshalOrdered()
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != "{}" {
		t.Fatalf("empty settings = %s, want {}", encoded)
	}

	// Setting one scalar must not drag the typed-nil holders along.
	level := "high"
	encoded, err = (&Settings{DefaultThinkingLevel: &level}).marshalOrdered()
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"defaultThinkingLevel":"high"}` {
		t.Fatalf("settings = %s", encoded)
	}

	// A nested object that IS set still serializes, and its own unset fields
	// stay omitted rather than becoming nulls.
	enabled := true
	encoded, err = (&Settings{Compaction: &SettingsCompaction{Enabled: &enabled}}).marshalOrdered()
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"compaction":{"enabled":true}}` {
		t.Fatalf("settings = %s", encoded)
	}
}

// Port of the fullscreenWheelScrollLines cases in upstream
// settings-manager.test.ts (f1927c2d5): default "auto", clamped 1..100, and the
// two settings.json forms.
func TestSettingsFullscreenWheelScrollLines(t *testing.T) {
	manager := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{})
	if got := manager.GetFullscreenWheelScrollLines(); !got.Auto {
		t.Fatalf("default = %#v (want auto)", got)
	}
	manager.SetFullscreenWheelScrollLines(tui.FixedWheelScrollLines(0))
	if got := manager.GetFullscreenWheelScrollLines(); got != tui.FixedWheelScrollLines(1) {
		t.Fatalf("lower clamp = %#v", got)
	}
	manager.SetFullscreenWheelScrollLines(tui.FixedWheelScrollLines(500))
	if got := manager.GetFullscreenWheelScrollLines(); got != tui.FixedWheelScrollLines(100) {
		t.Fatalf("upper clamp = %#v", got)
	}
	manager.SetFullscreenWheelScrollLines(tui.FixedWheelScrollLines(3))
	encoded := marshalSettingsIndent(manager.globalSettings)
	if document := decodeSettingsObject(t, encoded); document["fullscreenWheelScrollLines"] != float64(3) {
		t.Fatalf("fixed encoding = %s, field = %v", encoded, document["fullscreenWheelScrollLines"])
	}
	if reloaded := mapToSettings(settingsToMap(manager.settings)); reloaded.FullscreenWheelScrollLines == nil || *reloaded.FullscreenWheelScrollLines != tui.FixedWheelScrollLines(3) {
		t.Fatalf("reload = %#v", reloaded.FullscreenWheelScrollLines)
	}
	manager.SetFullscreenWheelScrollLines(tui.AutoWheelScrollLines())
	encoded = marshalSettingsIndent(manager.globalSettings)
	if document := decodeSettingsObject(t, encoded); document["fullscreenWheelScrollLines"] != "auto" {
		t.Fatalf("auto encoding = %s, field = %v", encoded, document["fullscreenWheelScrollLines"])
	}

	settings := mapToSettings(map[string]any{"fullscreenWheelScrollLines": float64(1e308)})
	manager = NewInMemorySettingsManager(settings, SettingsManagerCreateOptions{})
	if got := manager.GetFullscreenWheelScrollLines(); got != tui.FixedWheelScrollLines(100) {
		t.Fatalf("large finite setting = %#v, want clamped 100", got)
	}
}

// pi v1.5.0 (f9a26365) packages/ai/src/utils/retry.ts retryDelayMs keeps a
// configured zero cap (`policy.maxAgentDelayMs ?? default`), so a settings file
// with `maxAgentDelayMs: 0` retries without a backoff delay. The policy the
// session builds from those settings must therefore carry the zero through
// instead of falling back to the 60 s default.
func TestSettingsRetryZeroMaxAgentDelayReachesThePolicy(t *testing.T) {
	zero := int64(0)
	manager := NewInMemorySettingsManager(&Settings{Retry: &SettingsRetry{MaxAgentDelayMS: &zero}}, SettingsManagerCreateOptions{})
	resolved := manager.GetRetrySettings()
	if resolved.MaxAgentDelayMS != 0 {
		t.Fatalf("resolved maxAgentDelayMs = %d, want 0", resolved.MaxAgentDelayMS)
	}
	policy := ai.RetryPolicy{
		Enabled: resolved.Enabled, MaxRetries: resolved.MaxRetries,
		BaseDelayMS: int(resolved.BaseDelayMS), MaxAgentDelayMS: resolved.MaxAgentDelayMS,
		MaxAgentDelayMSSet: true,
	}
	if got := ai.RetryDelayMS(policy, 1); got != 0 {
		t.Errorf("RetryDelayMS = %d, want 0", got)
	}
}

// D469: SetPackages takes []any, so a package source filter reaches the writer
// as a Go map and its keys are written sorted. pi v1.5.2 (b4afdddf)
// core/settings-manager.ts stores the caller's JavaScript object, which keeps
// insertion order. No production caller sets packages (the package manager is
// out of scope), and a faithful fix needs an order-preserving input type, so
// this pins the current shape instead of changing the public API.
func TestSettingsPackageFilterKeysAreSorted(t *testing.T) {
	dir := t.TempDir()
	cwd := filepath.Join(dir, "project")
	agentDir := filepath.Join(dir, "agent")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	trusted := true
	manager := NewSettingsManagerFromFiles(cwd, agentDir, SettingsManagerCreateOptions{ProjectTrusted: &trusted})
	manager.SetPackages([]any{map[string]any{"source": "pkg-b", "skills": []any{"s"}}})
	manager.FlushPersists()
	written := readFileBytes(t, filepath.Join(agentDir, "settings.json"))
	if !strings.Contains(string(written), "\"skills\": [") || strings.Index(string(written), "\"skills\"") > strings.Index(string(written), "\"source\"") {
		t.Fatalf("settings = %s, want the filter keys sorted", written)
	}
}

// The compaction token settings are validated against JavaScript's safe-integer
// range: pi v1.5.0 (f9a26365) core/settings-manager.ts getCompactionTokenSetting
// rejects a value with `!Number.isSafeInteger(ordinary) || ordinary < 0`.
// Number.isSafeInteger is false above 2^53-1, where a JavaScript number can no
// longer hold every integer, so the reference refuses such a setting instead of
// letting it round. The port checked only `< 0`, so a value past that range was
// accepted: 2^53+1 arrived as 2^53 from the JSON decoder and was used.
func TestCompactionTokenSettingsRejectUnsafeIntegers(t *testing.T) {
	cases := []struct {
		name    string
		content string
		model   *ai.Model
		keep    bool
		want    int64
		err     string
	}{
		{"reserveTokens", `{"compaction":{"reserveTokens":9007199254740993}}`, nil, false, 0,
			"Invalid compaction.reserveTokens setting: 9007199254740992. Expected a non-negative safe integer."},
		{"keepRecentTokens", `{"compaction":{"keepRecentTokens":9007199254740993}}`, nil, true, 0,
			"Invalid compaction.keepRecentTokens setting: 9007199254740992. Expected a non-negative safe integer."},
		{
			name:    "model override",
			content: `{"compaction":{"modelOverrides":{"anthropic/m":{"reserveTokens":9007199254740993}}}}`,
			model:   &ai.Model{Provider: "anthropic", ID: "m"},
			err:     `Invalid compaction.modelOverrides["anthropic/m"].reserveTokens setting: 9007199254740992. Expected a non-negative safe integer.`,
		},
		{
			name:    "model override at the limit",
			content: `{"compaction":{"modelOverrides":{"anthropic/m":{"reserveTokens":9007199254740991}}}}`,
			model:   &ai.Model{Provider: "anthropic", ID: "m"},
			want:    9007199254740991,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			var raw map[string]any
			if err := json.Unmarshal([]byte(testCase.content), &raw); err != nil {
				t.Fatal(err)
			}
			manager := NewInMemorySettingsManager(MigrateSettingsRaw(raw), SettingsManagerCreateOptions{})
			getter := manager.GetCompactionReserveTokens
			if testCase.keep {
				getter = manager.GetCompactionKeepRecentTokens
			}
			got, err := getter(testCase.model)
			if testCase.err == "" {
				if err != nil || got != testCase.want {
					t.Fatalf("got %d, err %v; want %d, nil", got, err, testCase.want)
				}
			} else if err == nil || err.Error() != testCase.err {
				t.Fatalf("err = %v, want %q", err, testCase.err)
			}
		})
	}
}

// Reference: pi v1.6.0 core/settings-manager.ts getDefaultTools filters the
// stored list to its string entries (`tools.filter((tool) => typeof tool ===
// "string")`) and only reports undefined when the key is absent. pier decoded
// the whole member strictly, so one non-string entry (or a member that is not
// an array at all) dropped defaultTools entirely and the caller fell back to
// every built-in tool: a malformed setting silently widened the tool set.
func TestSettingsDefaultToolsIgnoresNonStringEntries(t *testing.T) {
	for _, testCase := range []struct {
		name, stored string
		want         []string
	}{
		{"mixed", `{"defaultTools":["read",5]}`, []string{"read"}},
		{"not an array", `{"defaultTools":"read"}`, []string{}},
		{"objects", `{"defaultTools":[{"name":"read"},"bash"]}`, []string{"bash"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			agentDir, projectDir := settingsDirs(t)
			writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), testCase.stored)
			manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
			tools := manager.GetDefaultTools()
			if tools == nil {
				t.Fatalf("GetDefaultTools = nil; the malformed member must still resolve to a selection")
			}
			if !slices.Equal(tools, testCase.want) {
				t.Fatalf("GetDefaultTools = %q, want %q", tools, testCase.want)
			}
		})
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/settings-manager.ts getDefaultTools
// returns undefined only when defaultTools === undefined; JSON null is a value,
// so Array.isArray(null) is false and the getter resolves an empty selection
// rather than falling back to every built-in tool.
func TestSettingsDefaultToolsNullIsAnEmptySelection(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		global  string
		project string
		want    []string
	}{
		{"global null", `{"defaultTools":null}`, "", []string{}},
		{"project null masks global", `{"defaultTools":["read","bash"]}`, `{"defaultTools":null}`, []string{}},
		{"project list replaces global null", `{"defaultTools":null}`, `{"defaultTools":["read"]}`, []string{"read"}},
		{"absent stays unset", `{}`, "", nil},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			agentDir, projectDir := settingsDirs(t)
			writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), testCase.global)
			if testCase.project != "" {
				writeFileMkdir(t, filepath.Join(projectDir, ConfigDirName, "settings.json"), testCase.project)
			}
			manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
			got := manager.GetDefaultTools()
			if (got == nil) != (testCase.want == nil) || !slices.Equal(got, testCase.want) {
				t.Fatalf("GetDefaultTools = %#v, want %#v", got, testCase.want)
			}
		})
	}
}

// Reference: pi v1.11.0 core/settings-manager.ts deepMergeSettings; D277.
// A mistyped nested project member gets its typed default and masks the
// inherited global value, just like a mistyped top-level member.
func TestSettingsNestedMistypedMembersMaskGlobal(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"),
		`{"compaction":{"enabled":false,"modelOverrides":{"p/m":{"reserveTokens":111}}},"retry":{"maxRetries":5},"terminal":{"showImages":false},"modelThinkingLevels":{"anthropic/m":"high"}}`)
	writeFileMkdir(t, filepath.Join(projectDir, ConfigDirName, "settings.json"),
		`{"compaction":{"enabled":"yes","modelOverrides":"bad"},"retry":{"maxRetries":"fast"},"terminal":{"showImages":"yes"},"modelThinkingLevels":{"anthropic/m":5,"other/x":"low"}}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if !manager.GetCompactionEnabled() {
		t.Error("GetCompactionEnabled = false, want default true after a mistyped project member")
	}
	if got := manager.GetRetryMaxRetriesRaw(); got != 3 {
		t.Errorf("GetRetryMaxRetriesRaw = %v, want default 3 after a mistyped project member", got)
	}
	if got, err := manager.GetCompactionReserveTokens(&ai.Model{Provider: "p", ID: "m"}); err != nil || got != DefaultCompactionReserveTokens {
		t.Errorf("GetCompactionReserveTokens = %d, %v; want default %d after a mistyped project modelOverrides", got, err, DefaultCompactionReserveTokens)
	}
	if !manager.GetShowImages() {
		t.Error("GetShowImages = false, want default true after a mistyped project member")
	}
	if got := manager.GetModelThinkingLevel("anthropic", "m"); got != nil {
		t.Errorf("GetModelThinkingLevel(anthropic/m) = %q, want nil after a mistyped project entry", *got)
	}
	if got := manager.GetModelThinkingLevel("other", "x"); got == nil || *got != "low" {
		t.Errorf("GetModelThinkingLevel(other/x) = %v, want low", got)
	}
}

// Reference: pi v1.6.0 core/settings-manager.ts stores these numeric settings as
// JavaScript Numbers and consumes them as counts: getImageWidthCells floors on
// read (Math.max(1, Math.floor(width))), and an editor padding or autocomplete
// limit reaches String.repeat or a slice bound, which truncate the same way. A
// stored 2.7 is therefore 2 usable spaces and 5.9 is 5 visible cells. pier
// decoded the members into Go ints, which rejects every non-integral number, so
// the whole member was discarded as unrepresentable and the getter returned its
// default instead: the setting silently had no effect.
func TestSettingsNumericSettingsFloorLikeJavaScript(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"),
		`{"terminal":{"imageWidthCells":5.9},"editorPaddingX":2.7,"autocompleteMaxVisible":7.5}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := manager.GetImageWidthCells(); got != 5 {
		t.Fatalf("GetImageWidthCells = %d, want 5", got)
	}
	if got := manager.GetEditorPaddingX(); got != 2 {
		t.Fatalf("GetEditorPaddingX = %d, want 2", got)
	}
	if got := manager.GetAutocompleteMaxVisible(); got != 7 {
		t.Fatalf("GetAutocompleteMaxVisible = %d, want 7", got)
	}
}

// TestCompactionTokenCountAcceptsJSONNumbers covers what a token-count member
// may be. The reference parses the setting as a JSON number, so `1e6` is
// 1000000, and validates it with Number.isSafeInteger in
// getCompactionTokenSetting: a fraction, an out-of-range number or an unsafe
// integer is reported with its String(value) form. Decoding straight into int64
// dropped `1e6` entirely, so the getter fell back to the default and the user's
// compaction reserve silently became 16384.
func TestCompactionTokenCountAcceptsJSONNumbers(t *testing.T) {
	for _, testCase := range []struct {
		member string
		value  int64
		err    string
	}{
		{"1000", 1000, ""},
		{"1e6", 1000000, ""},
		{"1000.9", 0, "Invalid compaction.reserveTokens setting: 1000.9. Expected a non-negative safe integer."},
		{"1e19", 0, "Invalid compaction.reserveTokens setting: 10000000000000000000. Expected a non-negative safe integer."},
		{"9007199254740993", 0, "Invalid compaction.reserveTokens setting: 9007199254740992. Expected a non-negative safe integer."},
		{"null", 0, "Invalid compaction.reserveTokens setting: null. Expected a non-negative safe integer."},
		{"\"8192\"", 0, "Invalid compaction.reserveTokens setting: 8192. Expected a non-negative safe integer."},
		{"true", 0, "Invalid compaction.reserveTokens setting: true. Expected a non-negative safe integer."},
		{"[1,2]", 0, "Invalid compaction.reserveTokens setting: 1,2. Expected a non-negative safe integer."},
		{"{}", 0, "Invalid compaction.reserveTokens setting: [object Object]. Expected a non-negative safe integer."},
	} {
		var settings Settings
		decodeSettingsTolerantWithRejects([]byte(`{"compaction":{"reserveTokens":`+testCase.member+`}}`), &settings)
		manager := NewInMemorySettingsManager(&settings, SettingsManagerCreateOptions{})
		value, err := manager.GetCompactionReserveTokens(nil)
		if testCase.err == "" {
			if err != nil || value != testCase.value {
				t.Errorf("reserveTokens %s: value = %d, err = %v, want %d", testCase.member, value, err, testCase.value)
			}
			continue
		}
		if err == nil || err.Error() != testCase.err {
			t.Errorf("reserveTokens %s: err = %v, want %q", testCase.member, err, testCase.err)
		}
	}
}

// Reference: pi v1.11.0 968e93846 core/settings-manager.ts loadFromStorage uses
// JSON.parse, so an out-of-range compaction number is Infinity and
// getCompactionTokenSetting reports String(value) ("Infinity" / "-Infinity")
// for the ordinary fields, non-object entries and their fields. The port's
// tolerance pass stripped non-finite numbers before decoding, so the member
// disappeared and the getter silently returned the default instead.
func TestCompactionTokenCountReportsOutOfRangeNumbersAsInfinity(t *testing.T) {
	model := &ai.Model{Provider: "p", ID: "m"}
	for _, testCase := range []struct {
		name    string
		content string
		err     string
	}{
		{
			name:    "reserveTokens",
			content: `{"compaction":{"reserveTokens":1e400}}`,
			err:     `Invalid compaction.reserveTokens setting: Infinity. Expected a non-negative safe integer.`,
		},
		{
			name:    "negative reserveTokens",
			content: `{"compaction":{"reserveTokens":-1e400}}`,
			err:     `Invalid compaction.reserveTokens setting: -Infinity. Expected a non-negative safe integer.`,
		},
		{
			name:    "keepRecentTokens",
			content: `{"compaction":{"keepRecentTokens":1e400}}`,
			err:     `Invalid compaction.keepRecentTokens setting: Infinity. Expected a non-negative safe integer.`,
		},
		{
			name:    "override entry",
			content: `{"compaction":{"modelOverrides":{"p/m":1e400}}}`,
			err:     `Invalid compaction.modelOverrides["p/m"] setting: Infinity. Expected an object.`,
		},
		{
			name:    "override reserveTokens",
			content: `{"compaction":{"modelOverrides":{"p/m":{"reserveTokens":1e400}}}}`,
			err:     `Invalid compaction.modelOverrides["p/m"].reserveTokens setting: Infinity. Expected a non-negative safe integer.`,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			agentDir, projectDir := settingsDirs(t)
			writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), testCase.content)
			manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
			_, err := manager.GetCompactionSettings(model)
			if err == nil || err.Error() != testCase.err {
				t.Fatalf("GetCompactionSettings error = %v, want %q", err, testCase.err)
			}
		})
	}
}

// TestCompactionModelOverrideReportsItsInvalidValue covers the per-model form.
// The reference's getCompactionTokenSetting throws for every member that is not
// a safe integer, naming it with String(value) (settings-manager.ts v1.10.0
// 23b38e60d). The port treated an unusable override number as null, so the error
// named "null" instead of the value, and dropped a non-number member and a
// non-object entry entirely, so those settings silently fell back to the
// default instead of being reported.
func TestCompactionModelOverrideReportsItsInvalidValue(t *testing.T) {
	model := &ai.Model{Provider: "p", ID: "m"}
	for _, testCase := range []struct {
		compaction string
		err        string
		keepRecent bool
	}{
		{`{"reserveTokens":1000.9}`, `Invalid compaction.modelOverrides["p/m"].reserveTokens setting: 1000.9. Expected a non-negative safe integer.`, false},
		{`{"keepRecentTokens":"5"}`, `Invalid compaction.modelOverrides["p/m"].keepRecentTokens setting: 5. Expected a non-negative safe integer.`, true},
		{`{"reserveTokens":null}`, `Invalid compaction.modelOverrides["p/m"].reserveTokens setting: null. Expected a non-negative safe integer.`, false},
	} {
		var settings Settings
		decodeSettingsTolerantWithRejects([]byte(`{"compaction":{"modelOverrides":{"p/m":`+testCase.compaction+`}}}`), &settings)
		manager := NewInMemorySettingsManager(&settings, SettingsManagerCreateOptions{})
		getter := manager.GetCompactionReserveTokens
		if testCase.keepRecent {
			getter = manager.GetCompactionKeepRecentTokens
		}
		_, err := getter(model)
		if err == nil || err.Error() != testCase.err {
			t.Errorf("compaction %s: err = %v, want %q", testCase.compaction, err, testCase.err)
		}
	}
	for _, testCase := range []struct {
		entry string
		err   string
	}{
		{`5`, `Invalid compaction.modelOverrides["p/m"] setting: 5. Expected an object.`},
		{`"x"`, `Invalid compaction.modelOverrides["p/m"] setting: x. Expected an object.`},
		{`[]`, `Invalid compaction.modelOverrides["p/m"] setting: . Expected an object.`},
	} {
		var settings Settings
		decodeSettingsTolerantWithRejects([]byte(`{"compaction":{"modelOverrides":{"p/m":`+testCase.entry+`}}}`), &settings)
		manager := NewInMemorySettingsManager(&settings, SettingsManagerCreateOptions{})
		_, err := manager.GetCompactionReserveTokens(model)
		if err == nil || err.Error() != testCase.err {
			t.Errorf("entry %s: err = %v, want %q", testCase.entry, err, testCase.err)
		}
	}
}

// TestSettingsRetryKeepsAFractionalMaxRetries covers the field's type. The
// reference's schema is `Type.Number()`, not an integer type, and
// `agent-session.ts` compares the attempt count against the stored number
// directly, so `{"retry":{"maxRetries":2.7}}` allows attempt 2 where a truncated
// `2` refuses it. Decoding into an int silently made the port retry once fewer.
func TestSettingsRetryKeepsAFractionalMaxRetries(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "settings.json"),
		[]byte(`{"retry":{"enabled":true,"maxRetries":2.7}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if raw := manager.GetRetryMaxRetriesRaw(); raw != 2.7 {
		t.Fatalf("GetRetryMaxRetriesRaw = %v, want 2.7", raw)
	}
	// The resolved count truncates for display and event payloads.
	if resolved := manager.GetRetrySettings().MaxRetries; resolved != 2 {
		t.Fatalf("GetRetrySettings().MaxRetries = %d, want 2", resolved)
	}
	// The raw value is what the retry decision compares: agent_session_retry.go
	// builds ai.RetryPolicy.MaxRetriesRaw from it. The decision over a fractional
	// budget is pinned in ai/assistant_retry_test.go, so this test stops at the
	// value the decode keeps.
}

// The backgrounding threshold defaults to one minute, can be turned off, and
// ignores a value it does not understand rather than silently disabling itself.
func TestBackgroundToolCallThresholdSetting(t *testing.T) {
	settings := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{})
	if got := settings.GetBackgroundToolCallThreshold(); got != DefaultBackgroundToolCallThreshold {
		t.Fatalf("default = %v, want %v", got, DefaultBackgroundToolCallThreshold)
	}
	// Backgrounding is opt-in like the other pier-only features (D496).
	if DefaultBackgroundToolCallThreshold != 0 {
		t.Fatalf("the default is %v, want off", DefaultBackgroundToolCallThreshold)
	}
	if DefaultBackgroundToolCallChoice != "off" {
		t.Fatalf("the default choice is %q, want off", DefaultBackgroundToolCallChoice)
	}
	// The default must also be one of the row's choices, or Enter on the row
	// cycles from index -1 and jumps to "off" instead of the next duration.
	if got := ParseBackgroundToolCallThreshold(DefaultBackgroundToolCallChoice); got != DefaultBackgroundToolCallThreshold {
		t.Fatalf("the default choice %q parses to %v, want %v",
			DefaultBackgroundToolCallChoice, got, DefaultBackgroundToolCallThreshold)
	}
	if !settings.SetBackgroundToolCallThreshold("off") {
		t.Fatal("off was refused")
	}
	if got := settings.GetBackgroundToolCallThreshold(); got != 0 {
		t.Fatalf("off = %v, want zero", got)
	}
	if !settings.SetBackgroundToolCallThreshold("5m") {
		t.Fatal("5m was refused")
	}
	if got := settings.GetBackgroundToolCallThreshold(); got != 5*time.Minute {
		t.Fatalf("5m = %v", got)
	}
	// A value outside the offered choices is refused, so a typo cannot disable it.
	if settings.SetBackgroundToolCallThreshold("banana") {
		t.Fatal("an unknown value was accepted")
	}
	if got := settings.GetBackgroundToolCallThreshold(); got != 5*time.Minute {
		t.Fatalf("a refused value changed the threshold to %v", got)
	}
	// A stored value this build cannot read falls back to the default, not to off.
	if got := ParseBackgroundToolCallThreshold("banana"); got != DefaultBackgroundToolCallThreshold {
		t.Fatalf("an unreadable stored value = %v, want the default", got)
	}
	if got := ParseBackgroundToolCallThreshold(""); got != 0 {
		t.Fatalf("an empty value = %v, want off", got)
	}
}

// The threshold survives a reload, so a choice made once is honoured by the next
// session rather than resetting to the default.
func TestBackgroundToolCallThresholdPersists(t *testing.T) {
	projectDir, agentDir := t.TempDir(), t.TempDir()
	first := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if !first.SetBackgroundToolCallThreshold("10m") {
		t.Fatal("10m was refused")
	}
	first.FlushPersists()
	reloaded := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if got := reloaded.GetBackgroundToolCallThreshold(); got != 10*time.Minute {
		t.Fatalf("after reload = %v, want 10m", got)
	}
	// A stored off survives too, rather than reading as unset.
	if !reloaded.SetBackgroundToolCallThreshold("off") {
		t.Fatal("off was refused")
	}
	reloaded.FlushPersists()
	if got := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{}).
		GetBackgroundToolCallThreshold(); got != 0 {
		t.Fatalf("after reloading off = %v, want zero", got)
	}
}

// Reference: pi v1.6.0 (faac5858) core/settings-manager.ts declares
// editorPaddingX, imageWidthCells and autocompleteMaxVisible as Type.Number and
// only floors them in the SETTERS (Math.floor in setEditorPaddingX,
// setImageWidthCells, setAutocompleteMaxVisible). A hand-edited settings.json may
// therefore hold 2.7, and the getter returns it untouched.
//
// Pier stores them in Go ints, which reject a fraction outright: a strict decode
// fails and the member is DROPPED, so the default replaces the user's value.
// floorSettingsNumber keeps the setting instead, flooring it the way the
// reference's own setters ultimately do.
func TestToleratedNumberMembersFloorInsteadOfReject(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		check func(*SettingsManager) int
		want  int
	}{
		{`{"editorPaddingX":2.7}`, func(m *SettingsManager) int { return m.GetEditorPaddingX() }, 2},
		{`{"terminal":{"imageWidthCells":60.7}}`, func(m *SettingsManager) int { return m.GetImageWidthCells() }, 60},
		{`{"autocompleteMaxVisible":20.9}`, func(m *SettingsManager) int { return m.GetAutocompleteMaxVisible() }, 20},
	} {
		var settings Settings
		if rejected := decodeSettingsTolerantWithRejects([]byte(tc.raw), &settings); len(rejected) != 0 {
			t.Fatalf("%s: rejected %v; want the member kept", tc.raw, rejected)
		}
		manager := NewInMemorySettingsManager(&settings, SettingsManagerCreateOptions{})
		if got := tc.check(manager); got != tc.want {
			t.Errorf("%s = %d, want %d (floored, not dropped to the default)", tc.raw, got, tc.want)
		}
	}
	// A member that is NOT in the tolerant list still rejects a fraction, so the
	// tolerance stays a deliberate list rather than a blanket rule. A nested
	// member reports through its getter rather than the top-level rejects.
	var settings Settings
	decodeSettingsTolerantWithRejects([]byte(`{"compaction":{"reserveTokens":1000.9}}`), &settings)
	manager := NewInMemorySettingsManager(&settings, SettingsManagerCreateOptions{})
	if _, err := manager.GetCompactionReserveTokens(nil); err == nil {
		t.Fatal("a fractional reserveTokens was accepted; it must reject")
	}
}

// A stored number too large for the int field must not wrap. The reference
// (pi v1.7.0, fb0fe823, core/settings-manager.ts) keeps editorPaddingX as a
// JavaScript Number, so `9223372036854775807` arrives as the double
// 9223372036854776000 and is reported as such. EditorPaddingX is a plain Go int,
// so when the strict decode cannot hold the value the floor path runs;
// float64(math.MaxInt64) rounds UP to 2^63, so the `> MaxInt64` guard let 2^63
// through and int64(2^63) wrapped to MinInt64: a hand-edited
// `"editorPaddingX": 9223372036854775807` stored -9223372036854775808 instead of
// being refused the way `1e19` already was. The other two members of D546's list
// are *int fields, so the strict decoder accepts any int64 and only the genuine
// 2^63 value reaches the floor path there.
func TestToleratedNumberMembersRefuseAValueOutsideTheIntRange(t *testing.T) {
	// EditorPaddingX is a plain int, so the strict decode accepts any int64 and
	// the floor path only sees a fractional value or one past the range: these
	// three stored MinInt64 before the fix.
	for _, testCase := range []struct {
		raw      string
		want     *int
		rejected bool
	}{
		{`{"editorPaddingX": 9223372036854775807}`, new(int(9223372036854775807)), false},
		{`{"editorPaddingX": 9223372036854775808}`, nil, true},
		{`{"editorPaddingX": 9223372036854775296}`, new(int(9223372036854775296)), false},
	} {
		var settings Settings
		rejected := decodeSettingsTolerantWithRejects([]byte(testCase.raw), &settings)
		if testCase.want == nil {
			if settings.EditorPaddingX != nil || !slices.Contains(rejected, "/editorPaddingX") {
				t.Errorf("%s: stored %v, rejected %v; a value past MaxInt64 must be refused", testCase.raw, settings.EditorPaddingX, rejected)
			}
			continue
		}
		if settings.EditorPaddingX == nil || *settings.EditorPaddingX != *testCase.want || len(rejected) != 0 {
			t.Errorf("%s: stored %v, rejected %v; want %d and no rejection", testCase.raw, settings.EditorPaddingX, rejected, *testCase.want)
		}
	}
	// The largest float64 below 2^63 is still a valid int64 and stays.
	var exact Settings
	if rejected := decodeSettingsTolerantWithRejects([]byte(`{"editorPaddingX": 9223372036854774784}`), &exact); len(rejected) != 0 {
		t.Fatalf("2^63-1024 rejected: %v", rejected)
	}
	if exact.EditorPaddingX == nil || *exact.EditorPaddingX != 9223372036854774784 {
		t.Fatalf("2^63-1024 stored as %v", exact.EditorPaddingX)
	}

	// The boundary values an int can hold must still floor, so the fix cannot be
	// "reject everything large".
	var settings Settings
	if rejected := decodeSettingsTolerantWithRejects([]byte(`{"editorPaddingX": 3.9}`), &settings); len(rejected) != 0 {
		t.Fatalf("3.9 rejected: %v", rejected)
	}
	if settings.EditorPaddingX == nil || *settings.EditorPaddingX != 3 {
		t.Fatalf("3.9 stored as %v, want 3", settings.EditorPaddingX)
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/settings-manager.ts
// getProviderRetrySettings returns retry.provider.maxRetries as stored, a
// JavaScript Number (settings-schema.ts types it Type.Number). The port
// decoded it into an int and truncated 2.7 to 2, losing the extra attempt the
// provider retry loop grants for a fractional budget.
func TestProviderRetrySettingsKeepFractionalMaxRetries(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"retry":{"provider":{"maxRetries":2.7}}}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	resolved := manager.GetProviderRetrySettings()
	value := 0.0
	if resolved.MaxRetries != nil {
		value = float64(*resolved.MaxRetries)
	}
	if resolved.MaxRetries == nil || value != 2.7 {
		t.Fatalf("provider maxRetries = %v, want 2.7", value)
	}
}

// D496: a /features toggle writes the scope that owns it. A workspace with a
// settings file keeps its feature switches there, and the toggle adds a key the
// file does not have yet; a workspace with no settings file falls back to the
// global file, which its other projects share. Writing the global file while a
// workspace file sets the key would leave the toggle shadowed by the merge.
func TestFeatureTogglesWriteTheWorkspaceFileWhenItExists(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	projectPath := filepath.Join(projectDir, ConfigDirName, "settings.json")

	// The workspace file sets one of the three, so the toggles must reach it and add
	// the missing keys rather than being shadowed by it.
	writeFileMkdir(t, projectPath, `{"goalFeature":false}`)
	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	if manager.GetGoalFeatureEnabled() {
		t.Fatal("the workspace value did not win the read")
	}
	manager.SetGoalFeatureEnabled(true)
	manager.SetLoopFeatureEnabled(true)
	if !manager.SetBackgroundToolCallThreshold("1m") {
		t.Fatal("threshold rejected")
	}

	// The effective values change, which is what the toggle promises.
	if !manager.GetGoalFeatureEnabled() || !manager.GetLoopFeatureEnabled() {
		t.Fatal("toggling on did not change the effective value")
	}
	if got := manager.GetBackgroundToolCallThreshold(); got != time.Minute {
		t.Fatalf("threshold = %v", got)
	}
	project := readSettingsFile(t, projectPath)
	if project["goalFeature"] != true || project["loopFeature"] != true || project["backgroundToolCalls"] != "1m" {
		t.Fatalf("workspace settings = %#v", project)
	}
	if _, err := os.Stat(globalPath); err == nil {
		t.Fatalf("a workspace file was shadowed by a global write: %s", globalPath)
	}

	// With no workspace file the toggle belongs to the global file, and no workspace
	// file is created for it.
	if err := os.Remove(projectPath); err != nil {
		t.Fatal(err)
	}
	elsewhere := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	elsewhere.SetLoopFeatureEnabled(true)
	if got := readSettingsFile(t, globalPath)["loopFeature"]; got != true {
		t.Fatalf("global loopFeature = %#v", got)
	}
	if _, err := os.Stat(projectPath); err == nil {
		t.Fatal("a toggle created a workspace settings file")
	}
}

// A workspace file that is not trusted is ignored by the reader, so the toggle
// must not write into it either: the global file is what counts.
func TestFeatureToggleSkipsAnUntrustedWorkspaceFile(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	projectPath := filepath.Join(projectDir, ConfigDirName, "settings.json")
	writeFileMkdir(t, projectPath, `{"goalFeature":false}`)
	untrusted := false

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{ProjectTrusted: &untrusted})
	manager.SetGoalFeatureEnabled(true)

	if !manager.GetGoalFeatureEnabled() {
		t.Fatal("an untrusted workspace's override suppressed the toggle")
	}
	if got := readSettingsFile(t, filepath.Join(agentDir, "settings.json"))["goalFeature"]; got != true {
		t.Fatalf("global goalFeature = %#v", got)
	}
	if got := readSettingsFile(t, projectPath)["goalFeature"]; got != false {
		t.Fatalf("the untrusted workspace file was written: %#v", got)
	}
}

// D496: a /settings row writes the file that owns the setting, exactly as a
// /features toggle does. Before this, a workspace value shadowed every row: the
// row flipped on screen, the global file was rewritten, and the effective value
// did not move.
func TestSettingsRowsWriteTheWorkspaceFileWhenItExists(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	projectPath := filepath.Join(projectDir, ConfigDirName, "settings.json")
	writeFileMkdir(t, projectPath, `{"terminal":{"showImages":true},"theme":"dark"}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	manager.SetShowImages(false)
	manager.SetTheme("light")
	manager.SetHideThinkingBlock(true)

	if manager.GetShowImages() {
		t.Fatal("the workspace value shadowed the row: showImages did not change")
	}
	if theme := manager.GetTheme(); theme == nil || *theme != "light" {
		t.Fatalf("theme = %v", theme)
	}
	project := readSettingsFile(t, projectPath)
	terminal, ok := project["terminal"].(map[string]any)
	if !ok {
		t.Fatalf("workspace terminal = %#v, want an object", project["terminal"])
	}
	if terminal["showImages"] != false {
		t.Fatalf("workspace terminal = %#v", project["terminal"])
	}
	if project["theme"] != "light" || project["hideThinkingBlock"] != true {
		t.Fatalf("workspace settings = %#v", project)
	}
	if _, err := os.Stat(globalPath); err == nil {
		t.Fatalf("a workspace-owned row was written globally: %s", globalPath)
	}

	// Only the changed nested key is written, so a workspace object keeps its other
	// keys instead of gaining the global ones.
	writeFileMkdir(t, projectPath, `{}`)
	fresh := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	fresh.SetImageWidthCells(50)
	terminalValue := readSettingsFile(t, projectPath)["terminal"]
	terminal, ok = terminalValue.(map[string]any)
	if !ok {
		t.Fatalf("workspace terminal = %#v, want an object", terminalValue)
	}
	if len(terminal) != 1 || terminal["imageWidthCells"] != float64(50) {
		t.Fatalf("workspace terminal = %#v, want only the toggled key", terminal)
	}
}

// Settings that describe the machine, the user or a privacy choice never move into
// a workspace file, even when one exists: a repository must not be able to set the
// shell it runs, the model it defaults to, or what telemetry this user sends.
func TestMachineAndIdentitySettingsStayGlobal(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	projectPath := filepath.Join(projectDir, ConfigDirName, "settings.json")
	writeFileMkdir(t, projectPath, `{}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	shell := "/bin/zsh"
	manager.SetShellPath(&shell)
	manager.SetDefaultModel("a-model")
	manager.SetEnableAnalytics(true)

	project := readSettingsFile(t, projectPath)
	for _, field := range []string{"shellPath", "defaultModel", "enableAnalytics"} {
		if project[field] != nil {
			t.Fatalf("the workspace file gained %q: %#v", field, project)
		}
	}
	global := readSettingsFile(t, globalPath)
	if global["shellPath"] != shell || global["defaultModel"] != "a-model" {
		t.Fatalf("global settings = %#v", global)
	}
}

// Cache warming is global-only because it costs money: pi v1.10.0 (23b38e60d)
// core/settings-manager.ts setCacheWarmingMode writes globalSettings and
// getCacheWarmingMode reads globalSettings. Routing the setter to an existing
// workspace file left the value shadowed from the getter that consumes it.
func TestCacheWarmingModeSetterStaysGlobalWithWorkspaceFile(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	projectPath := filepath.Join(projectDir, ConfigDirName, "settings.json")
	writeFileMkdir(t, projectPath, `{}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	manager.SetCacheWarmingMode(CacheWarmingStreaming)
	if got := manager.GetCacheWarmingMode(); got != CacheWarmingStreaming {
		t.Fatalf("cache warming = %q, want %q", got, CacheWarmingStreaming)
	}
	if project := readSettingsFile(t, projectPath); project["cacheWarming"] != nil {
		t.Fatalf("the workspace file gained a global-only setting: %#v", project)
	}
	if global := readSettingsFile(t, globalPath); global["cacheWarming"] != CacheWarmingStreaming {
		t.Fatalf("global cacheWarming = %#v", global["cacheWarming"])
	}
}

// pi v1.6.1 settings-manager.ts migrates showCacheMissNotices into notices.*
// (keys already set in notices win), drops the legacy key, and setNotice writes
// only the key it changes.
func TestSettingsNoticesMigrationAndSetNotice(t *testing.T) {
	agentDir, projectDir := settingsDirs(t)
	globalPath := filepath.Join(agentDir, "settings.json")
	writeFileMkdir(t, globalPath, `{"showCacheMissNotices":true,"notices":{"cacheWarming":false}}`)

	manager := NewSettingsManagerFromFiles(projectDir, agentDir, SettingsManagerCreateOptions{})
	want := NoticeSettings{CacheMisses: true, CompactionCosts: true, ReasoningDrops: true}
	if got := manager.GetNotices(); got != want {
		t.Fatalf("GetNotices = %+v, want %+v", got, want)
	}

	manager.SetNotice("reasoningDrops", false)
	global := readSettingsFile(t, globalPath)
	if _, legacy := global["showCacheMissNotices"]; legacy {
		t.Fatalf("legacy key survived a save: %#v", global)
	}
	notices, ok := global["notices"].(map[string]any)
	if !ok {
		t.Fatalf("notices = %#v, want an object", global["notices"])
	}
	if notices["reasoningDrops"] != false || notices["cacheMisses"] != true {
		t.Fatalf("notices = %#v", notices)
	}

	// An unknown key is ignored, and a fresh manager defaults every notice off.
	manager.SetNotice("nope", true)
	fresh := NewSettingsManagerFromFiles(t.TempDir(), t.TempDir(), SettingsManagerCreateOptions{})
	if got := fresh.GetNotices(); got != (NoticeSettings{}) {
		t.Fatalf("default notices = %+v", got)
	}
}

// Reference: pi v1.7.0 (fb0fe823), core/settings-manager.ts getOutputPad is
// `this.settings.outputPad === 0 ? 0 : SETTINGS_DEFAULTS.outputPad`. D694: an
// exact `=== 0` test, so a stored fraction such as 0.4 or -0.5 is not zero and
// the reference returns the default (1). Pier decoded outputPad through
// decodeIntegerAsFloat, which truncates toward zero, so any fraction below 1
// became 0 and the setting flipped to the zero padding the user never asked
// for. D695: outputPad's getter cannot represent a fraction, so a fractional
// number is rejected and the default applies.
func TestGetOutputPadDoesNotTruncateAFractionToZero(t *testing.T) {
	for _, testCase := range []struct {
		raw  string
		want int
	}{
		{`0`, 0},
		{`0.0`, 0},
		{`-0`, 0},
		{`0.4`, 1},
		{`0.5`, 1},
		{`0.9`, 1},
		{`-0.5`, 1},
		{`-0.0001`, 1},
		{`1`, 1},
		{`1000.9`, 1},
	} {
		dir := t.TempDir()
		cwd := filepath.Join(dir, "work")
		agentDir := filepath.Join(dir, "agent")
		writeFileMkdir(t, filepath.Join(agentDir, "settings.json"), `{"outputPad": `+testCase.raw+`}`)
		manager := NewSettingsManagerFromFiles(cwd, agentDir, SettingsManagerCreateOptions{})
		if got := manager.GetOutputPad(); got != testCase.want {
			t.Fatalf("outputPad %s reads %d, want %d", testCase.raw, got, testCase.want)
		}
	}
}

// pi v1.11.0 (119d5c9e1) core/settings-manager.ts getShowLinkUrls and
// setShowLinkUrls: default false and the setter stores the global markdown flag.
func TestShowLinkUrlsSetting(t *testing.T) {
	manager := NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{})
	if manager.GetShowLinkUrls() {
		t.Fatal("showLinkUrls default = true, want false")
	}
	manager.SetShowLinkUrls(true)
	if !manager.GetShowLinkUrls() {
		t.Fatal("showLinkUrls was not stored")
	}
	global := manager.GetGlobalSettings()
	if global.Markdown == nil || global.Markdown.ShowLinkUrls == nil || !*global.Markdown.ShowLinkUrls {
		t.Fatalf("global markdown = %+v", global.Markdown)
	}
	manager.SetShowLinkUrls(false)
	if manager.GetShowLinkUrls() {
		t.Fatal("showLinkUrls was not cleared")
	}
}
