package interactive

import (
	"encoding/json"
	"os"
	"time"

	"github.com/dat267/pier/tui"
)

// ProgramResumeReporter tells the terminal how to resume the current session
// after the terminal restarts (OSC 7577). Only created when the terminal
// supplied a token. The terminal holds one command per process; it is
// replaced when the command changes (new, resumed or forked session, first
// message written) and cleared when the session has no file to resume or the
// user quits. Ending pier through the terminal (SIGHUP, SIGTERM) keeps it,
// because that is when the terminal needs it.
//
// Port of modes/interactive/program-resume-reporter.ts (pi v1.10.0
// 23b38e60d).
type ProgramResumeReporter struct {
	token            string
	getTerminal      func() tui.Terminal
	getResumeCommand func() (tui.ProgramResumeCommand, bool)
	// reported is the JSON of the command the terminal holds, or nil when it
	// holds none (upstream's `string | undefined`).
	reported *string
}

// NewProgramResumeReporter creates a reporter for token. getResumeCommand
// resolves the current session's resume command (ok=false when there is
// none to resume).
func NewProgramResumeReporter(token string, getTerminal func() tui.Terminal, getResumeCommand func() (tui.ProgramResumeCommand, bool)) *ProgramResumeReporter {
	return &ProgramResumeReporter{token: token, getTerminal: getTerminal, getResumeCommand: getResumeCommand}
}

type programResumeCommandJSON struct {
	Argv []string `json:"argv"`
	Cwd  *string  `json:"cwd,omitempty"`
}

func programResumeCommandKey(command tui.ProgramResumeCommand) string {
	encoded, err := json.Marshal(programResumeCommandJSON{Argv: command.Argv, Cwd: command.Cwd})
	if err != nil {
		return ""
	}
	return string(encoded)
}

// Report reports the current command if it changed since the last report.
func (r *ProgramResumeReporter) Report() {
	command, ok := r.getResumeCommand()
	var current *string
	if ok {
		key := programResumeCommandKey(command)
		current = &key
	}
	if equalProgramResumeKeys(current, r.reported) {
		return
	}
	r.send(command, ok, current)
}

// ReportIfNone reports once the session gets a file to resume. No work
// while a command is reported: after that it only changes on a session
// switch, which calls Report.
func (r *ProgramResumeReporter) ReportIfNone() {
	if r.reported == nil {
		r.Report()
	}
}

// ReportAgain reports the current command even if unchanged. A program that
// ran while pier was suspended may have replaced pier's command in a
// terminal that keeps only the latest one.
func (r *ProgramResumeReporter) ReportAgain() {
	command, ok := r.getResumeCommand()
	if !ok && r.reported == nil {
		return
	}
	var current *string
	if ok {
		key := programResumeCommandKey(command)
		current = &key
	}
	r.send(command, ok, current)
}

// Clear removes the command because the user quit.
func (r *ProgramResumeReporter) Clear() {
	if r.reported != nil {
		r.send(tui.ProgramResumeCommand{}, false, nil)
	}
}

func equalProgramResumeKeys(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (r *ProgramResumeReporter) send(command tui.ProgramResumeCommand, ok bool, current *string) {
	sender := tui.ProgramResumeSender{Token: r.token, Pid: os.Getpid(), Time: time.Now().Unix()}
	// A command the protocol cannot carry is cleared, so the terminal does
	// not resume an older one in its place.
	sequence := tui.FormatProgramResumeClear(sender)
	if ok {
		if formatted, formattedOK := tui.FormatProgramResume(command, sender); formattedOK {
			sequence = formatted
		}
	}
	r.reported = current
	if terminal := r.getTerminal(); terminal != nil {
		terminal.Write(sequence)
	}
}
