package coding

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dat267/pier/ai"
)

// Port of utils/shell.ts (shell resolution and binary-output sanitizing).

// ShellConfig describes how to invoke a shell.
type ShellConfig struct {
	Shell string
	Args  []string
	// CommandTransport is "argv" (default) or "stdin".
	CommandTransport string
}

// PowerShellArgs are the PowerShell invocation arguments.
var PowerShellArgs = []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command"}

// isLegacyWslBashPath detects the System32 bash.exe stub that needs stdin
// transport. The stub lives in the configured Windows directory, which need not
// be C:\Windows, so %SystemRoot% decides when it is set and the conventional
// location only applies when it is unknown (upstream v1.4.0 61060ddf8).
func isLegacyWslBashPath(path string) bool {
	normalized := strings.ToLower(normalizeWindowsPath(path))
	const launcher = `\bash.exe`
	if !strings.HasSuffix(normalized, launcher) {
		return false
	}
	// A drive letter, so a relative or UNC path cannot match.
	if !hasDrivePrefix(normalized) {
		return false
	}
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		if !hasDrivePrefix(systemRoot) {
			return false
		}
		root := strings.TrimSuffix(strings.ToLower(normalizeWindowsPath(systemRoot)), `\`)
		for _, directory := range []string{"system32", "sysnative"} {
			if normalized == root+`\`+directory+launcher {
				return true
			}
		}
		return false
	}
	drive := normalized[:2]
	for _, directory := range []string{"system32", "sysnative"} {
		if normalized == drive+`\windows\`+directory+launcher {
			return true
		}
	}
	return false
}

// hasDrivePrefix reports whether path starts with a drive letter and a
// separator (upstream's `^[a-z]:[\\/]` guard).
func hasDrivePrefix(path string) bool {
	if len(path) < 3 || path[1] != ':' {
		return false
	}
	letter := path[0]
	if letter >= 'A' && letter <= 'Z' {
		letter |= 32
	}
	return letter >= 'a' && letter <= 'z' && (path[2] == '\\' || path[2] == '/')
}

// normalizeWindowsPath normalizes a path the way Node's win32.normalize does for
// the shapes isLegacyWslBashPath compares: separators, duplicate separators, "."
// and ".." segments, a trailing separator, and a relative path staying relative.
// The drive prefix and the case are preserved. It is not a full port: a bare ".."
// that pops past the start, a lone "." and a \\?\ device prefix are normalized
// differently, and none of them can end with the launcher suffix the predicate
// requires, so they never reach a comparison.
func normalizeWindowsPath(path string) string {
	// Node keeps one trailing separator (win32.normalize("C:\\dir\\") ends with
	// one), and isLegacyWslBashPath compares whole paths, so dropping it made a
	// launcher path with a trailing separator match as if it had none.
	trailingSeparator := strings.HasSuffix(path, `\`) || strings.HasSuffix(path, "/")
	path = strings.ReplaceAll(path, "/", `\`)
	drive := ""
	if len(path) >= 2 && path[1] == ':' {
		drive = path[:2]
		path = path[2:]
	}
	// A separator right after the drive (or at the start) makes the path rooted;
	// Node collapses a UNC prefix's doubled separator to one.
	rooted := strings.HasPrefix(path, `\`)
	var parts []string
	for part := range strings.SplitSeq(path, `\`) {
		switch part {
		case "", ".":
			continue
		case "..":
			if len(parts) > 0 {
				parts = parts[:len(parts)-1]
			}
			continue
		}
		parts = append(parts, part)
	}
	// Only a drive-absolute or rooted path gets a leading separator: Node keeps a
	// relative path relative, so prefixing one turned it into a rooted path.
	prefix := ""
	switch {
	case drive != "":
		prefix = drive + `\`
	case rooted:
		prefix = `\`
	}
	if len(parts) == 0 {
		if prefix == "" {
			return "."
		}
		return prefix
	}
	normalized := prefix + strings.Join(parts, `\`)
	if trailingSeparator {
		normalized += `\`
	}
	return normalized
}

// shellPathExists reports whether a shell candidate is runnable (upstream
// shellPathExists). Go's os.Stat resolves execution aliases, so the Node-specific
// existsSync workaround (#36790) has no counterpart here.
func shellPathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ShellCommandEnvVar carries the command when CommandTransport is "env".
const ShellCommandEnvVar = "PI_BASH_COMMAND"

// windowsEnvCommandRunner runs the command from ShellCommandEnvVar. It fails when
// the variable is missing, so a caller that still appends the command to args
// errors instead of running nothing. `unset` shares the command's first line so
// $LINENO and error line numbers match `bash -c`, and `--` keeps a command that
// starts with "-" from reading as an eval option.
const windowsEnvCommandRunner = `: "${PI_BASH_COMMAND?pi: the command was not passed in PI_BASH_COMMAND}"; eval -- "unset PI_BASH_COMMAND; $PI_BASH_COMMAND"`

func bashShellConfig(shell string) ShellConfig {
	return bashShellConfigFor(runtime.GOOS, shell)
}

// bashShellConfigFor is bashShellConfig with the platform passed in, so the
// Windows arms are reachable from a test on any host.
func bashShellConfigFor(goos string, shell string) ShellConfig {
	if isLegacyWslBashPath(shell) {
		return ShellConfig{Shell: shell, Args: []string{"-s"}, CommandTransport: "stdin"}
	}
	if isWindowsBashPath(goos, shell) {
		return ShellConfig{Shell: shell, Args: []string{"-c", windowsEnvCommandRunner}, CommandTransport: "env"}
	}
	return ShellConfig{Shell: shell, Args: []string{"-c"}}
}

// prepareShellCommand fills in the argv, stdin and environment for one shell
// invocation. The command reaches the shell by exactly one route: appended to
// argv (the default), written to stdin, or set in ShellCommandEnvVar. Routing all
// three callers through this keeps the env arm from being forgotten, which is how
// a Windows bash would silently run only part of a command (D788).
//
// The returned stdin reader is nil unless the command goes there. env is extended,
// not replaced: the caller's environment is preserved and only the command
// variable is added.
func prepareShellCommand(config ShellConfig, command string, env []string) (args []string, stdin *strings.Reader, envOut []string) {
	args = append([]string{}, config.Args...)
	envOut = env
	switch config.CommandTransport {
	case "stdin":
		stdin = strings.NewReader(command)
	case "env":
		envOut = append(append([]string{}, env...), ShellCommandEnvVar+"="+command)
	default:
		args = append(args, command)
	}
	return args, stdin, envOut
}

// isWindowsBashPath reports whether path is a Windows bash that reads its command
// line through the Cygwin runtime: Git Bash, MSYS2 or Cygwin. That runtime cuts a
// quoted argument at about 8 KB and splits an unquoted one at newlines, so a
// `bash -c <command>` from a native parent can run only part of the command and
// still exit 0 (#12340, pi v1.8.0 4b9d057f0). Such a shell takes the command from
// ShellCommandEnvVar instead.
//
// Launchers under WindowsApps (the `bash.exe` alias and its package directories)
// start WSL, which does not receive Windows environment variables, so they keep
// argv. Any other shell, and any other platform, keeps argv.
func isWindowsBashPath(goos string, path string) bool {
	if goos != "windows" || path == "" {
		return false
	}
	segments := strings.Split(strings.ToLower(normalizeWindowsPath(path)), `\`)
	name := segments[len(segments)-1]
	if name != "bash.exe" && name != "bash" {
		return false
	}
	return !slices.Contains(segments[:len(segments)-1], "windowsapps")
}

// findExecutableOnPath resolves an executable the way upstream does: `where`
// on Windows (verifying the file exists) and `which` elsewhere. Upstream bounds
// the lookup with a 5s spawnSync timeout; shellLookupTimeout carries it.
var shellLookupTimeout = 5 * time.Second

// firstOutputLine is upstream's `stdout.trim().split(/\r?\n/)[0]`.
func firstOutputLine(output []byte) string {
	line, _, _ := strings.Cut(ai.JSTrim(DecodeUTF8WithReplacement(output)), "\n")
	return strings.TrimSuffix(line, "\r")
}

// shellLookupCommand builds a bounded helper invocation (the PATH lookup, or
// `git var GIT_SHELL_PATH`) and keeps its console window hidden, like the
// reference's `windowsHide: true` spawnSync (utils/shell.ts). GetShellConfig
// runs one or two of them per shell command.
//
// The budget is enforced on the clock, not only by the context: `which` is a
// shell script on many systems, so it can exit at once and leave a descendant
// holding stdout, and `Output` then waits for that pipe to close instead of for
// the timeout (D733). WaitDelay bounds an exited child's unclosed pipes, and
// utils/shell.ts:66 aborts at the same 5 s whatever the child does.
func shellLookupCommand(ctx context.Context, tool string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.WaitDelay = shellLookupTimeout
	hideHelperWindow(cmd)
	return cmd
}

func findExecutableOnPath(executable string) string {
	ctx, cancel := context.WithTimeout(context.Background(), shellLookupTimeout)
	defer cancel()
	if runtime.GOOS == "windows" {
		output, err := shellLookupCommand(ctx, "where", executable).Output()
		if err != nil {
			return ""
		}
		// Upstream checks only the first `where` match and rejects it when the
		// file does not exist.
		first := firstOutputLine(output)
		if first != "" {
			if _, err := os.Stat(first); err == nil {
				return first
			}
		}
		return ""
	}
	output, err := shellLookupCommand(ctx, "which", executable).Output()
	if err != nil {
		return ""
	}
	return firstOutputLine(output)
}

// GetShellConfig resolves the bash shell configuration (upstream
// getShellConfig).
func GetShellConfig(customShellPath string) (ShellConfig, error) {
	if customShellPath != "" {
		if shellPathExists(customShellPath) {
			return bashShellConfig(customShellPath), nil
		}
		return ShellConfig{}, fmt.Errorf("Custom shell path not found: %s", customShellPath)
	}

	if runtime.GOOS == "windows" {
		return windowsBashShell(os.Getenv, findExecutableOnPath, shellPathExists, gitShellPathOf)
	}

	if shellPathExists("/bin/bash") {
		return bashShellConfig("/bin/bash"), nil
	}
	if bashOnPath := findExecutableOnPath("bash"); bashOnPath != "" {
		return bashShellConfig(bashOnPath), nil
	}
	return ShellConfig{Shell: "sh", Args: []string{"-c"}}, nil
}

// windowsBashShell is the Windows search order (upstream getShellConfig steps
// 2-4): the two Program Files installations, then the Git Bash that belongs to
// the git.exe on PATH, then bash.exe on PATH. The git.exe step exists because
// the generic lookup usually finds the WSL launcher in System32 first.
func windowsBashShell(getenv func(string) string, findOnPath func(string) string, exists func(string) bool, gitShellPath func(string) string) (ShellConfig, error) {
	var paths []string
	if programFiles := getenv("ProgramFiles"); programFiles != "" {
		paths = append(paths, programFiles+`\Git\bin\bash.exe`)
	}
	if programFilesX86 := getenv("ProgramFiles(x86)"); programFilesX86 != "" {
		paths = append(paths, programFilesX86+`\Git\bin\bash.exe`)
	}
	for _, path := range paths {
		if exists(path) {
			return bashShellConfig(path), nil
		}
	}
	if gitBash := findGitBashOfGitOnPath(findOnPath, gitShellPath, exists); gitBash != "" {
		return bashShellConfig(gitBash), nil
	}
	if bashOnPath := findOnPath("bash.exe"); bashOnPath != "" {
		return bashShellConfig(bashOnPath), nil
	}
	return ShellConfig{}, errors.New(noBashShellFoundMessage(paths))
}

// gitForWindowsShellSuffix is where a Git for Windows installation points
// GIT_SHELL_PATH (upstream GIT_FOR_WINDOWS_SHELL_SUFFIX).
const gitForWindowsShellSuffix = `usr\bin\sh.exe`

// findGitBashOfGitOnPath returns <gitdir>\bin\bash.exe of the git.exe on PATH,
// asking git itself where its shell lives (upstream findGitBashOfGitOnPath). A
// git that reports anything else, or a missing bash next to it, yields "".
func findGitBashOfGitOnPath(findOnPath func(string) string, gitShellPath func(string) string, exists func(string) bool) string {
	git := findOnPath("git.exe")
	if git == "" {
		return ""
	}
	gitShell := normalizeWindowsPath(ai.JSTrim(gitShellPath(git)))
	if !strings.HasSuffix(strings.ToLower(gitShell), `\`+gitForWindowsShellSuffix) {
		return ""
	}
	bash := normalizeWindowsPath(gitShell[:len(gitShell)-len(gitForWindowsShellSuffix)] + `bin\bash.exe`)
	if !exists(bash) {
		return ""
	}
	return bash
}

// gitShellPathOf runs `git var GIT_SHELL_PATH` (upstream's spawnSync in
// findGitBashOfGitOnPath) and returns its output, or "" when git fails.
func gitShellPathOf(git string) string {
	ctx, cancel := context.WithTimeout(context.Background(), shellLookupTimeout)
	defer cancel()
	output, err := shellLookupCommand(ctx, git, "var", "GIT_SHELL_PATH").Output()
	if err != nil {
		return ""
	}
	return DecodeUTF8WithReplacement(output)
}

// noBashShellFoundMessage is the error a Windows host without any bash sees; it
// names every searched location, the git.exe on PATH lookup last.
func noBashShellFoundMessage(paths []string) string {
	return "No bash shell found. Options:\n" +
		"  1. Install Git for Windows: https://git-scm.com/download/win\n" +
		"  2. Add your bash to PATH (Cygwin, MSYS2, etc.)\n" +
		"  3. Set shellPath in settings.json\n\n" +
		"Searched Git Bash in:\n" + indentLines(paths) + "\n" +
		"  the Git for Windows installation of git.exe on PATH"
}

func indentLines(paths []string) string {
	var builder strings.Builder
	for index, path := range paths {
		if index > 0 {
			builder.WriteString("\n")
		}
		builder.WriteString("  ")
		builder.WriteString(path)
	}
	return builder.String()
}

// cacheShellConfigByPath wraps the shell tool's path-taking resolver the way
// upstream utils/shell.ts cacheShellConfig does (pi v1.11.0 f710a8ba5): on
// Windows the shell found is kept while its file exists, so a command pays one
// access instead of a where/git lookup; elsewhere, and for a changed shell path,
// the lookup runs as before.
func cacheShellConfigByPath(resolve func(string) (ShellConfig, error)) func(string) (ShellConfig, error) {
	return cacheShellConfigResolver(runtime.GOOS, resolve, shellPathExists)
}

func cacheShellConfigFor(goos string, resolve func() (ShellConfig, error), exists func(string) bool) func() (ShellConfig, error) {
	cached := cacheShellConfigResolver(goos, func(string) (ShellConfig, error) { return resolve() }, exists)
	return func() (ShellConfig, error) { return cached("") }
}

func cacheShellConfigResolver[K comparable](goos string, resolve func(K) (ShellConfig, error), exists func(string) bool) func(K) (ShellConfig, error) {
	if goos != "windows" {
		return resolve
	}
	var cached ShellConfig
	var cachedKey K
	haveCached := false
	return func(key K) (ShellConfig, error) {
		if !haveCached || key != cachedKey || !exists(cached.Shell) {
			resolved, err := resolve(key)
			if err != nil {
				return ShellConfig{}, err
			}
			cached = resolved
			cachedKey = key
			haveCached = true
		}
		return cached, nil
	}
}

// GetPowerShellConfig resolves PowerShell, preferring PowerShell 7 (upstream
// getPowerShellConfig). D875: non-Windows hosts resolve pwsh on PATH.
func GetPowerShellConfig() (ShellConfig, error) {
	return resolvePowerShellShell(runtime.GOOS, os.Getenv, findExecutableOnPath, shellPathExists)
}

// resolvePowerShellShell is the discovery order, with the platform and the two
// lookups injected so it is testable off Windows. On Windows it checks pwsh.exe
// on PATH, then %ProgramFiles%\PowerShell\7\pwsh.exe, then powershell.exe on
// PATH, then %SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe;
// the installation directories may sit on another drive and need no PATH entry
// (upstream v1.4.0 61060ddf8). On other platforms D875 resolves pwsh on PATH.
func resolvePowerShellShell(goos string, getenv func(string) string, findOnPath func(string) string, exists func(string) bool) (ShellConfig, error) {
	if goos != "windows" {
		shell := findOnPath("pwsh")
		if shell == "" {
			return ShellConfig{}, errors.New("No PowerShell executable found. Install PowerShell or add pwsh to PATH.")
		}
		return ShellConfig{Shell: shell, Args: append([]string{}, PowerShellArgs...)}, nil
	}
	shell := findOnPath("pwsh.exe")
	if shell == "" && getenv("ProgramFiles") != "" {
		shell = firstExisting(filepath.Join(getenv("ProgramFiles"), "PowerShell", "7", "pwsh.exe"), exists)
	}
	if shell == "" {
		shell = findOnPath("powershell.exe")
	}
	if shell == "" && getenv("SystemRoot") != "" {
		shell = firstExisting(filepath.Join(getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), exists)
	}
	if shell == "" {
		return ShellConfig{}, errors.New("No PowerShell executable found. Install PowerShell or add powershell.exe/pwsh.exe to PATH.")
	}
	return ShellConfig{Shell: shell, Args: append([]string{}, PowerShellArgs...)}, nil
}

// firstExisting returns path when it exists, and "" otherwise.
func firstExisting(path string, exists func(string) bool) string {
	if exists(path) {
		return path
	}
	return ""
}

// SanitizeBinaryOutput removes characters that crash display handling:
// control characters (except tab, newline, carriage return) and the Unicode
// Format range FFF9-FFFB (upstream sanitizeBinaryOutput).
//
// Clean text — the overwhelming majority — is returned as-is. The sanitizer
// runs over the whole accumulated tool output on every streaming result
// update, so rebuilding it rune by rune cost 670 us per update on a 155 KB
// build log (and quadratic work over a long command).
func SanitizeBinaryOutput(text string) string {
	if !hasBinaryOutput(text) {
		return text
	}
	var builder strings.Builder
	builder.Grow(len(text))
	start := 0
	for i := 0; i < len(text); {
		char, size := utf8.DecodeRuneInString(text[i:])
		if sanitizeDrops(char) || (char == utf8.RuneError && size <= 1) {
			if start < i {
				builder.WriteString(text[start:i])
			}
			if char == utf8.RuneError && size <= 1 {
				// A range over a string yields U+FFFD per invalid byte; keep
				// that substitution exactly.
				builder.WriteRune(utf8.RuneError)
			}
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < len(text) {
		builder.WriteString(text[start:])
	}
	return builder.String()
}

// hasBinaryOutput reports whether SanitizeBinaryOutput would change text.
// ASCII — nearly all shell output — is tested a byte at a time; only non-ASCII
// bytes pay for a rune decode.
func hasBinaryOutput(text string) bool {
	for i := 0; i < len(text); i++ {
		char := text[i]
		if char < utf8.RuneSelf {
			if char < 0x20 && char != 0x09 && char != 0x0a && char != 0x0d {
				return true
			}
			continue
		}
		decoded, size := utf8.DecodeRuneInString(text[i:])
		if sanitizeDrops(decoded) || (decoded == utf8.RuneError && size <= 1) {
			return true
		}
		i += size - 1
	}
	return false
}

// sanitizeDrops reports whether a decoded rune is removed.
func sanitizeDrops(char rune) bool {
	return char <= 0x1f && char != 0x09 && char != 0x0a && char != 0x0d ||
		char >= 0xfff9 && char <= 0xfffb
}
