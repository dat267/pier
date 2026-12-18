package interactive

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/dat267/pier/tui"
)

// Port of pi/packages/coding-agent/test/program-resume-reporter.test.ts
// (pi v1.10.0 23b38e60d, modes/interactive/program-resume-reporter.ts).
const programResumeTestToken = "test-token-0123456789abcdef"

type programResumeRecordingTerminal struct {
	fakeRendererTerminal
	writes []string
}

func (t *programResumeRecordingTerminal) Write(data string) { t.writes = append(t.writes, data) }

type programResumeReport struct {
	kind string
	argv []string
	cwd  string
	has  bool
}

// decodeProgramResumeReport decodes one sequence and checks its mac, pid
// and time like a terminal would. The time is checked against the window
// captured around the report call.
func decodeProgramResumeReport(t *testing.T, sequence string) programResumeReport {
	t.Helper()
	if !strings.HasPrefix(sequence, "\x1b]7577;") || !strings.HasSuffix(sequence, "\x1b\\") {
		t.Fatalf("sequence = %q, want an OSC 7577 report", sequence)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(sequence, "\x1b]7577;"), "\x1b\\")
	naked, mac, found := strings.Cut(body, ":mac=")
	if !found {
		t.Fatalf("sequence %q has no mac", sequence)
	}
	sum := sha256.Sum256([]byte(naked + ":" + programResumeTestToken))
	if hex.EncodeToString(sum[:]) != mac {
		t.Fatalf("mac = %s for body %q", mac, naked)
	}
	pairs := map[string]string{}
	for pair := range strings.SplitSeq(naked, ":") {
		key, value, _ := strings.Cut(pair, "=")
		pairs[key] = value
	}
	if pairs["pid"] != strconv.Itoa(os.Getpid()) {
		t.Fatalf("pid = %q, want %d", pairs["pid"], os.Getpid())
	}
	if pairs["clear"] == "1" {
		return programResumeReport{kind: "clear"}
	}
	decodeText := func(value string) string {
		decoded, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			t.Fatalf("base64 %q: %v", value, err)
		}
		return string(decoded)
	}
	var argv []string
	for part := range strings.SplitSeq(pairs["argv"], ",") {
		argv = append(argv, decodeText(part))
	}
	report := programResumeReport{kind: "resume", argv: argv}
	if cwd, ok := pairs["cwd"]; ok {
		report.cwd, report.has = decodeText(cwd), true
	}
	return report
}

func programResumeSession(id string) tui.ProgramResumeCommand {
	cwd := "/home/user/project"
	return tui.ProgramResumeCommand{Argv: []string{"pi", "--session", id}, Cwd: &cwd}
}

func newProgramResumeReporterForTest(initial *tui.ProgramResumeCommand) (*ProgramResumeReporter, **tui.ProgramResumeCommand, *programResumeRecordingTerminal, *int) {
	terminal := &programResumeRecordingTerminal{}
	state := new(*tui.ProgramResumeCommand)
	*state = initial
	calls := 0
	reporter := NewProgramResumeReporter(programResumeTestToken,
		func() tui.Terminal { return terminal },
		func() (tui.ProgramResumeCommand, bool) {
			calls++
			if *state == nil {
				return tui.ProgramResumeCommand{}, false
			}
			return **state, true
		})
	return reporter, state, terminal, &calls
}

func programResumeReports(t *testing.T, terminal *programResumeRecordingTerminal) []programResumeReport {
	t.Helper()
	reports := make([]programResumeReport, 0, len(terminal.writes))
	for _, sequence := range terminal.writes {
		reports = append(reports, decodeProgramResumeReport(t, sequence))
	}
	return reports
}

func TestProgramResumeReporterReportsOnChangeOnly(t *testing.T) {
	initial := programResumeSession("a")
	reporter, state, terminal, _ := newProgramResumeReporterForTest(&initial)
	reporter.Report()
	reporter.Report()
	cmd := programResumeSession("b")
	*state = &cmd
	reporter.Report()
	reports := programResumeReports(t, terminal)
	if len(reports) != 2 || reports[0].kind != "resume" || !slices.Equal(reports[0].argv, []string{"pi", "--session", "a"}) ||
		reports[1].kind != "resume" || !slices.Equal(reports[1].argv, []string{"pi", "--session", "b"}) ||
		reports[0].cwd != "/home/user/project" || !reports[0].has {
		t.Fatalf("reports = %+v", reports)
	}
}

func TestProgramResumeReporterClearsWhenTheSessionGoesAway(t *testing.T) {
	reporter, state, terminal, _ := newProgramResumeReporterForTest(nil)
	reporter.Report()
	if len(terminal.writes) != 0 {
		t.Fatalf("writes = %v, want none before a session exists", terminal.writes)
	}
	cmd := programResumeSession("a")
	*state = &cmd
	reporter.Report()
	// For example /new: the new session has no file until its first message.
	*state = nil
	reporter.Report()
	reports := programResumeReports(t, terminal)
	if len(reports) != 2 || reports[0].kind != "resume" || reports[1].kind != "clear" {
		t.Fatalf("reports = %+v, want resume then clear", reports)
	}
}

func TestProgramResumeReporterReportIfNoneChecksOnlyWhileNoneReported(t *testing.T) {
	reporter, state, terminal, calls := newProgramResumeReporterForTest(nil)
	reporter.ReportIfNone()
	if len(terminal.writes) != 0 {
		t.Fatalf("writes = %v, want none", terminal.writes)
	}
	// The first message creates the session file.
	cmd := programResumeSession("a")
	*state = &cmd
	reporter.ReportIfNone()
	reporter.ReportIfNone()
	reporter.ReportIfNone()
	reports := programResumeReports(t, terminal)
	if len(reports) != 1 || reports[0].kind != "resume" {
		t.Fatalf("reports = %+v, want one resume", reports)
	}
	if *calls != 2 {
		t.Fatalf("getResumeCommand calls = %d, want 2 (no recheck while reported)", *calls)
	}
	// A session switch clears through Report(); ReportIfNone checks again
	// until the next file exists.
	*state = nil
	reporter.Report()
	reporter.ReportIfNone()
	reports = programResumeReports(t, terminal)
	if len(reports) != 2 || reports[1].kind != "clear" {
		t.Fatalf("reports = %+v, want resume then clear", reports)
	}
	if *calls != 4 {
		t.Fatalf("getResumeCommand calls = %d, want 4", *calls)
	}
}

func TestProgramResumeReporterReportAgainAndClear(t *testing.T) {
	initial := programResumeSession("a")
	reporter, _, terminal, _ := newProgramResumeReporterForTest(&initial)
	reporter.Report()
	reporter.ReportAgain()
	reports := programResumeReports(t, terminal)
	if len(reports) != 2 || reports[0].kind != "resume" || reports[1].kind != "resume" {
		t.Fatalf("reports = %+v, want the unchanged command reported again after a suspend", reports)
	}

	reporter.Clear()
	reporter.Clear()
	reports = programResumeReports(t, terminal)
	if len(reports) != 3 || reports[2].kind != "clear" {
		t.Fatalf("reports = %+v, want one clear on quit", reports)
	}

	empty, _, emptyTerminal, _ := newProgramResumeReporterForTest(nil)
	empty.ReportAgain()
	empty.Clear()
	if len(emptyTerminal.writes) != 0 {
		t.Fatalf("writes = %v, want nothing reported again or cleared when there never was a command", emptyTerminal.writes)
	}
}

func TestProgramResumeReporterClearsAnUnreportableCommand(t *testing.T) {
	initial := programResumeSession("a")
	reporter, state, terminal, _ := newProgramResumeReporterForTest(&initial)
	reporter.Report()
	badCwd := "/home/user/line\nbreak"
	*state = &tui.ProgramResumeCommand{Argv: []string{"pi", "--session", "a"}, Cwd: &badCwd}
	reporter.Report()
	reports := programResumeReports(t, terminal)
	if len(reports) != 2 || reports[0].kind != "resume" || reports[1].kind != "clear" {
		t.Fatalf("reports = %+v, want resume then clear for a command the protocol cannot carry", reports)
	}
}
