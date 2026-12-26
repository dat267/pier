package interactive

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

func TestToolTruncationWarningsFormatFractionalLimits(t *testing.T) {
	match := 1.5
	result := 2.5
	entries := 3.5
	gotMatch, _, _, _ := toolTruncationWarnings(&coding.GrepToolDetails{MatchLimitReached: &match})
	gotResult, _, _, _ := toolTruncationWarnings(&coding.FindToolDetails{ResultLimitReached: &result})
	gotEntries, _, _, _ := toolTruncationWarnings(&coding.LsToolDetails{EntryLimitReached: &entries})
	if gotMatch != "1.5 matches limit" || gotResult != "2.5 results limit" || gotEntries != "3.5 entries limit" {
		t.Fatalf("fractional warnings = %q, %q, %q", gotMatch, gotResult, gotEntries)
	}
}

// TestFormatDurationTenths pins the 0.1s display resolution of the shell
// elapsed label (upstream render-utils.ts displays tenths but redraws every second).
func TestFormatDurationTenths(t *testing.T) {
	for _, tc := range []struct {
		ms   float64
		want string
	}{
		{ms: 3450, want: "3.5s"},
		{ms: 10, want: "0.0s"},
		// JS toFixed(1) rounds half away from zero on the double value.
		{ms: 1250, want: "1.3s"},
		{ms: 1150, want: "1.1s"},
		{ms: 60_000, want: "1m 0s"},
		{ms: 3_600_000, want: "1h 0m 0s"},
	} {
		if got := formatDuration(tc.ms); got != tc.want {
			t.Errorf("formatDuration(%v) = %q, want %q", tc.ms, got, tc.want)
		}
	}
}

// Upstream formatShellCall uses a truthy timeout and interpolates the number
// verbatim, so a zero timeout is omitted and a fractional one keeps its value.
func TestFormatShellCallTimeoutSuffix(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	if got := formatShellCall(map[string]any{"command": "ls", "timeout": 0.0}, "bash", theme); strings.Contains(got, "timeout") {
		t.Fatalf("zero timeout = %q; want no suffix", got)
	}
	got := formatShellCall(map[string]any{"command": "ls", "timeout": 2.5}, "bash", theme)
	if !strings.Contains(got, "(timeout 2.5s)") {
		t.Fatalf("fractional timeout = %q; want 2.5s", got)
	}
}

// D873: pier highlights the shell command line with the VS Code shell
// grammar's command/argument scopes, including commands after && and |.
func TestFormatShellCallHighlightsCommand(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	command := `if true; then cd /tmp && git status | grep -n "$HOME"; fi # done`
	got := formatShellCall(map[string]any{"command": command, "timeout": 2}, "bash", theme)
	if plain := coding.StripAnsi(got); plain != "bash "+command+" (timeout 2s)" {
		t.Fatalf("plain header = %q", plain)
	}
	for _, want := range []string{
		theme.Fg("syntaxKeyword", "if"),
		theme.Fg("syntaxKeyword", "then"),
		theme.Fg("syntaxFunction", "cd"),
		theme.Fg("syntaxFunction", "git"),
		theme.Fg("syntaxFunction", "grep"),
		theme.Fg("syntaxVariable", "$HOME"),
		theme.Fg("syntaxVariable", "-n"),
		theme.Fg("syntaxOperator", "&&"),
		theme.Fg("syntaxComment", "# done"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("header missing %q: %q", want, got)
		}
	}
	if plain := formatShellCall(map[string]any{"command": "ls"}, "bash", theme); plain == theme.Fg("toolTitle", theme.Bold("bash ls")) {
		t.Fatal("command line stayed plain toolTitle")
	}
}

// D873: the shell command highlighter follows VS Code's shell scopes for
// separators, assignments, compound commands, strings, variables and
// substitutions, and preserves the command text byte for byte.
func TestShellCommandHighlighterMatchesVSCodeScopes(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	commands := []string{
		`echo a && git status || npm test | grep -n x`,
		`FOO=bar npm run build`,
		"for f in a b; do echo \"$f\" # loop\ndone",
		`printf '%s' "hi $USER"`,
		`echo $(git rev-parse HEAD)`,
		`function deploy() { git push; }`,
		`echo a; cd /tmp; ls -la`,
		`echo 'unterminated`,
		`echo "escaped \" quote"`,
		"echo héllo 世界",
	}
	for _, command := range commands {
		got := highlightShellCommand(command, theme)
		if plain := coding.StripAnsi(got); plain != command {
			t.Fatalf("plain command = %q, want %q", plain, command)
		}
	}
	got := highlightShellCommand(`echo a && git status || npm test | grep -n x`, theme)
	for _, want := range []string{
		theme.Fg("syntaxFunction", "git"),
		theme.Fg("syntaxFunction", "npm"),
		theme.Fg("syntaxFunction", "grep"),
		theme.Fg("syntaxOperator", "&&"),
		theme.Fg("syntaxOperator", "||"),
		theme.Fg("syntaxOperator", "|"),
		theme.Fg("syntaxVariable", "-n"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("command missing %q: %q", want, got)
		}
	}
	if got := highlightShellCommand(`FOO=bar npm run build`, theme); !strings.Contains(got, theme.Fg("syntaxVariable", "FOO")) ||
		!strings.Contains(got, theme.Fg("syntaxOperator", "=")) || !strings.Contains(got, theme.Fg("syntaxFunction", "npm")) {
		t.Fatalf("assignment command = %q", got)
	}
	if got := highlightShellCommand("for f in a b; do echo \"$f\" # loop\ndone", theme); !strings.Contains(got, theme.Fg("syntaxKeyword", "for")) ||
		!strings.Contains(got, theme.Fg("syntaxVariable", "f")) || !strings.Contains(got, theme.Fg("syntaxVariable", "$f")) ||
		!strings.Contains(got, theme.Fg("syntaxComment", "# loop")) || !strings.Contains(got, theme.Fg("syntaxKeyword", "done")) {
		t.Fatalf("loop command = %q", got)
	}
	if got := highlightShellCommand(`printf '%s' "hi $USER"`, theme); !strings.Contains(got, theme.Fg("syntaxString", "'%s'")) ||
		!strings.Contains(got, theme.Fg("syntaxVariable", "$USER")) {
		t.Fatalf("quoted command = %q", got)
	}
	if got := highlightShellCommand(`echo $(git rev-parse HEAD)`, theme); !strings.Contains(got, theme.Fg("syntaxOperator", "$(")) ||
		!strings.Contains(got, theme.Fg("syntaxFunction", "git")) {
		t.Fatalf("substitution command = %q", got)
	}
	if got := highlightShellCommand(`function deploy() { git push; }`, theme); !strings.Contains(got, theme.Fg("syntaxKeyword", "function")) ||
		!strings.Contains(got, theme.Fg("syntaxFunction", "deploy")) || !strings.Contains(got, theme.Fg("syntaxFunction", "git")) {
		t.Fatalf("function command = %q", got)
	}
}

// D873: a quoted heredoc delimiter does not open a string that swallows the
// body and the commands after the terminator.
func TestShellCommandHighlighterHeredocs(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	command := "cat > /tmp/msg.txt <<'EOF'\nfeat: do it\nEOF\ngit add -A\ngit commit -F /tmp/msg.txt"
	got := highlightShellCommand(command, theme)
	if plain := coding.StripAnsi(got); plain != command {
		t.Fatalf("plain command = %q, want %q", plain, command)
	}
	for _, want := range []string{
		theme.Fg("syntaxFunction", "cat"),
		theme.Fg("syntaxString", "'EOF'"),
		theme.Fg("syntaxString", "feat: do it"),
		theme.Fg("syntaxFunction", "git"),
		theme.Fg("syntaxVariable", "-A"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("heredoc command missing %q: %q", want, got)
		}
	}
	for _, unwanted := range []string{
		theme.Fg("syntaxFunction", "feat:"),
		theme.Fg("syntaxFunction", "EOF"),
	} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("heredoc body was highlighted as a command %q: %q", unwanted, got)
		}
	}
	unquoted := "cat <<-EOF\n\tbody\n\tEOF\necho done"
	got = highlightShellCommand(unquoted, theme)
	if plain := coding.StripAnsi(got); plain != unquoted {
		t.Fatalf("plain unquoted heredoc = %q, want %q", plain, unquoted)
	}
	if !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
		t.Fatalf("command after unquoted heredoc not highlighted: %q", got)
	}
}

// D874: PowerShell command lines use the VS Code PowerShell scopes, not the
// bash highlighter.
func TestFormatPowerShellCallUsesVSCodeScopes(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	command := `Get-ChildItem -Path . | Where-Object { $_.Name -like "*.go" } # list`
	component := NewToolExecutionComponent("powershell", "call-1", map[string]any{"command": command},
		ToolExecutionOptions{}, &powershellRenderers, nil, "")
	rendered := strings.Join(component.Render(120), "\n")
	if plain := coding.StripAnsi(rendered); !strings.Contains(plain, "PS> "+command) {
		t.Fatalf("plain render = %q, want command %q", plain, command)
	}
	for _, want := range []string{
		theme.Fg("syntaxFunction", "Get-ChildItem"),
		theme.Fg("syntaxFunction", "Where-Object"),
		theme.Fg("syntaxVariable", "$_.Name"),
		theme.Fg("syntaxOperator", "-like"),
		theme.Fg("syntaxString", `"*.go"`),
		theme.Fg("syntaxComment", "# list"),
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("powershell render missing %q: %q", want, rendered)
		}
	}
}

// D874: the PowerShell command highlighter follows VS Code's PowerShell
// scopes for cmdlets, keywords, variables, types, numbers, operators, strings,
// comments and here-strings, and preserves the command text byte for byte.
func TestPowerShellCommandHighlighterMatchesVSCodeScopes(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	commands := []string{
		`Get-ChildItem -Path . -Filter *.go | Where-Object { $_.Length -gt 10 }`,
		`$items = Get-Content -Path $env:TEMP\file.txt; $items | ForEach-Object { "$_!" }`,
		`[Parameter(Mandatory=$true)] param([string]$Name)`,
		`function Get-Thing { <# block #> Write-Host 'single' "double $x" }`,
		`if ($true -and -not $false) { 1..10 | % { $_ * 2 } }`,
		`Get-Item .\script.ps1 2>&1`,
		`Write-Host hi # comment`,
		`Get-Item -Path 'unterminated`,
		`Write-Host 0x10 1.5 10kb`,
	}
	for _, command := range commands {
		got := highlightPowerShellCommand(command, theme)
		if plain := coding.StripAnsi(got); plain != command {
			t.Fatalf("plain PowerShell command = %q, want %q", plain, command)
		}
	}
	got := highlightPowerShellCommand(`Get-ChildItem -Path . -Filter *.go | Where-Object { $_.Length -gt 10 }`, theme)
	for _, want := range []string{
		theme.Fg("syntaxFunction", "Get-ChildItem"),
		theme.Fg("syntaxFunction", "Where-Object"),
		theme.Fg("syntaxVariable", "$_.Length"),
		theme.Fg("syntaxOperator", "-gt"),
		theme.Fg("syntaxNumber", "10"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("PowerShell command missing %q: %q", want, got)
		}
	}
	got = highlightPowerShellCommand(`$items = Get-Content -Path $env:TEMP\file.txt; $items | ForEach-Object { "$_!" }`, theme)
	for _, want := range []string{
		theme.Fg("syntaxVariable", "$items"),
		theme.Fg("syntaxFunction", "Get-Content"),
		theme.Fg("syntaxVariable", "$env:TEMP"),
		theme.Fg("syntaxFunction", "ForEach-Object"),
		theme.Fg("syntaxVariable", "$_"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("PowerShell variables missing %q: %q", want, got)
		}
	}
	got = highlightPowerShellCommand(`[Parameter(Mandatory=$true)] param([string]$Name)`, theme)
	for _, want := range []string{
		theme.Fg("syntaxType", "Parameter"),
		theme.Fg("syntaxVariable", "$true"),
		theme.Fg("syntaxKeyword", "param"),
		theme.Fg("syntaxType", "string"),
		theme.Fg("syntaxVariable", "$Name"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("PowerShell type/param missing %q: %q", want, got)
		}
	}
	got = highlightPowerShellCommand(`function Get-Thing { <# block #> Write-Host 'single' "double $x" }`, theme)
	for _, want := range []string{
		theme.Fg("syntaxKeyword", "function"),
		theme.Fg("syntaxFunction", "Get-Thing"),
		theme.Fg("syntaxComment", "<# block #>"),
		theme.Fg("syntaxFunction", "Write-Host"),
		theme.Fg("syntaxString", "'single'"),
		theme.Fg("syntaxVariable", "$x"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("PowerShell function/string missing %q: %q", want, got)
		}
	}
	got = highlightPowerShellCommand(`if ($true -and -not $false) { 1..10 | % { $_ * 2 } }`, theme)
	for _, want := range []string{
		theme.Fg("syntaxKeyword", "if"),
		theme.Fg("syntaxVariable", "$true"),
		theme.Fg("syntaxOperator", "-and"),
		theme.Fg("syntaxOperator", "-not"),
		theme.Fg("syntaxVariable", "$false"),
		theme.Fg("syntaxNumber", "1"),
		theme.Fg("syntaxNumber", "10"),
		theme.Fg("syntaxKeyword", "%"),
		theme.Fg("syntaxVariable", "$_"),
		theme.Fg("syntaxNumber", "2"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("PowerShell control missing %q: %q", want, got)
		}
	}
	got = highlightPowerShellCommand(`Get-Item .\script.ps1 2>&1`, theme)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Get-Item")) || !strings.Contains(got, theme.Fg("syntaxOperator", "2>&1")) {
		t.Fatalf("PowerShell redirection = %q", got)
	}
	got = highlightPowerShellCommand("Write-Host hi # comment", theme)
	if !strings.Contains(got, theme.Fg("syntaxComment", "# comment")) {
		t.Fatalf("PowerShell line comment = %q", got)
	}
	hereString := `Write-Host @"
hello $name
"@
Get-Item x`
	got = highlightPowerShellCommand(hereString, theme)
	if plain := coding.StripAnsi(got); plain != hereString {
		t.Fatalf("PowerShell here-string plain = %q", plain)
	}
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Write-Host")) ||
		!strings.Contains(got, theme.Fg("syntaxString", `@"`)) ||
		!strings.Contains(got, theme.Fg("syntaxVariable", "$name")) ||
		!strings.Contains(got, theme.Fg("syntaxFunction", "Get-Item")) {
		t.Fatalf("PowerShell here-string = %q", got)
	}
	got = highlightPowerShellCommand(`Write-Host 0x10 1.5 10kb`, theme)
	for _, want := range []string{theme.Fg("syntaxNumber", "0x10"), theme.Fg("syntaxNumber", "1.5"), theme.Fg("syntaxNumber", "10kb")} {
		if !strings.Contains(got, want) {
			t.Fatalf("PowerShell number missing %q: %q", want, got)
		}
	}
	got = highlightPowerShellCommand(`Write-Host 10mb 1.5MB 1.5fMB`, theme)
	for _, want := range []string{
		theme.Fg("syntaxNumber", "10mb"),
		theme.Fg("syntaxNumber", "1.5MB"),
		theme.Fg("syntaxNumber", "1.5fMB"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("PowerShell multiplier number missing %q: %q", want, got)
		}
	}
	got = highlightPowerShellCommand(`Write-Host 1uu 1.5u`, theme)
	for _, bad := range []string{"1uu", "1.5u"} {
		if strings.Contains(got, theme.Fg("syntaxNumber", bad)) {
			t.Fatalf("invalid PowerShell number suffix %q highlighted: %q", bad, got)
		}
	}
	got = highlightPowerShellCommand("Write-Host 'it''s' \"a\"\"b\" `u{7B}", theme)
	for _, want := range []string{theme.Fg("syntaxString", `'it''s'`), theme.Fg("syntaxString", `""`)} {
		if !strings.Contains(got, want) {
			t.Fatalf("PowerShell doubled quote missing %q: %q", want, got)
		}
	}
	singleHere := "Write-Host @'\nhello $name\n'@\nGet-Item x"
	got = highlightPowerShellCommand(singleHere, theme)
	if plain := coding.StripAnsi(got); plain != singleHere {
		t.Fatalf("PowerShell single here-string plain = %q", plain)
	}
	if strings.Contains(got, theme.Fg("syntaxVariable", "$name")) {
		t.Fatalf("single-quoted here-string expanded a variable: %q", got)
	}
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Get-Item")) {
		t.Fatalf("single here-string swallowed the next command: %q", got)
	}
	got = highlightPowerShellCommand(`Get-Item -?`, theme)
	if strings.Contains(got, theme.Fg("syntaxKeyword", "?")) {
		t.Fatalf("-? parameter was treated as the ? alias: %q", got)
	}
	got = highlightPowerShellCommand(`$items[$i] + $items[0]`, theme)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "$i")) || !strings.Contains(got, theme.Fg("syntaxNumber", "0")) ||
		strings.Contains(got, theme.Fg("syntaxType", "i")) {
		t.Fatalf("PowerShell index expression = %q", got)
	}
	got = highlightPowerShellCommand(`Get-Item foo?`, theme)
	if strings.Contains(got, theme.Fg("syntaxKeyword", "?")) {
		t.Fatalf("a trailing wildcard ? was treated as the alias: %q", got)
	}
	got = highlightPowerShellCommand(`5%2`, theme)
	if !strings.Contains(got, theme.Fg("syntaxOperator", "%")) {
		t.Fatalf("modulo percent was not an operator: %q", got)
	}
	for _, number := range []string{".5", "-.5", "+.5"} {
		got = highlightPowerShellCommand(number, theme)
		if !strings.Contains(got, theme.Fg("syntaxNumber", number)) {
			t.Fatalf("PowerShell decimal %q = %q", number, got)
		}
	}
	got = highlightPowerShellCommand(`Get-Item namespace`, theme)
	if strings.Contains(got, theme.Fg("syntaxKeyword", "namespace")) {
		t.Fatalf("namespace outside using was highlighted: %q", got)
	}
	got = highlightPowerShellCommand(`Write-Host function`, theme)
	if strings.Contains(got, theme.Fg("syntaxKeyword", "function")) {
		t.Fatalf("function outside line start was highlighted: %q", got)
	}
	got = highlightPowerShellCommand(`using namespace System`, theme)
	for _, want := range []string{
		theme.Fg("syntaxKeyword", "using"),
		theme.Fg("syntaxKeyword", "namespace"),
		theme.Fg("syntaxVariable", "System"),
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("using directive missing %q: %q", want, got)
		}
	}
	got = highlightPowerShellCommand(`[Parameter(Mandatory=$true)]`, theme)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "Mandatory")) {
		t.Fatalf("attribute parameter name was not highlighted: %q", got)
	}
	for _, expression := range []string{`1 - 2`, `-$x`, `-(1+2)`} {
		got = highlightPowerShellCommand(expression, theme)
		if !strings.Contains(got, theme.Fg("syntaxOperator", "-")) {
			t.Fatalf("PowerShell minus operator missing in %q: %q", expression, got)
		}
	}
	got = highlightPowerShellCommand(`-5`, theme)
	if !strings.Contains(got, theme.Fg("syntaxNumber", "-5")) {
		t.Fatalf("negative number = %q", got)
	}
	for _, text := range []string{`Get-Item class`, `Write-Host enum`} {
		got = highlightPowerShellCommand(text, theme)
		if strings.Contains(got, theme.Fg("syntaxKeyword", "class")) || strings.Contains(got, theme.Fg("syntaxKeyword", "enum")) {
			t.Fatalf("class/enum outside a class declaration was highlighted: %q", got)
		}
	}
	got = highlightPowerShellCommand(`class Foo`, theme)
	if !strings.Contains(got, theme.Fg("syntaxKeyword", "class")) || !strings.Contains(got, theme.Fg("syntaxFunction", "Foo")) {
		t.Fatalf("class declaration = %q", got)
	}
	for _, quoted := range []string{`Write-Host ‘hi’`, `Write-Host “hi”`} {
		got = highlightPowerShellCommand(quoted, theme)
		if plain := coding.StripAnsi(got); plain != quoted {
			t.Fatalf("smart quote plain = %q, want %q", plain, quoted)
		}
		if !strings.Contains(got, theme.Fg("syntaxString", strings.TrimPrefix(quoted, "Write-Host "))) {
			t.Fatalf("smart-quoted string = %q", got)
		}
	}
	got = highlightPowerShellCommand(`C:\tools\Where-Object foo`, theme)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Where-Object")) {
		t.Fatalf("path-prefixed reserved-verb cmdlet = %q", got)
	}
	got = highlightPowerShellCommand(`Get-Item -Path .`, theme)
	if !strings.Contains(got, theme.Fg("syntaxOperator", "-")) || !strings.Contains(got, "Path") {
		t.Fatalf("parameter dash = %q", got)
	}
	got = highlightPowerShellCommand(`Where-Object.ps1`, theme)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Where-Object")) || !strings.Contains(got, ".ps1") {
		t.Fatalf("reserved-verb suffix = %q", got)
	}
	got = highlightPowerShellCommand(`function global:Foo`, theme)
	if !strings.Contains(got, theme.Fg("syntaxKeyword", "global:")) || !strings.Contains(got, theme.Fg("syntaxFunction", "Foo")) {
		t.Fatalf("function scope prefix = %q", got)
	}
	got = highlightPowerShellCommand(`Where-Object-1`, theme)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Where-Object")) ||
		!strings.Contains(got, theme.Fg("syntaxOperator", "-")) || !strings.Contains(got, theme.Fg("syntaxNumber", "1")) {
		t.Fatalf("reserved-verb dash suffix = %q", got)
	}
	got = highlightPowerShellCommand(`Where-Object/Foo`, theme)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Where-Object")) {
		t.Fatalf("reserved-verb slash suffix = %q", got)
	}
	got = highlightPowerShellCommand(`1-2`, theme)
	if !strings.Contains(got, theme.Fg("syntaxOperator", "-")) || !strings.Contains(got, theme.Fg("syntaxNumber", "2")) ||
		strings.Contains(got, theme.Fg("syntaxNumber", "-2")) {
		t.Fatalf("binary minus after number = %q", got)
	}
	got = highlightPowerShellCommand(`1.0.0`, theme)
	if strings.Contains(got, theme.Fg("syntaxNumber", ".0")) || !strings.Contains(got, theme.Fg("syntaxNumber", "1.0")) {
		t.Fatalf("dotted numeric literal = %q", got)
	}
	got = highlightPowerShellCommand(`$x -eqé 2`, theme)
	if strings.Contains(got, theme.Fg("syntaxOperator", "-eq")) || !strings.Contains(got, theme.Fg("syntaxOperator", "-")) ||
		!strings.Contains(got, theme.Fg("syntaxNumber", "2")) {
		t.Fatalf("dash operator before unicode letter = %q", got)
	}
	got = highlightPowerShellCommand("$x😀", theme)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "$x")) || strings.Contains(got, theme.Fg("syntaxVariable", "$x😀")) {
		t.Fatalf("variable before unicode punctuation = %q", got)
	}
	got = highlightPowerShellCommand("x😀-eq 1", theme)
	if !strings.Contains(got, theme.Fg("syntaxOperator", "-eq")) {
		t.Fatalf("dash operator after unicode punctuation = %q", got)
	}
	got = highlightPowerShellCommand("x😀Where-Object", theme)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Where-Object")) {
		t.Fatalf("reserved cmdlet after unicode punctuation = %q", got)
	}
	for _, decrement := range []string{`$x--`, `--$x`} {
		got = highlightPowerShellCommand(decrement, theme)
		if strings.Count(got, theme.Fg("syntaxOperator", "-")) != 2 {
			t.Fatalf("decrement operator %q = %q", decrement, got)
		}
	}
	for _, assignment := range []string{`$x -= 1`, `$x-=1`} {
		got = highlightPowerShellCommand(assignment, theme)
		if strings.Count(got, theme.Fg("syntaxOperator", "-=")) != 1 ||
			strings.Contains(got, theme.Fg("syntaxOperator", "-")) {
			t.Fatalf("minus assignment operator %q = %q", assignment, got)
		}
	}
	got = highlightPowerShellCommand("function\nFoo { Write-Host }", theme)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Foo")) ||
		!strings.Contains(got, theme.Fg("syntaxFunction", "Write-Host")) {
		t.Fatalf("function name on next line = %q", got)
	}
	got = highlightPowerShellCommand("class\nFoo { }", theme)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "Foo")) {
		t.Fatalf("class name on next line = %q", got)
	}
	got = highlightPowerShellCommand(`{ "$(Write-Host "}")" }`, theme)
	if plain := coding.StripAnsi(got); plain != `{ "$(Write-Host "}")" }` {
		t.Fatalf("subexpression quote plain = %q", plain)
	}
	if strings.Count(got, theme.Fg("syntaxPunctuation", "}")) != 1 ||
		!strings.Contains(got, theme.Fg("syntaxString", `"}"`)) {
		t.Fatalf("closing brace inside quoted subexpression = %q", got)
	}
	deepPowerShell := strings.Repeat("{", 100) + "Get-Item" + strings.Repeat("}", 100)
	got = highlightPowerShellCommand(deepPowerShell, theme)
	if plain := coding.StripAnsi(got); plain != deepPowerShell {
		t.Fatalf("deep PowerShell plain = %q", plain)
	}
	if strings.Contains(got, theme.Fg("syntaxFunction", "Get-Item")) {
		t.Fatalf("PowerShell nesting was not bounded: %q", got)
	}
}

// D873: bash edge cases keep plain text and use the right scopes.
func TestShellCommandHighlighterHandlesBashEdgeCases(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	checkPlain := func(command string) string {
		t.Helper()
		got := highlightShellCommand(command, theme)
		if plain := coding.StripAnsi(got); plain != command {
			t.Fatalf("plain command = %q, want %q", plain, command)
		}
		return got
	}
	got := checkPlain(`echo \é`)
	if !strings.Contains(got, theme.Fg("syntaxString", `\é`)) {
		t.Fatalf("UTF-8 escape split: %q", got)
	}
	for _, command := range []string{`echo "$'x" && ls`, `echo "$" && ls`} {
		got = checkPlain(command)
		if !strings.Contains(got, theme.Fg("syntaxFunction", "ls")) {
			t.Fatalf("double-quoted $ construct swallowed the next command: %q", got)
		}
	}
	got = checkPlain(`echo ${X:-"}"}`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", `${X:-"}"}`)) {
		t.Fatalf("quoted brace in ${}: %q", got)
	}
	got = checkPlain(`echo $((1+(2)))`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", `$((1+(2)))`)) {
		t.Fatalf("nested arithmetic substitution: %q", got)
	}
	got = checkPlain(`>out cmd`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "out")) || !strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) {
		t.Fatalf("redirection target: %q", got)
	}
	got = checkPlain(`>$dir/file cmd`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "$dir")) || strings.Contains(got, theme.Fg("syntaxFunction", "/file")) ||
		!strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) {
		t.Fatalf("expanded redirection target: %q", got)
	}
	got = checkPlain(`>arr[$i]=x cmd`)
	if strings.Contains(got, theme.Fg("syntaxVariable", "arr[$i]")) || !strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) {
		t.Fatalf("assignment-shaped redirection target: %q", got)
	}
	got = checkPlain(`echo a 2>&1`)
	if !strings.Contains(got, theme.Fg("syntaxOperator", "2>&1")) || strings.Contains(got, theme.Fg("syntaxNumber", "2")) {
		t.Fatalf("fd redirection: %q", got)
	}
	got = checkPlain(`for x in a b; do echo $x; done`)
	if !strings.Contains(got, theme.Fg("syntaxKeyword", "in")) {
		t.Fatalf("for-in keyword: %q", got)
	}
	got = checkPlain(`case $x in a) echo one;; b) echo two;; esac`)
	if !strings.Contains(got, theme.Fg("syntaxKeyword", "esac")) || strings.Count(got, theme.Fg("syntaxFunction", "echo")) != 2 {
		t.Fatalf("case body: %q", got)
	}
	got = checkPlain(`case $x in a|b) echo one;; esac`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "b")) || !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
		t.Fatalf("case alternative pattern: %q", got)
	}
	for _, quoted := range []string{`case "$x" in a) echo one;; esac`, "case `echo x` in a) echo one;; esac", `case \x in a) echo one;; esac`} {
		got = checkPlain(quoted)
		if !strings.Contains(got, theme.Fg("syntaxKeyword", "in")) || !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
			t.Fatalf("quoted case word %q: %q", quoted, got)
		}
	}
	got = checkPlain(`case $x in (a) echo one;; esac`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "a")) || !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
		t.Fatalf("case parenthesized pattern: %q", got)
	}
	got = checkPlain(`case $x in a) case $y in b) echo inner;; esac;; esac`)
	if strings.Count(got, theme.Fg("syntaxKeyword", "esac")) != 2 || !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
		t.Fatalf("nested case: %q", got)
	}
	got = checkPlain(`echo $(case $x in a) echo one;; esac)`)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) || !strings.Contains(got, theme.Fg("syntaxKeyword", "esac")) {
		t.Fatalf("case inside substitution: %q", got)
	}
	got = checkPlain(`echo $(case x in a) echo esac;; esac)`)
	if strings.Count(got, theme.Fg("syntaxKeyword", "esac")) != 1 {
		t.Fatalf("esac argument in substitution: %q", got)
	}
	got = checkPlain("cat <<E\"O\"F\nbody\nEOF\necho done")
	if !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
		t.Fatalf("quoted heredoc delimiter with embedded quotes: %q", got)
	}
	got = checkPlain(`for ((i=0; i<10; i++)); do echo $i; done`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "i")) || strings.Contains(got, theme.Fg("syntaxFunction", "i++")) ||
		!strings.Contains(got, theme.Fg("syntaxVariable", "i")) || !strings.Contains(got, theme.Fg("syntaxOperator", "<")) ||
		!strings.Contains(got, theme.Fg("syntaxNumber", "10")) {
		t.Fatalf("for arithmetic: %q", got)
	}
	got = checkPlain(`((1+2))`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "1+2")) || !strings.Contains(got, theme.Fg("syntaxNumber", "1")) ||
		!strings.Contains(got, theme.Fg("syntaxNumber", "2")) || !strings.Contains(got, theme.Fg("syntaxOperator", "+")) {
		t.Fatalf("arithmetic command: %q", got)
	}
	got = checkPlain("echo ${X:-`echo }`}")
	if !strings.Contains(got, theme.Fg("syntaxVariable", "${X:-`echo }`}")) {
		t.Fatalf("backtick inside braces: %q", got)
	}
	got = checkPlain("echo $(( `echo )` + 1 ))")
	if !strings.Contains(got, theme.Fg("syntaxVariable", "$(( `echo )` + 1 ))")) {
		t.Fatalf("backtick inside arithmetic substitution: %q", got)
	}
	got = checkPlain("cat <<EOF\nhello $name\nEOF\nls")
	if !strings.Contains(got, theme.Fg("syntaxVariable", "$name")) || !strings.Contains(got, theme.Fg("syntaxFunction", "ls")) {
		t.Fatalf("unquoted heredoc: %q", got)
	}
	got = checkPlain("echo $(cat <<EOF\nfoo)\nEOF\n) && ls")
	if !strings.Contains(got, theme.Fg("syntaxFunction", "ls")) {
		t.Fatalf("heredoc inside substitution: %q", got)
	}
	got = checkPlain(`echo $(if true; then case x in a) echo one;; esac; fi)`)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) || !strings.Contains(got, theme.Fg("syntaxKeyword", "esac")) {
		t.Fatalf("case after then inside substitution: %q", got)
	}
	got = checkPlain(`echo >&2`)
	if !strings.Contains(got, theme.Fg("syntaxOperator", ">&2")) || strings.Contains(got, theme.Fg("syntaxNumber", "2")) {
		t.Fatalf("fd dup redirection: %q", got)
	}
	got = checkPlain(`>&2 cmd`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "2")) || !strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) {
		t.Fatalf("leading fd dup redirection: %q", got)
	}
	got = checkPlain(`arr=(one two)`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "one")) || !strings.Contains(got, theme.Fg("syntaxVariable", "arr")) {
		t.Fatalf("array assignment: %q", got)
	}
	got = checkPlain(`declare arr=(one) cmd`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) {
		t.Fatalf("argument after declare array assignment: %q", got)
	}
	got = checkPlain(`arr=(one) cmd`)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) {
		t.Fatalf("command after array assignment: %q", got)
	}
	got = checkPlain(`declare arr[$i]=(one) cmd`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "one")) || strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) ||
		!strings.Contains(got, theme.Fg("syntaxVariable", "arr[$i]")) {
		t.Fatalf("declare variable-indexed array assignment: %q", got)
	}
	got = checkPlain(`local arr[$i]=x cmd`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "arr[$i]")) || strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) {
		t.Fatalf("local variable-indexed assignment: %q", got)
	}
	got = checkPlain(`export FOO=bar`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "FOO")) || !strings.Contains(got, theme.Fg("syntaxOperator", "=")) {
		t.Fatalf("declaration assignment: %q", got)
	}
	got = checkPlain(`declare FOO`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "FOO")) {
		t.Fatalf("declaration name: %q", got)
	}
	got = checkPlain(`declare arr[$i]`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "arr[$i]")) {
		t.Fatalf("declaration indexed name: %q", got)
	}
	got = checkPlain("case x in\n  a)\n    echo hi\n    ;;\nesac")
	if strings.Contains(got, theme.Fg("syntaxFunction", "a")) ||
		!strings.Contains(got, theme.Fg("syntaxFunction", "echo")) ||
		!strings.Contains(got, theme.Fg("syntaxKeyword", "esac")) {
		t.Fatalf("multiline case pattern: %q", got)
	}
	got = checkPlain("case x in\n  case) echo hi ;;\nesac")
	if strings.Count(got, theme.Fg("syntaxKeyword", "case")) != 1 ||
		!strings.Contains(got, theme.Fg("syntaxKeyword", "esac")) {
		t.Fatalf("case word as multiline pattern: %q", got)
	}
	got = checkPlain(`time -p echo hi`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "-p")) ||
		!strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
		t.Fatalf("time option before command: %q", got)
	}
	got = checkPlain(`arr=(<(echo }))`)
	if !strings.Contains(got, theme.Fg("syntaxPunctuation", "<(")) ||
		!strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
		t.Fatalf("process substitution inside array: %q", got)
	}
	got = checkPlain(`echo ${x:-<(echo })}`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", `${x:-<(echo })}`)) {
		t.Fatalf("process substitution inside brace expansion: %q", got)
	}
	got = checkPlain(`echo $(echo "$(echo ")")")`)
	opIdx := strings.Index(got, theme.Fg("syntaxOperator", ")"))
	strIdx := strings.Index(got, theme.Fg("syntaxString", ")"))
	if opIdx < 0 || strIdx < 0 || opIdx < strIdx {
		t.Fatalf("quoted subexpression inside substitution: %q", got)
	}
	got = checkPlain(`echo $(case x in a) echo a;& b) echo b;; esac)`)
	if !strings.Contains(got, theme.Fg("syntaxKeyword", "esac")) ||
		strings.Count(got, theme.Fg("syntaxFunction", "echo")) != 3 {
		t.Fatalf("case fallthrough inside substitution: %q", got)
	}
	got = checkPlain(`echo $(case x in a) echo a;;& b) echo b;; esac)`)
	if !strings.Contains(got, theme.Fg("syntaxKeyword", "esac")) ||
		strings.Count(got, theme.Fg("syntaxFunction", "echo")) != 3 {
		t.Fatalf("case continue inside substitution: %q", got)
	}
	got = checkPlain(`echo <(ls) >(cat)`)
	if !strings.Contains(got, theme.Fg("syntaxPunctuation", "<(")) ||
		!strings.Contains(got, theme.Fg("syntaxPunctuation", ">(")) ||
		strings.Count(got, theme.Fg("syntaxFunction", "ls")) != 1 ||
		strings.Count(got, theme.Fg("syntaxFunction", "cat")) != 1 {
		t.Fatalf("process substitution: %q", got)
	}
	got = checkPlain(`case x in a) echo a;& b) echo b;; esac`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "b")) ||
		strings.Count(got, theme.Fg("syntaxFunction", "echo")) != 2 ||
		!strings.Contains(got, theme.Fg("syntaxOperator", ";&")) {
		t.Fatalf("case fallthrough terminator: %q", got)
	}
	got = checkPlain(`case x in a) echo a;;& b) echo b;; esac`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "b")) ||
		strings.Count(got, theme.Fg("syntaxFunction", "echo")) != 2 ||
		!strings.Contains(got, theme.Fg("syntaxOperator", ";;&")) {
		t.Fatalf("case continue terminator: %q", got)
	}
	got = checkPlain("for x\ndo echo in; done")
	if strings.Contains(got, theme.Fg("syntaxKeyword", "in")) {
		t.Fatalf("in keyword leaked after for without in: %q", got)
	}
	got = checkPlain(`echo > =x`)
	if strings.Contains(got, theme.Fg("syntaxOperator", "=")) || !strings.Contains(got, "=x") {
		t.Fatalf("redirection target starting with equals: %q", got)
	}
	got = checkPlain(`echo > {`)
	if strings.Contains(got, theme.Fg("syntaxPunctuation", "{")) {
		t.Fatalf("redirection target opening brace: %q", got)
	}
	got = checkPlain(`echo > }`)
	if strings.Contains(got, theme.Fg("syntaxPunctuation", "}")) {
		t.Fatalf("redirection target closing brace: %q", got)
	}
	got = checkPlain(`arr[0]=x`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "arr[0]")) || !strings.Contains(got, theme.Fg("syntaxOperator", "=")) {
		t.Fatalf("indexed assignment: %q", got)
	}
	for _, command := range []string{`$cmd arg`, `$(echo hi) arg`, "`echo hi` arg", `"$cmd" arg`, `\cmd arg`} {
		got = checkPlain(command)
		if strings.Contains(got, theme.Fg("syntaxFunction", "arg")) {
			t.Fatalf("argument after dynamic command %q: %q", command, got)
		}
	}
	got = checkPlain(`arr[$i]=x`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "arr[$i]")) || !strings.Contains(got, theme.Fg("syntaxOperator", "=")) {
		t.Fatalf("variable-indexed assignment: %q", got)
	}
	got = checkPlain(`arr[${i}]=x`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "arr[${i}]")) {
		t.Fatalf("braced-indexed assignment: %q", got)
	}
	got = checkPlain(`FOO={a,b} cmd`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "a,b")) || !strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) {
		t.Fatalf("brace expansion assignment: %q", got)
	}
	got = checkPlain(`echo {a,b}`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "a,b")) {
		t.Fatalf("brace expansion argument: %q", got)
	}
	got = checkPlain(`{ echo; }`)
	if !strings.Contains(got, theme.Fg("syntaxFunction", "echo")) {
		t.Fatalf("brace group: %q", got)
	}
	got = checkPlain(`echo { foo`)
	if strings.Contains(got, theme.Fg("syntaxFunction", "foo")) {
		t.Fatalf("brace argument: %q", got)
	}
	for _, assignment := range []string{`FOO=$dir/file cmd`, `FOO="a b"suffix cmd`, `arr[$i]=$dir/file cmd`} {
		got = checkPlain(assignment)
		if !strings.Contains(got, theme.Fg("syntaxFunction", "cmd")) ||
			strings.Contains(got, theme.Fg("syntaxFunction", "file")) ||
			strings.Contains(got, theme.Fg("syntaxFunction", "suffix")) {
			t.Fatalf("assignment value %q: %q", assignment, got)
		}
	}
	got = checkPlain("echo `cat <<EOF\nfoo`\nEOF\n` && ls")
	if !strings.Contains(got, theme.Fg("syntaxFunction", "cat")) || !strings.Contains(got, theme.Fg("syntaxFunction", "ls")) ||
		strings.Contains(got, theme.Fg("syntaxFunction", "EOF")) || !strings.Contains(got, theme.Fg("syntaxString", "EOF")) {
		t.Fatalf("backtick heredoc: %q", got)
	}
	got = checkPlain("echo `echo \"<<\"` && echo '`'")
	if strings.Count(got, theme.Fg("syntaxOperator", "`")) != 2 || !strings.Contains(got, theme.Fg("syntaxString", "'`'")) {
		t.Fatalf("quoted heredoc marker inside backticks: %q", got)
	}
	got = checkPlain("echo `echo '\\`'`")
	if strings.Count(got, theme.Fg("syntaxOperator", "`")) != 2 || !strings.Contains(got, theme.Fg("syntaxString", "'\\`'")) {
		t.Fatalf("escaped backtick inside single quote: %q", got)
	}
	got = checkPlain(`echo $(( ${X:-)} + 1 ))`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "$(( ${X:-)} + 1 ))")) {
		t.Fatalf("parameter expansion inside arithmetic substitution: %q", got)
	}
	got = checkPlain(`echo $(( $(case x in a) echo 1;; esac) + 1 ))`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", "$(( $(case x in a) echo 1;; esac) + 1 ))")) {
		t.Fatalf("command substitution inside arithmetic: %q", got)
	}
	got = checkPlain("echo $(echo $(# )\n))")
	if strings.Count(got, theme.Fg("syntaxOperator", ")")) != 2 {
		t.Fatalf("comment after nested command substitution: %q", got)
	}
	got = checkPlain(`echo ${X:-$(echo })}`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", `${X:-$(echo })}`)) {
		t.Fatalf("command substitution inside braces: %q", got)
	}
	got = checkPlain(`arr=( ${X:-)} two )`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", `${X:-)}`)) {
		t.Fatalf("parameter expansion inside array: %q", got)
	}
	got = checkPlain("arr=(one # )\n two)")
	if strings.Contains(got, theme.Fg("syntaxFunction", "two")) ||
		strings.Count(got, theme.Fg("syntaxPunctuation", ")")) != 1 {
		t.Fatalf("comment inside array: %q", got)
	}
	got = checkPlain("echo `echo \\`")
	if strings.Count(got, theme.Fg("syntaxOperator", "`")) != 1 {
		t.Fatalf("escaped closing backtick: %q", got)
	}
	got = checkPlain(`echo $(echo ${X:-)})`)
	if !strings.Contains(got, theme.Fg("syntaxVariable", `${X:-)}`)) || strings.Count(got, theme.Fg("syntaxOperator", "$(")) != 1 {
		t.Fatalf("parameter expansion inside command substitution: %q", got)
	}
	deep := strings.Repeat("$(", 100) + "echo" + strings.Repeat(")", 100)
	_ = checkPlain(deep)
}

// Upstream search/ls result renderers show every line when expanded
// (`maxLines = options.expanded ? lines.length : N`).
func TestFormatSearchResultExpandedShowsAllLines(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	var lines []string
	for i := range 25 {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	result := &SortToolResultContent{Content: []ToolResultContent{{Type: "text", Text: strings.Join(lines, "\n")}}}
	got := formatSearchResult(result, ToolRenderResultOptions{Expanded: true}, theme, false, 15)
	if want := "\n" + strings.Join(lines, "\n"); coding.StripAnsi(got) != want {
		t.Fatalf("expanded result = %q, want every line %q", coding.StripAnsi(got), want)
	}
}

// A known language in a read preview is syntax highlighted (D231),
// with the source preserved after the ANSI is stripped.
func TestFormatReadResultHighlightsKnownLanguage(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	SetTrueColorSupport(true)
	InitTheme("dark", false)
	theme := ActiveTheme()
	result := &SortToolResultContent{Content: []ToolResultContent{{Type: "text", Text: "func answer() int { return 42 }"}}}

	got := formatReadResult(map[string]any{"path": "answer.go"}, result,
		ToolRenderResultOptions{Expanded: true}, theme, false, false)
	if !strings.Contains(coding.StripAnsi(got), "func answer() int { return 42 }") {
		t.Fatalf("read result lost source text: %q", got)
	}
	if want := theme.Fg("syntaxKeyword", "func"); !strings.Contains(got, want) {
		t.Fatalf("read result missing keyword color: %q", got)
	}
	if want := theme.Fg("syntaxNumber", "42"); !strings.Contains(got, want) {
		t.Fatalf("read result missing number color: %q", got)
	}
}

// Upstream uses truncation.maxLines (falling back to DEFAULT_MAX_LINES) in the
// read line-limit notice.
func TestFormatReadResultUsesTruncationMaxLines(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	result := &SortToolResultContent{
		Content: []ToolResultContent{{Type: "text", Text: "a\nb\nc"}},
		Details: &coding.ReadToolDetails{Truncation: &coding.TruncationResult{
			Truncated: true, TruncatedBy: "lines", OutputLines: 5, TotalLines: 100, MaxLines: 5,
		}},
	}
	got := formatReadResult(map[string]any{"path": "x.txt"}, result, ToolRenderResultOptions{Expanded: true}, theme, false, false)
	if !strings.Contains(got, "(5 line limit)") {
		t.Fatalf("read truncation = %q; want 5 line limit", got)
	}
}

// Upstream uses truncation.maxBytes (falling back to DEFAULT_MAX_BYTES) in the
// read byte-limit notices.
func TestFormatReadResultUsesTruncationMaxBytes(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	options := ToolRenderResultOptions{Expanded: true}

	byteLimited := &SortToolResultContent{
		Content: []ToolResultContent{{Type: "text", Text: "a\nb\nc"}},
		Details: &coding.ReadToolDetails{Truncation: &coding.TruncationResult{
			Truncated: true, TruncatedBy: "bytes", OutputLines: 3, TotalLines: 100, MaxBytes: 1234,
		}},
	}
	if got := formatReadResult(map[string]any{"path": "x.txt"}, byteLimited, options, theme, false, false); !strings.Contains(got, coding.FormatSize(1234)+" limit") {
		t.Fatalf("byte truncation = %q; want %s limit", got, coding.FormatSize(1234))
	}

	firstLine := &SortToolResultContent{
		Content: []ToolResultContent{{Type: "text", Text: "a"}},
		Details: &coding.ReadToolDetails{Truncation: &coding.TruncationResult{
			Truncated: true, FirstLineExceedsLimit: true, MaxBytes: 1234,
		}},
	}
	if got := formatReadResult(map[string]any{"path": "x.txt"}, firstLine, options, theme, false, false); !strings.Contains(got, "First line exceeds "+coding.FormatSize(1234)) {
		t.Fatalf("first-line truncation = %q; want %s", got, coding.FormatSize(1234))
	}
}

// Live and replayed tool results carry their details as JSON, not as the typed
// grep/find/ls structs; upstream reads `result.details?.matchLimitReached` and
// friends through dynamic JS objects, so the renderers must decode the raw
// details before formatting the truncation notice.
func TestSearchAndLsRenderersDecodeRawTruncationDetails(t *testing.T) {
	theme := newRendererTestTheme(t)
	cases := []struct {
		name    string
		details string
		want    string
	}{
		{"grep", `{"matchLimitReached":5,"truncation":{"truncated":true,"maxBytes":1024},"linesTruncated":true}`,
			"[Truncated: 5 matches limit, 1.0KB limit, some lines truncated]"},
		{"find", `{"resultLimitReached":3,"truncation":{"truncated":true,"maxBytes":2048}}`,
			"[Truncated: 3 results limit, 2.0KB limit]"},
		{"ls", `{"entryLimitReached":7,"truncation":{"truncated":true,"maxBytes":1024}}`,
			"[Truncated: 7 entries limit, 1.0KB limit]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := &SortToolResultContent{
				Content: []ToolResultContent{{Type: "text", Text: "line"}},
				Details: json.RawMessage(tc.details),
			}
			if got := renderResult(tc.name, result, false, theme); !strings.Contains(got, tc.want) {
				t.Fatalf("%s render = %q; want %q", tc.name, got, tc.want)
			}
		})
	}
}

// Upstream guards the limit warnings with truthiness (`if (resultLimit)`), so a
// zero limit is not reported.
func TestTruncationWarningsSkipZeroLimits(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	zero := 0.0

	findResult := &SortToolResultContent{Content: []ToolResultContent{{Type: "text", Text: "a"}},
		Details: &coding.FindToolDetails{ResultLimitReached: &zero}}
	if got := formatSearchResult(findResult, ToolRenderResultOptions{}, theme, false, 20); strings.Contains(got, "results limit") {
		t.Fatalf("find zero limit = %q", got)
	}

	lsResult := &SortToolResultContent{Details: &coding.LsToolDetails{EntryLimitReached: &zero}}
	if got := truncationSuffix(lsResult.Details, theme); strings.Contains(got, "entries limit") {
		t.Fatalf("ls zero limit = %q", got)
	}

	grepResult := &SortToolResultContent{Content: []ToolResultContent{{Type: "text", Text: "a"}},
		Details: &coding.GrepToolDetails{MatchLimitReached: &zero}}
	if got := formatSearchResult(grepResult, ToolRenderResultOptions{}, theme, false, 15); strings.Contains(got, "matches limit") {
		t.Fatalf("grep zero limit = %q", got)
	}
}

// Upstream's edit error text maps every text block (`c.text || ""`) and joins
// them, so an empty text block still contributes its separator newline.
func TestFormatEditResultKeepsEmptyTextBlocks(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	result := &SortToolResultContent{Content: []ToolResultContent{
		{Type: "text", Text: ""},
		{Type: "text", Text: "boom"},
	}, IsError: true}
	got := coding.StripAnsi(formatEditResult(&editRenderArgs{Path: "x.txt"}, nil, result, theme, true))
	if got != "\nboom" {
		t.Fatalf("edit error = %q; want %q", got, "\nboom")
	}
}

// Upstream's edit preview reports the Node error code, not the Go error text.
func TestComputeEditsPreviewReportsNodeErrorCode(t *testing.T) {
	dir := t.TempDir()
	preview := computeEditsPreview(filepath.Join(dir, "gone.txt"), []coding.Edit{{OldText: "a", NewText: "b"}}, dir)
	if preview == nil || !strings.Contains(preview.Error, "Error code: ENOENT.") {
		t.Fatalf("missing preview = %+v", preview)
	}
}

// Upstream checks access first (wrapping its failure) and lets the read error
// propagate raw, so a directory reports the read error rather than the wrapper.
func TestComputeEditsPreviewDirectoryReportsRawError(t *testing.T) {
	dir := t.TempDir()
	preview := computeEditsPreview(dir, []coding.Edit{{OldText: "a", NewText: "b"}}, filepath.Dir(dir))
	if preview == nil || preview.Error == "" {
		t.Fatalf("directory preview = %+v", preview)
	}
	if strings.Contains(preview.Error, "Could not edit file") {
		t.Fatalf("directory preview wrapped the read error: %q", preview.Error)
	}
}

// Upstream's write error text maps every text block (`c.text || ""`) and joins
// them, so an empty text block still contributes its separator newline.
func TestFormatWriteResultKeepsEmptyTextBlocks(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	result := &SortToolResultContent{Content: []ToolResultContent{
		{Type: "text", Text: ""},
		{Type: "text", Text: "boom"},
	}}
	got := coding.StripAnsi(formatWriteResult(result, true, theme))
	if got != "\n\nboom" {
		t.Fatalf("write error = %q; want \\n\\nboom", got)
	}
}

// pi v1.5.0 render-utils.ts shortenPath uses shortenHomePath: only a path inside
// home is shortened, so a sibling that shares the prefix stays intact.
func TestShortenPathRequiresHomeContainment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	inside := filepath.Join(home, "proj", "a.txt")
	if got := ShortenPath(inside); got != "~"+string(filepath.Separator)+filepath.Join("proj", "a.txt") {
		t.Fatalf("inside = %q", got)
	}
	sibling := filepath.Join(home+"2", "a.txt")
	if got := ShortenPath(sibling); got != sibling {
		t.Fatalf("sibling = %q", got)
	}
}

// The session stores a tool's details as the JSON the tool returned
// (sortToolResultFromAgent), so the read renderer must decode that shape the way
// the other renderers do; pi v1.5.2 (b4afdddf) tools/renderers/read.ts reads
// details.truncation whatever the carrier is.
func TestFormatReadResultReadsTheDetailsTheSessionStores(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	result := &SortToolResultContent{
		Content: []ToolResultContent{{Type: "text", Text: "a\nb"}},
		Details: json.RawMessage(`{"truncation":{"truncated":true,"truncatedBy":"lines","outputLines":5,"totalLines":100,"maxLines":5}}`),
	}
	got := formatReadResult(map[string]any{"path": "x.txt"}, result, ToolRenderResultOptions{Expanded: true}, theme, false, false)
	if !strings.Contains(got, "5 line limit") {
		t.Fatalf("read truncation = %q; want the line-limit notice", got)
	}
}

// pi v1.5.2 (b4afdddf) tools/renderers/read.ts builds the compact row's hint
// with keyText, not keyDisplayText, so the key keeps its configured casing.
func TestCompactReadCallKeepsTheConfiguredKeyCasing(t *testing.T) {
	useBuiltinPierThemeForTest(t)
	InitTheme("dark", false)
	theme := ActiveTheme()
	previous := tui.GetKeybindings()
	tui.SetKeybindings(NewAppKeybindingsManager(nil, "").KeybindingsManager)
	defer tui.SetKeybindings(previous)

	got := coding.StripAnsi(formatCompactReadCall(
		compactReadClassification{kind: "resource", label: "AGENTS.md"},
		map[string]any{"path": "AGENTS.md"}, theme))
	want := "(" + KeyText("app.tools.expand") + " to expand)"
	if !strings.Contains(got, want) {
		t.Fatalf("compact read hint = %q, want %q", got, want)
	}
}

func TestEditToolHeaderPrefersFilePathOverPath(t *testing.T) {
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	InitTheme("dark", false)

	component := NewToolExecutionComponent("edit", "call-1", map[string]any{
		"path":      "/tmp/fallback.txt",
		"file_path": "/tmp/preferred.txt",
		"edits": []any{map[string]any{
			"oldText": "old",
			"newText": "new",
		}},
	}, ToolExecutionOptions{}, &editRenderers, nil, "/tmp")

	got := strings.Join(component.Render(80), "\n")
	if !strings.Contains(got, "preferred.txt") {
		t.Fatalf("edit header %q does not show file_path", got)
	}
	if strings.Contains(got, "fallback.txt") {
		t.Fatalf("edit header %q shows path instead of file_path", got)
	}
}
