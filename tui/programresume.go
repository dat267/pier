package tui

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Port of pi/packages/tui/src/program-resume.ts (pi v1.10.0 23b38e60d):
// Program Resume Protocol (OSC 7577). A program tells the terminal which
// command brings it back after the terminal restarts. Reports are
// authenticated with a token the terminal puts in the environment, so output
// that merely passes through the terminal (`cat`, logs, `ssh`) cannot
// register commands. Spec:
// https://www.superlogical.com/rex/docs/build/program-resume

// ProgramResumeCommand is the command a terminal runs to resume a program.
type ProgramResumeCommand struct {
	// Argv is the program and its arguments. The program is a bare command
	// name looked up on PATH, or an absolute path.
	Argv []string
	// Cwd is the absolute working directory to resume in, when set.
	Cwd *string
}

// ProgramResumeSender is who sends a report. Time is in seconds since the
// Unix epoch; terminals ignore reports far from their clock.
type ProgramResumeSender struct {
	Token string
	Pid   int
	Time  int64
}

// ProgramResumeTokenEnv is the environment variable through which the
// terminal hands its token to the first process.
const ProgramResumeTokenEnv = "OSC7577_TOKEN"

// Limits every terminal accepts. Longer reports may be ignored, which would
// leave an older command in place.
const (
	programResumeMaxSequenceBytes = 2048
	programResumeMaxArgvElements  = 64
)

// TakeProgramResumeToken removes the OSC 7577 token from the environment and
// returns it ("" when the terminal offered none). A program that reports
// must not pass the token on: a child that kept it could replace the
// parent's command or register one that later runs with the user's rights.
func TakeProgramResumeToken() string {
	token, present := os.LookupEnv(ProgramResumeTokenEnv)
	if present {
		_ = os.Unsetenv(ProgramResumeTokenEnv)
	}
	if token == "" {
		return ""
	}
	return token
}

// FormatProgramResume encodes a report of command. It returns ok=false when
// the protocol cannot carry the command (control characters, a relative
// program or cwd, or over the limits); the caller then sends
// FormatProgramResumeClear so the terminal does not resume an older command
// in its place.
func FormatProgramResume(command ProgramResumeCommand, sender ProgramResumeSender) (string, bool) {
	if !isReportableProgramResumeCommand(command) {
		return "", false
	}
	encoded := make([]string, len(command.Argv))
	for i, arg := range command.Argv {
		encoded[i] = encodeProgramResumeText(arg)
	}
	pairs := []string{"argv=" + strings.Join(encoded, ",")}
	if command.Cwd != nil {
		pairs = append(pairs, "cwd="+encodeProgramResumeText(*command.Cwd))
	}
	sequence := formatProgramResumeReport(pairs, sender)
	if len(sequence) > programResumeMaxSequenceBytes {
		return "", false
	}
	return sequence, true
}

// FormatProgramResumeClear encodes a report that removes the sender's
// command, for example when the user quits the program.
func FormatProgramResumeClear(sender ProgramResumeSender) string {
	return formatProgramResumeReport([]string{"clear=1"}, sender)
}

func formatProgramResumeReport(pairs []string, sender ProgramResumeSender) string {
	body := "pid=" + strconv.Itoa(sender.Pid) + ":time=" + strconv.FormatInt(sender.Time, 10) + ":" + strings.Join(pairs, ":")
	// Plain SHA-256 with the token last, not an HMAC: the spec chose it so
	// shell scripts can report with sha256sum.
	mac := sha256.Sum256([]byte(body + ":" + sender.Token))
	return "\x1b]7577;" + body + ":mac=" + hex.EncodeToString(mac[:]) + "\x1b\\"
}

func isReportableProgramResumeText(text string) bool {
	// Invalid UTF-8 has no well-formed encoding and would change the
	// argument; control characters cannot appear in a report.
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return false
		}
	}
	return true
}

func isReportableProgramResumeCommand(command ProgramResumeCommand) bool {
	if len(command.Argv) == 0 || len(command.Argv) > programResumeMaxArgvElements {
		return false
	}
	program := command.Argv[0]
	isBareName := program != "" && !strings.HasPrefix(program, "-") && !strings.ContainsAny(program, `/\`)
	if !isBareName && !isAbsoluteProgramResumePath(program, runtime.GOOS) {
		return false
	}
	if command.Cwd != nil && !(isAbsoluteProgramResumePath(*command.Cwd, runtime.GOOS) && isReportableProgramResumeText(*command.Cwd)) {
		return false
	}
	for _, arg := range command.Argv {
		if !isReportableProgramResumeText(arg) {
			return false
		}
	}
	return true
}

func encodeProgramResumeText(text string) string {
	return base64.StdEncoding.EncodeToString([]byte(text))
}

// isAbsoluteProgramResumePath follows node:path's isAbsolute for goos.
// Upstream imports isAbsolute from node:path: POSIX accepts a leading slash;
// Windows (path.win32) accepts any leading slash or backslash as rooted and a
// drive letter followed by a separator. Go's filepath.IsAbs rejects a rooted
// Windows path with no drive letter, so it cannot stand in here.
func isAbsoluteProgramResumePath(path, goos string) bool {
	if goos != "windows" {
		return strings.HasPrefix(path, "/")
	}
	if path == "" {
		return false
	}
	if path[0] == '/' || path[0] == '\\' {
		return true
	}
	return len(path) >= 3 && isASCIILetter(rune(path[0])) && path[1] == ':' && (path[2] == '/' || path[2] == '\\')
}
