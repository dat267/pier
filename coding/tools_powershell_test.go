package coding

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// Tests keyed to upstream utils/shell.ts, core/tools/powershell.ts, and
// core/tools/index.ts.

func TestGetShellConfigResolution(t *testing.T) {
	config, err := GetShellConfig("")
	if err != nil {
		t.Fatalf("default shell config: %v", err)
	}
	if runtime.GOOS == "windows" {
		if !strings.Contains(strings.ToLower(config.Shell), "bash") {
			t.Fatalf("shell = %s", config.Shell)
		}
	} else if config.Shell != "/bin/bash" && !strings.HasSuffix(config.Shell, "bash") {
		t.Fatalf("shell = %s", config.Shell)
	}
	if len(config.Args) != 1 || config.Args[0] != "-c" {
		t.Fatalf("args = %#v", config.Args)
	}
	if config.CommandTransport != "" {
		t.Fatalf("transport = %s", config.CommandTransport)
	}

	// A missing custom shell path keeps upstream's message.
	if _, err := GetShellConfig("/definitely/missing/bash"); err == nil ||
		err.Error() != "Custom shell path not found: /definitely/missing/bash" {
		t.Fatalf("err = %v", err)
	}

	// A legacy WSL bash path switches to stdin transport.
	legacy := `C:\Windows\System32\bash.exe`
	if !isLegacyWslBashPath(legacy) {
		t.Fatalf("legacy WSL path not detected: %s", legacy)
	}
	if isLegacyWslBashPath(`C:\Program Files\Git\bin\bash.exe`) {
		t.Fatal("Git Bash must not use stdin transport")
	}
	// A custom shell path is honored. /bin/sh exists only on Unix, so use a
	// shell the platform actually has.
	customShell := "/bin/sh"
	if runtime.GOOS == "windows" {
		customShell = config.Shell
	}
	config, err = GetShellConfig(customShell)
	if err != nil {
		t.Fatalf("custom shell: %v", err)
	}
	if config.Shell != customShell || config.Args[0] != "-c" {
		t.Fatalf("config = %#v", config)
	}
}

// windowsBashFixtures builds the Windows search environment: Git installed
// outside %ProgramFiles%, reachable only through git.exe on PATH, and the WSL
// launcher stub found by the generic bash.exe lookup.
func windowsBashFixtures(t *testing.T) (getenv func(string) string, findOnPath func(string) string, exists func(string) bool, gitShellPath func(string) string) {
	t.Helper()
	getenv = func(name string) string {
		if name == "ProgramFiles" {
			return `C:\Program Files`
		}
		return ""
	}
	findOnPath = func(name string) string {
		switch name {
		case "git.exe":
			return `C:\Tools\git\cmd\git.exe`
		case "bash.exe":
			return `C:\Windows\System32\bash.exe`
		}
		return ""
	}
	exists = func(path string) bool {
		return strings.EqualFold(path, `C:\Tools\git\bin\bash.exe`)
	}
	gitShellPath = func(git string) string {
		if git != `C:\Tools\git\cmd\git.exe` {
			return ""
		}
		return "C:\\Tools\\git\\usr\\bin\\sh.exe\r\n"
	}
	return getenv, findOnPath, exists, gitShellPath
}

// Reference: pi v1.10.0 23b38e60d utils/shell.ts getShellConfig step 3
// (findGitBashOfGitOnPath) runs before step 4, the generic bash.exe lookup,
// "which usually finds the WSL launcher in System32 first". A Git for Windows
// installed outside %ProgramFiles% was therefore resolved to the WSL stub
// rather than its own bash.
func TestWindowsBashPrefersGitBashOfGitOnPath(t *testing.T) {
	getenv, findOnPath, exists, gitShellPath := windowsBashFixtures(t)
	config, err := windowsBashShell(getenv, findOnPath, exists, gitShellPath)
	if err != nil {
		t.Fatalf("windows bash: %v", err)
	}
	if config.Shell != `C:\Tools\git\bin\bash.exe` {
		t.Fatalf("shell = %s; want the Git Bash of the git.exe on PATH", config.Shell)
	}
	// A Git Bash that is not the WSL stub reads its command from the
	// environment (D788), so the transport confirms what was resolved.
	if transport := bashShellConfigFor("windows", config.Shell).CommandTransport; transport != "env" {
		t.Fatalf("transport = %q; want the Git Bash env transport", transport)
	}
}

// Reference: pi v1.10.0 23b38e60d utils/shell.ts getShellConfig: the not-found
// message lists every place searched, ending with the git.exe on PATH lookup
// that step 3 performs.
func TestWindowsNoBashMessageNamesTheGitOnPathSearch(t *testing.T) {
	getenv, _, _, _ := windowsBashFixtures(t)
	noBash := func(string) string { return "" }
	_, err := windowsBashShell(getenv, noBash, func(string) bool { return false }, noBash)
	if err == nil {
		t.Fatal("a Windows host without bash must not resolve a shell")
	}
	message := err.Error()
	if !strings.HasPrefix(message, "No bash shell found. Options:\n") {
		t.Fatalf("message = %q", message)
	}
	if !strings.Contains(message, "\n  C:\\Program Files\\Git\\bin\\bash.exe\n  the Git for Windows installation of git.exe on PATH") {
		t.Fatalf("message does not name the searched locations: %q", message)
	}
}

func TestGetPowerShellConfigWindowsOnly(t *testing.T) {
	if runtime.GOOS != "windows" {
		// D875: non-Windows hosts resolve pwsh on PATH instead of rejecting
		// the tool as Windows-only.
		t.Setenv("PATH", t.TempDir())
		_, err := GetPowerShellConfig()
		if err == nil || err.Error() != "No PowerShell executable found. Install PowerShell or add pwsh to PATH." {
			t.Fatalf("err = %v", err)
		}
		return
	}
	config, err := GetPowerShellConfig()
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(config.Args) != len(PowerShellArgs) {
		t.Fatalf("args = %#v", config.Args)
	}
	for index, arg := range PowerShellArgs {
		if config.Args[index] != arg {
			t.Fatalf("args = %#v", config.Args)
		}
	}
}

func TestSanitizeBinaryOutput(t *testing.T) {
	input := "ok\tline\nnext\rnull\x00bell\x07format\uFFF9tail"
	got := SanitizeBinaryOutput(input)
	want := "ok\tline\nnext\rnullbellformattail"
	if got != want {
		t.Fatalf("sanitized = %q, want %q", got, want)
	}
	// Escapes are stripped; DEL (0x7f) is above the control-character range
	// upstream filters, so it survives.
	if got := SanitizeBinaryOutput("\x1b[31mred\x1b[0m\x7f"); got != "[31mred[0m\x7f" {
		t.Fatalf("sanitized = %q", got)
	}
}

func TestPowerShellToolMetadataAndExecFailure(t *testing.T) {
	tool := CreatePowerShellTool(t.TempDir(), nil)
	if tool.Name != "powershell" || tool.Label != "powershell" {
		t.Fatalf("tool = %s/%s", tool.Name, tool.Label)
	}
	if !strings.Contains(tool.Description, "PowerShell") {
		t.Fatalf("description = %s", tool.Description)
	}
	if PowerShellShellToolConfig.TempFilePrefix != "pi-powershell" {
		t.Fatalf("prefix = %s", PowerShellShellToolConfig.TempFilePrefix)
	}
	if PowerShellShellToolConfig.Prompt != "PS>" {
		t.Fatalf("prompt = %s", PowerShellShellToolConfig.Prompt)
	}
	if PowerShellToolSystemPromptContribution.Snippet != "Execute PowerShell commands" {
		t.Fatalf("snippet = %s", PowerShellToolSystemPromptContribution.Snippet)
	}
	if len(PowerShellToolSystemPromptContribution.Guidelines) != 1 ||
		PowerShellToolSystemPromptContribution.Guidelines[0] != "You can inspect PI_* environment variables for current model and session details." {
		t.Fatalf("guidelines = %#v", PowerShellToolSystemPromptContribution.Guidelines)
	}
	// The UTF-8 prefix is prepended to every command.
	if got := PowerShellShellToolConfig.TransformCommand("Get-Date", ShellConfig{Shell: "pwsh.exe"}); got != utf8OutputPrefix+"Get-Date" {
		t.Fatalf("transformed = %q", got)
	}
	if got := PowerShellShellToolConfig.TransformCommand("Get-Date", ShellConfig{Shell: "/usr/bin/pwsh"}); got != utf8OutputPrefix+"Get-Date" {
		t.Fatalf("non-Windows pwsh transformed = %q", got)
	}
	wantWindows := utf8OutputPrefix + "Get-Date" + windowsPowerShellExitSuffix
	if got := PowerShellShellToolConfig.TransformCommand("Get-Date", ShellConfig{Shell: `C:\Program Files\WindowsPowerShell\v1.0\powershell.exe`}); got != wantWindows {
		t.Fatalf("Windows PowerShell command = %q, want %q", got, wantWindows)
	}
	// The schema is the shared shell schema.
	var schema map[string]any
	if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	properties, _ := schema["properties"].(map[string]any)
	if _, ok := properties["command"]; !ok {
		t.Fatalf("schema = %s", tool.Parameters)
	}

	// Off Windows without pwsh, execution fails with the missing-pwsh error (the
	// tool never falls back to bash).
	if runtime.GOOS != "windows" {
		t.Setenv("PATH", t.TempDir())
		_, err := tool.Execute(context.Background(), "call-1", json.RawMessage(`{"command":"Get-Date"}`), nil)
		if err == nil || err.Error() != "No PowerShell executable found. Install PowerShell or add pwsh to PATH." {
			t.Fatalf("err = %v", err)
		}
	}
}

// D875: non-Windows hosts run the powershell tool through pwsh on PATH.
func TestPowerShellToolRunsPwshOnNonWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell script fixture")
	}
	binDir := t.TempDir()
	pwsh := filepath.Join(binDir, "pwsh")
	if err := os.WriteFile(pwsh, []byte("#!/bin/sh\nprintf 'fake-pwsh\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	tool := CreatePowerShellTool(t.TempDir(), nil)
	result, err := tool.Execute(context.Background(), "call-1", json.RawMessage(`{"command":"Get-Date"}`), nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("result = %+v", result)
	}
	text, ok := result.Content[0].(ai.TextContent)
	if !ok || text.Text != "fake-pwsh\n" {
		t.Fatalf("content = %#v", result.Content)
	}
}

func TestBashToolUsesSharedShellConfig(t *testing.T) {
	tool := CreateBashTool(t.TempDir(), nil)
	if tool.Name != "bash" || tool.Label != "bash" {
		t.Fatalf("tool = %s/%s", tool.Name, tool.Label)
	}
	if BashShellToolConfig.TempFilePrefix != "pi-bash" {
		t.Fatalf("prefix = %s", BashShellToolConfig.TempFilePrefix)
	}
	if BashToolSystemPromptContribution.Snippet != "Execute bash commands (ls, grep, find, etc.)" {
		t.Fatalf("snippet = %s", BashShellToolConfig.PromptSnippet)
	}
	// The shared shell tool still runs commands end to end.
	result, err := tool.Execute(context.Background(), "call-1", json.RawMessage(`{"command":"echo shared-config"}`), nil)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("result = %+v, want one non-error content block", result)
	}
	text, ok := result.Content[0].(ai.TextContent)
	if !ok {
		t.Fatalf("content = %T, want ai.TextContent", result.Content[0])
	}
	if text.Text != "shared-config\n" {
		t.Fatalf("output = %q, want %q", text.Text, "shared-config\n")
	}
}

func TestToolRegistry(t *testing.T) {
	if len(AllToolNames) != 8 {
		t.Fatalf("tool names = %#v", AllToolNames)
	}
	expected := []string{"read", "bash", "powershell", "edit", "write", "grep", "find", "ls"}
	for index, name := range expected {
		if AllToolNames[index] != name {
			t.Fatalf("tool names = %#v", AllToolNames)
		}
		if !IsToolName(name) {
			t.Fatalf("IsToolName(%q) = false", name)
		}
	}
	if IsToolName("unknown") {
		t.Fatal("unknown names must not be tools")
	}

	cwd := t.TempDir()
	for _, name := range AllToolNames {
		tool, err := CreateTool(name, cwd, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if tool.Name != name {
			t.Fatalf("%s: tool name = %s", name, tool.Name)
		}
	}
	if _, err := CreateTool("unknown", cwd, nil); err == nil ||
		err.Error() != "Unknown tool name: unknown" {
		t.Fatalf("err = %v", err)
	}

	coding := CreateCodingTools(cwd, nil)
	if len(coding) != 4 {
		t.Fatalf("coding tools = %d", len(coding))
	}
	for index, name := range []string{"read", "bash", "edit", "write"} {
		if coding[index].Name != name {
			t.Fatalf("coding tools = %s at %d", coding[index].Name, index)
		}
	}
	readOnly := CreateReadOnlyTools(cwd, nil)
	if len(readOnly) != 4 {
		t.Fatalf("read-only tools = %d", len(readOnly))
	}
	for index, name := range []string{"read", "grep", "find", "ls"} {
		if readOnly[index].Name != name {
			t.Fatalf("read-only tools = %s at %d", readOnly[index].Name, index)
		}
	}
	all := CreateAllTools(cwd, nil)
	if len(all) != 8 {
		t.Fatalf("all tools = %d", len(all))
	}
	for _, name := range AllToolNames {
		if all[name].Name != name {
			t.Fatalf("all tools[%s] = %s", name, all[name].Name)
		}
	}
}

// Upstream's regex requires a letter drive (`^[a-z]:...`).
func TestIsLegacyWslBashPathRequiresDriveLetter(t *testing.T) {
	if isLegacyWslBashPath(`1:\windows\system32\bash.exe`) {
		t.Fatal("a non-letter drive should not match")
	}
	// Node's win32.normalize keeps one trailing separator, so every comparison in
	// isLegacyWslBashPath is exact only for a path that does not end with one: a
	// launcher path with a trailing separator is NOT the launcher
	// (utils/shell.ts isLegacyWslBashPath).
	for _, path := range []string{`C:\windows\system32\bash.exe\`, `C:\windows\system32\bash.exe/`, `C:/windows/sysnative/bash.exe/`} {
		if isLegacyWslBashPath(path) {
			t.Fatalf("%q ends with a separator, so it must not match the launcher", path)
		}
	}
	// Duplicate separators inside the path are still normalized, so this one does
	// match.
	if !isLegacyWslBashPath(`C:\\windows\\system32\\bash.exe`) {
		t.Fatal("duplicate separators should still normalize to the launcher path")
	}
}

// normalizeWindowsPath mirrors Node's win32.normalize for the shapes the launcher
// test compares, so the two must agree exactly: a relative path stays relative, a
// trailing separator is kept, and a drive root keeps its separator.
func TestNormalizeWindowsPathMatchesNode(t *testing.T) {
	cases := map[string]string{
		`C:\Windows\System32\bash.exe`:      `C:\Windows\System32\bash.exe`,
		`C:\Windows\System32\bash.exe\`:     `C:\Windows\System32\bash.exe\`,
		`C:\Windows\\System32\bash.exe`:     `C:\Windows\System32\bash.exe`,
		`C:/Windows/System32/bash.exe`:      `C:\Windows\System32\bash.exe`,
		`C:\a\..\Windows\System32\bash.exe`: `C:\Windows\System32\bash.exe`,
		`C:\`:                               `C:\`,
		`C:\Windows\\`:                      `C:\Windows\`,
		`foo\bar\`:                          `foo\bar\`,
		`foo\bar`:                           `foo\bar`,
	}
	for in, want := range cases {
		if got := normalizeWindowsPath(in); got != want {
			t.Fatalf("normalizeWindowsPath(%q) = %q, want %q", in, got, want)
		}
	}
}

// PowerShell discovery falls back to installation directories when the shell is
// not on PATH. Upstream v1.4.0 61060ddf8: %ProgramFiles%\PowerShell\7\pwsh.exe is
// checked before powershell.exe on PATH, and %SystemRoot%\System32\WindowsPowerShell\v1.0
// last, so an install on another drive without a PATH entry still works.
// D875: non-Windows hosts resolve pwsh on PATH; Windows keeps the pwsh.exe,
// ProgramFiles, powershell.exe and SystemRoot order.
func TestResolvePowerShellShellOrder(t *testing.T) {
	onDisk := map[string]bool{}
	onPath := map[string]string{}
	exists := func(path string) bool { return onDisk[path] }
	findOnPath := func(executable string) string { return onPath[executable] }
	env := func(key string) string {
		switch key {
		case "ProgramFiles":
			return `C:\Program Files`
		case "SystemRoot":
			return `D:\Win`
		}
		return ""
	}
	pwsh7 := filepath.Join(env("ProgramFiles"), "PowerShell", "7", "pwsh.exe")
	windowsPowerShell := filepath.Join(env("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")

	cases := []struct {
		name  string
		setup func()
		want  string
	}{
		{"pwsh on PATH", func() { onPath["pwsh.exe"] = `C:\bin\pwsh.exe` }, `C:\bin\pwsh.exe`},
		{"pwsh 7 in ProgramFiles", func() { onDisk[pwsh7] = true }, pwsh7},
		{"powershell on PATH", func() { onPath["powershell.exe"] = `C:\bin\powershell.exe` }, `C:\bin\powershell.exe`},
		{"windows powershell in SystemRoot", func() { onDisk[windowsPowerShell] = true }, windowsPowerShell},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			clear(onDisk)
			clear(onPath)
			testCase.setup()
			config, err := resolvePowerShellShell("windows", env, findOnPath, exists)
			if err != nil {
				t.Fatal(err)
			}
			if config.Shell != testCase.want {
				t.Fatalf("shell = %q; want %q", config.Shell, testCase.want)
			}
			if len(config.Args) != len(PowerShellArgs) {
				t.Fatalf("args = %#v", config.Args)
			}
		})
	}

	// Nothing found anywhere, and no environment to fall back on.
	clear(onDisk)
	clear(onPath)
	if _, err := resolvePowerShellShell("windows", env, findOnPath, exists); err == nil ||
		err.Error() != "No PowerShell executable found. Install PowerShell or add powershell.exe/pwsh.exe to PATH." {
		t.Fatalf("err = %v", err)
	}
	// Missing environment variables fall back to the PATH search only.
	emptyEnv := func(string) string { return "" }
	if _, err := resolvePowerShellShell("windows", emptyEnv, findOnPath, exists); err == nil {
		t.Fatal("missing installation directories should fail the same way")
	}
	clear(onPath)
	if _, err := resolvePowerShellShell("linux", env, findOnPath, exists); err == nil ||
		err.Error() != "No PowerShell executable found. Install PowerShell or add pwsh to PATH." {
		t.Fatalf("err = %v", err)
	}
	onPath["pwsh"] = "/usr/bin/pwsh"
	config, err := resolvePowerShellShell("linux", env, findOnPath, exists)
	if err != nil {
		t.Fatal(err)
	}
	if config.Shell != "/usr/bin/pwsh" || !slices.Equal(config.Args, PowerShellArgs) {
		t.Fatalf("linux config = %+v", config)
	}
}

// The legacy WSL bash launcher lives in the configured Windows directory, which
// need not be C:\Windows: upstream v1.4.0 61060ddf8 compares against
// %SystemRoot%\System32 and %SystemRoot%\Sysnative.
func TestIsLegacyWslBashPathHonorsSystemRoot(t *testing.T) {
	t.Setenv("SystemRoot", `D:\Win`)
	for _, path := range []string{`D:\Win\System32\bash.exe`, `D:\WIN\system32\BASH.EXE`, `D:\Win\Sysnative\bash.exe`} {
		if !isLegacyWslBashPath(path) {
			t.Fatalf("%q should be the legacy WSL launcher", path)
		}
	}
	// With the Windows directory known, a different drive's C:\Windows is not it.
	for _, path := range []string{`C:\Windows\System32\bash.exe`, `D:\Win\System32\wsl.exe`, `D:\Win\bash.exe`} {
		if isLegacyWslBashPath(path) {
			t.Fatalf("%q must not be the legacy WSL launcher", path)
		}
	}
	// A Windows directory that is not drive-absolute cannot match either.
	for _, systemRoot := range []string{`\\server\share`, `Win`, `relative\Win`} {
		t.Setenv("SystemRoot", systemRoot)
		if isLegacyWslBashPath(`C:\Windows\System32\bash.exe`) {
			t.Fatalf("SystemRoot %q must not fall back to the conventional path", systemRoot)
		}
	}

	// Without a Windows directory, only the conventional location matches.
	t.Setenv("SystemRoot", "")
	for _, path := range []string{`C:\Windows\System32\bash.exe`, `d:\windows\sysnative\bash.exe`} {
		if !isLegacyWslBashPath(path) {
			t.Fatalf("%q should match the conventional launcher path", path)
		}
	}
	// Any drive letter matches, since the Windows directory is unknown.
	for _, path := range []string{`C:\Windows\System32\bash`, `C:\Windows\bash.exe`, `C:\Windows\System64\bash.exe`} {
		if isLegacyWslBashPath(path) {
			t.Fatalf("%q must not match the conventional launcher path", path)
		}
	}

	// Separators and dot segments normalize like win32 path normalization.
	t.Setenv("SystemRoot", `D:/Win/`)
	for _, path := range []string{`D:\Win\System32\bash.exe`, `D:/Win/System32/bash.exe`, `D:\Win\\System32\bash.exe`, `D:\Win\.\System32\bash.exe`, `D:\Win\other\..\System32\bash.exe`} {
		if !isLegacyWslBashPath(path) {
			t.Fatalf("%q should normalize to the legacy WSL launcher", path)
		}
	}
}

// pi v1.5.2 (b4afdddf) core/tools/powershell.ts WINDOWS_POWERSHELL_EXIT_SUFFIX:
// Windows PowerShell 5.1 reports a failed exit code for a native command whose
// redirected stderr became an error record (#8842), so the suffix retries the
// rule with $LASTEXITCODE and the error id. PowerShell 7 needs no suffix, and a
// command ending in a backtick must not continue into it.
//
// The suffix cannot be reached from a test on other platforms: the shell tool
// refuses to resolve PowerShell off Windows before a command runs. This pins the
// reference's exact text and the conditions instead.
func TestWindowsPowerShellExitSuffix(t *testing.T) {
	wantSuffix := "\n;\nif ($?) { exit 0 }\n" +
		"if (($LASTEXITCODE -eq 0) -and (\"$($Error[0].FullyQualifiedErrorId)\" -like \"NativeCommandError*\")) { exit 0 }\n" +
		"exit 1"
	if windowsPowerShellExitSuffix != wantSuffix {
		t.Fatalf("suffix = %q, want %q", windowsPowerShellExitSuffix, wantSuffix)
	}

	cases := []struct {
		name     string
		shell    string
		command  string
		wantSame bool
	}{
		{name: "windows-powershell", shell: `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, command: "git push 2>&1 | Select-Object -Last 3"},
		{name: "relative", shell: "powershell.exe", command: "Get-Date"},
		{name: "mixed-case", shell: `C:\Windows\System32\WindowsPowerShell\v1.0\PowerShell.EXE`, command: "Get-Date"},
		{name: "powershell-7", shell: `C:\Program Files\PowerShell\7\pwsh.exe`, command: "Get-Date", wantSame: true},
		{name: "other-shell", shell: "/bin/bash", command: "Get-Date", wantSame: true},
		{name: "trailing-backtick", shell: `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, command: "Write-Output `", wantSame: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			suffix := windowsPowerShellExitSuffixFor(tc.shell, tc.command)
			if tc.wantSame {
				if suffix != "" {
					t.Fatalf("suffix = %q, want none", suffix)
				}
				return
			}
			if suffix != windowsPowerShellExitSuffix {
				t.Fatalf("suffix = %q, want the Windows PowerShell suffix", suffix)
			}
		})
	}
}

// TestAllToolsPowerShellOptionsIgnoreBashOptions pins pi v1.5.2 (b4afdddf)
// core/tools/index.ts createAllTools: the PowerShell tool gets
// `options?.powershell` and nothing else. Pier fell back to the bash options,
// so a caller who configured bash alone had its shell prefix and
// session-environment flags applied to PowerShell too.
func TestAllToolsPowerShellOptionsIgnoreBashOptions(t *testing.T) {
	bashOnly := &ToolsOptions{Bash: &BashToolOptions{CommandPrefix: "leak", ExposeSessionEnvironment: new(false)}}
	if got := allToolsPowerShellOptions(bashOnly); got != nil {
		t.Fatalf("bash-only options reached PowerShell: %+v", got)
	}
	if got := allToolsPowerShellOptions(nil); got != nil {
		t.Fatalf("nil options gave %+v", got)
	}
	powerShell := &BashToolOptions{CommandPrefix: "ps"}
	if got := allToolsPowerShellOptions(&ToolsOptions{Bash: &BashToolOptions{CommandPrefix: "bash"}, PowerShell: powerShell}); got != powerShell {
		t.Fatalf("PowerShell options = %+v, want the powershell entry", got)
	}
}

// TestWindowsBashUsesEnvTransport pins D788. Windows bash (Git Bash, MSYS2,
// Cygwin) parses its command line with the Cygwin runtime, which — from a parent
// that is not Cygwin, such as any native spawn — silently cuts a quoted argument
// at about 8 KB and splits an unquoted one at newlines. `bash -c <command>` then
// runs only part of the command and still exits 0: a long script prints START and
// never DONE, and `true\nfalse` runs `true` with `$0=false`. The command therefore
// travels in an environment variable, which arrives whole or not at all
// (pi v1.8.0 4b9d057f0, utils/shell.ts).
//
// The launcher under WindowsApps starts WSL, which does not receive Windows
// environment variables, so it keeps argv; the System32/Sysnative stub keeps its
// stdin transport, checked above.
func TestWindowsBashUsesEnvTransport(t *testing.T) {
	gitBash := `C:\Program Files\Git\bin\bash.exe`
	if !isWindowsBashPath("windows", gitBash) {
		t.Fatalf("Git Bash not recognised on windows: %s", gitBash)
	}
	config := bashShellConfigFor("windows", gitBash)
	if config.CommandTransport != "env" {
		t.Fatalf("transport = %q; Git Bash must take the command from the environment", config.CommandTransport)
	}
	if len(config.Args) != 2 || config.Args[0] != "-c" {
		t.Fatalf("args = %#v; want -c and the env runner", config.Args)
	}
	// The runner must fail loudly when the variable is missing (a caller that
	// still appends the command to args), and must drop the variable before the
	// command runs so children do not inherit it. `--` keeps a command starting
	// with "-" from reading as an eval option.
	runner := config.Args[1]
	for _, want := range []string{"PI_BASH_COMMAND", "eval --", "unset PI_BASH_COMMAND"} {
		if !strings.Contains(runner, want) {
			t.Fatalf("runner %q lacks %q", runner, want)
		}
	}

	// A WSL launcher keeps argv: Windows environment variables do not cross over.
	for _, wsl := range []string{
		`C:\Users\u\AppData\Local\Microsoft\WindowsApps\bash.exe`,
		`C:\Users\u\AppData\Local\Microsoft\WindowsApps\Ubuntu\bash.exe`,
	} {
		if isWindowsBashPath("windows", wsl) {
			t.Fatalf("WSL launcher %s must keep argv", wsl)
		}
	}
	// Other shells and other platforms keep argv.
	for _, other := range []string{`C:\Program Files\Git\bin\sh.exe`, `C:\Windows\System32\cmd.exe`} {
		if isWindowsBashPath("windows", other) {
			t.Fatalf("%s must keep argv", other)
		}
	}
	if isWindowsBashPath("linux", gitBash) {
		t.Fatal("the env transport is a Windows-only workaround")
	}
	if got := bashShellConfigFor("linux", "/bin/bash"); got.CommandTransport != "" {
		t.Fatalf("linux transport = %q, want argv", got.CommandTransport)
	}
	// The legacy WSL stub keeps stdin, not env.
	if got := bashShellConfigFor("windows", `C:\Windows\System32\bash.exe`); got.CommandTransport != "stdin" {
		t.Fatalf("legacy WSL transport = %q, want stdin", got.CommandTransport)
	}

	// The command reaches the shell by exactly one route, and the env arm keeps
	// the caller's environment.
	base := []string{"PATH=/usr/bin", "HOME=/home/u"}
	for _, tc := range []struct {
		name      string
		config    ShellConfig
		wantArgs  int
		wantStdin bool
		wantEnv   bool
	}{
		{"argv", ShellConfig{Shell: "sh", Args: []string{"-c"}}, 2, false, false},
		{"stdin", ShellConfig{Shell: "bash", Args: []string{"-s"}, CommandTransport: "stdin"}, 1, true, false},
		{"env", ShellConfig{Shell: "bash", Args: []string{"-c", windowsEnvCommandRunner}, CommandTransport: "env"}, 2, false, true},
	} {
		args, stdin, env := prepareShellCommand(tc.config, "echo hi", base)
		if len(args) != tc.wantArgs {
			t.Fatalf("%s: args = %#v, want %d", tc.name, args, tc.wantArgs)
		}
		if (stdin != nil) != tc.wantStdin {
			t.Fatalf("%s: stdin present = %v", tc.name, stdin != nil)
		}
		if tc.wantStdin {
			got, _ := io.ReadAll(stdin)
			if string(got) != "echo hi" {
				t.Fatalf("%s: stdin = %q", tc.name, got)
			}
		}
		wantLen := len(base)
		if tc.wantEnv {
			wantLen++
		}
		if len(env) != wantLen {
			t.Fatalf("%s: env = %#v, want %d entries", tc.name, env, wantLen)
		}
		if tc.wantEnv {
			if env[len(env)-1] != ShellCommandEnvVar+"=echo hi" {
				t.Fatalf("%s: command variable = %q", tc.name, env[len(env)-1])
			}
			// The caller's own entries survive, in order.
			for i, want := range base {
				if env[i] != want {
					t.Fatalf("%s: env[%d] = %q, want %q", tc.name, i, env[i], want)
				}
			}
		}
	}
}

// pi v1.11.0 (e89292e28) core/tools/powershell.ts: PowerShell 7 telemetry is
// turned off for powershell tool commands unless the environment already sets
// POWERSHELL_TELEMETRY_OPTOUT.
func TestPowerShellCommandEnvDefaultsTelemetryOptOut(t *testing.T) {
	env := powerShellCommandEnv([]string{"PATH=/bin"})
	if want := []string{"PATH=/bin", "POWERSHELL_TELEMETRY_OPTOUT=1"}; !slices.Equal(env, want) {
		t.Fatalf("env = %q, want %q", env, want)
	}
	for _, existing := range []string{
		"POWERSHELL_TELEMETRY_OPTOUT=0",
		"POWERSHELL_TELEMETRY_OPTOUT=",
		"powershell_telemetry_optout=0",
	} {
		in := []string{"PATH=/bin", existing}
		got := powerShellCommandEnv(append([]string(nil), in...))
		if !slices.Equal(got, in) {
			t.Fatalf("existing %q replaced: env = %q", existing, got)
		}
	}
}

func TestPowerShellToolAppliesTelemetryEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX sh shell config")
	}
	old, had := os.LookupEnv("POWERSHELL_TELEMETRY_OPTOUT")
	if err := os.Unsetenv("POWERSHELL_TELEMETRY_OPTOUT"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if had {
			_ = os.Setenv("POWERSHELL_TELEMETRY_OPTOUT", old)
		} else {
			_ = os.Unsetenv("POWERSHELL_TELEMETRY_OPTOUT")
		}
	}()
	config := PowerShellShellToolConfig
	config.ResolveShell = func(string) (ShellConfig, error) {
		return ShellConfig{Shell: "sh", Args: []string{"-c"}}, nil
	}
	config.TransformCommand = nil
	dir := t.TempDir()
	read := func(tool agent.AgentTool) string {
		t.Helper()
		result, err := tool.Execute(context.Background(), "c", json.RawMessage(`{"command":"printf %s \"$POWERSHELL_TELEMETRY_OPTOUT\""}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		return bashResultText(t, result, false)
	}
	if got := read(CreateShellTool(dir, config, nil)); got != "1" {
		t.Fatalf("default telemetry opt-out = %q, want 1", got)
	}
	preserving := CreateShellTool(dir, config, &BashToolOptions{SessionEnv: map[string]string{"POWERSHELL_TELEMETRY_OPTOUT": "0"}})
	if got := read(preserving); got != "0" {
		t.Fatalf("explicit telemetry opt-out = %q, want 0", got)
	}
}

// pi v1.11.0 (f710a8ba5) utils/shell.ts cacheShellConfig: Windows keeps the
// resolved shell while its file exists, looks up again once it is gone, and
// does not keep a failed lookup; other platforms resolve every time.
func TestCacheShellConfig(t *testing.T) {
	dir := t.TempDir()
	shell := filepath.Join(dir, "shell")
	if err := os.WriteFile(shell, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	calls := 0
	resolve := func() (ShellConfig, error) {
		calls++
		return ShellConfig{Shell: shell, Args: []string{"-c"}}, nil
	}
	cached := cacheShellConfigFor("windows", resolve, shellPathExists)
	first, err := cached()
	if err != nil {
		t.Fatal(err)
	}
	second, err := cached()
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || first.Shell != second.Shell {
		t.Fatalf("calls = %d while the shell exists, want 1", calls)
	}
	if err := os.Remove(shell); err != nil {
		t.Fatal(err)
	}
	if _, err := cached(); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d after removal, want 2", calls)
	}

	existing := filepath.Join(dir, "existing-shell")
	if err := os.WriteFile(existing, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	failedCalls := 0
	failing := cacheShellConfigFor("windows", func() (ShellConfig, error) {
		failedCalls++
		if failedCalls == 1 {
			return ShellConfig{}, errors.New("No shell found")
		}
		return ShellConfig{Shell: existing}, nil
	}, shellPathExists)
	if _, err := failing(); err == nil {
		t.Fatal("first lookup must fail")
	}
	if _, err := failing(); err != nil {
		t.Fatal(err)
	}
	if _, err := failing(); err != nil {
		t.Fatal(err)
	}
	if failedCalls != 2 {
		t.Fatalf("failedCalls = %d, want a retry only on the failed lookup", failedCalls)
	}

	pathCalls := 0
	byPath := cacheShellConfigResolver("windows", func(shellPath string) (ShellConfig, error) {
		pathCalls++
		return ShellConfig{Shell: existing}, nil
	}, shellPathExists)
	if _, err := byPath(""); err != nil {
		t.Fatal(err)
	}
	if _, err := byPath(""); err != nil {
		t.Fatal(err)
	}
	if pathCalls != 1 {
		t.Fatalf("same shell path calls = %d, want 1", pathCalls)
	}
	if _, err := byPath("/other/bash"); err != nil {
		t.Fatal(err)
	}
	if pathCalls != 2 {
		t.Fatalf("changed shell path calls = %d, want 2", pathCalls)
	}

	for _, platform := range []string{"linux", "darwin"} {
		platformCalls := 0
		plain := cacheShellConfigFor(platform, func() (ShellConfig, error) {
			platformCalls++
			return ShellConfig{Shell: shell}, nil
		}, shellPathExists)
		_, _ = plain()
		_, _ = plain()
		if platformCalls != 2 {
			t.Fatalf("%s calls = %d, want a lookup every time", platform, platformCalls)
		}
	}
}
