package tui

import (
	"os"
	"strings"
	"testing"
)

// Port of pi/packages/tui/test/program-resume.test.ts (pi v1.10.0
// 23b38e60d, tui/src/program-resume.ts). Token, pid and time are the spec
// examples, whose mac values are the real hashes.
var programResumeTestSender = ProgramResumeSender{Token: "dummy-token-replace-me", Pid: 74877, Time: 1795543200}

func TestFormatProgramResumeMatchesTheSpecExamples(t *testing.T) {
	cases := []struct {
		name    string
		command ProgramResumeCommand
		sender  ProgramResumeSender
		want    string
	}{
		{
			"Neovim example",
			ProgramResumeCommand{Argv: []string{"nvim", "-S", "/home/user/.local/state/nvim/sessions/8f2c1d.vim"}},
			programResumeTestSender,
			"\x1b]7577;pid=74877:time=1795543200:argv=bnZpbQ==,LVM=,L2hvbWUvdXNlci8ubG9jYWwvc3RhdGUvbnZpbS9zZXNzaW9ucy84ZjJjMWQudmlt:mac=9dbb99bfb856749a87563839d7ce9062818d78cf25909db93f309e0cd3b1909b\x1b\\",
		},
		{
			"lazygit example with a cwd",
			ProgramResumeCommand{Argv: []string{"lazygit"}, Cwd: new("/home/user/src/project")},
			programResumeTestSender,
			"\x1b]7577;pid=74877:time=1795543200:argv=bGF6eWdpdA==:cwd=L2hvbWUvdXNlci9zcmMvcHJvamVjdA==:mac=35cb909805c380336efd3689a125acc774a9dec8422a1d21492ebec06ca758e1\x1b\\",
		},
		{
			"wrapper example",
			ProgramResumeCommand{Argv: []string{"resume-wrap", "ssh", "devbox"}},
			ProgramResumeSender{Token: programResumeTestSender.Token, Pid: 90412, Time: programResumeTestSender.Time},
			"\x1b]7577;pid=90412:time=1795543200:argv=cmVzdW1lLXdyYXA=,c3No,ZGV2Ym94:mac=e76149d0ba54a83570ffab0583867dacdfa23928ba9d18604f0badea88b62b65\x1b\\",
		},
	}
	for _, tc := range cases {
		if got, ok := FormatProgramResume(tc.command, tc.sender); !ok || got != tc.want {
			t.Errorf("%s: got %q ok=%v\nwant %q", tc.name, got, ok, tc.want)
		}
	}
}

func TestFormatProgramResumeKeepsEmptyArguments(t *testing.T) {
	got, ok := FormatProgramResume(ProgramResumeCommand{Argv: []string{"pi", ""}}, programResumeTestSender)
	if !ok || !strings.Contains(got, ":argv=cGk=,:mac=") {
		t.Fatalf("got %q ok=%v, want the empty argument kept after the program", got, ok)
	}
}

func TestFormatProgramResumeRejectsUnreportableCommands(t *testing.T) {
	many := make([]string, 65)
	many[0] = "pi"
	for i := range many[1:] {
		many[i+1] = "x"
	}
	unreportable := []ProgramResumeCommand{
		{Argv: nil},
		{Argv: []string{""}},
		{Argv: []string{"./run.sh"}},
		{Argv: []string{"bin/pi"}},
		{Argv: []string{"-pi"}},
		{Argv: []string{"pi", "line\nbreak"}},
		{Argv: []string{"pi", "c1\u009bcontrol"}},
		// A lone surrogate has no UTF-8 encoding; its CESU-8 bytes are the
		// Go-side shape of upstream's "\ud800" case.
		{Argv: []string{"pi", string([]byte{0xed, 0xa0, 0x80})}},
		{Argv: []string{"pi"}, Cwd: new("project")},
		{Argv: []string{"pi"}, Cwd: new("/tmp/\x1b")},
		{Argv: many},
		{Argv: []string{"pi", strings.Repeat("x", 2048)}},
	}
	for _, command := range unreportable {
		if got, ok := FormatProgramResume(command, programResumeTestSender); ok {
			t.Errorf("argv=%q cwd=%v: got %q, want unreportable", command.Argv, command.Cwd, got)
		}
	}
	if _, ok := FormatProgramResume(ProgramResumeCommand{Argv: []string{"/usr/local/bin/pi"}, Cwd: new("/")}, programResumeTestSender); !ok {
		t.Error("an absolute program path with cwd / must be reportable")
	}
}

func TestFormatProgramResumeClearMatchesTheSpecExample(t *testing.T) {
	want := "\x1b]7577;pid=74877:time=1795543200:clear=1:mac=c30603369f98fef581a4098be889175b0c74f0641e49f8b25f4326cb38f97c93\x1b\\"
	if got := FormatProgramResumeClear(programResumeTestSender); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestTakeProgramResumeTokenRemovesItFromTheEnvironment(t *testing.T) {
	t.Setenv("OSC7577_TOKEN", "abc")
	if got := TakeProgramResumeToken(); got != "abc" {
		t.Fatalf("token = %q, want abc", got)
	}
	if _, present := os.LookupEnv("OSC7577_TOKEN"); present {
		t.Fatal("the token stayed in the environment for child processes to inherit")
	}
	// A missing or empty token means the terminal has no resume support.
	t.Setenv("OSC7577_TOKEN", "")
	if got := TakeProgramResumeToken(); got != "" {
		t.Fatalf("empty token = %q, want none", got)
	}
}

// Upstream imports isAbsolute from node:path, whose win32 rule accepts any
// leading separator as rooted; Go's filepath.IsAbs rejects a rooted path with
// no drive letter. Probe both platform shapes directly.
func TestProgramResumeAbsolutePathsFollowNodePathIsAbsolute(t *testing.T) {
	cases := []struct {
		goos string
		path string
		want bool
	}{
		{"linux", "/foo", true},
		{"linux", "//server", true},
		{"linux", "/", true},
		{"linux", "foo", false},
		{"linux", "./foo", false},
		{"linux", "", false},
		{"linux", "\\foo", false},
		{"linux", "C:\\foo", false},
		{"windows", "\\foo", true},
		{"windows", "/foo", true},
		{"windows", "\\", true},
		{"windows", "/", true},
		{"windows", "//server", true},
		{"windows", "\\\\server\\share", true},
		{"windows", "C:\\x", true},
		{"windows", "C:/x", true},
		{"windows", "C:\\", true},
		{"windows", "C:", false},
		{"windows", "C:x", false},
		{"windows", "1:\\x", false},
		{"windows", "rel", false},
		{"windows", "", false},
	}
	for _, tc := range cases {
		if got := isAbsoluteProgramResumePath(tc.path, tc.goos); got != tc.want {
			t.Errorf("isAbsoluteProgramResumePath(%q, %q) = %v, want %v", tc.path, tc.goos, got, tc.want)
		}
	}
}
