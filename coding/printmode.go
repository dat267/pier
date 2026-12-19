package coding

// Print mode (single-shot), port of v1.4.0 modes/print-mode.ts. Extensions and
// runtime rebind remain out of scope (D41). JSON shaping lives in jsonevent.go.

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/tui"
)

// PrintModeOptions configures RunPrintMode.
type PrintModeOptions struct {
	// Mode is CLIModeText (final response only) or CLIModeJSON (event stream).
	Mode CLIMode
	// InitialMessage is the first prompt, with @file content already expanded.
	InitialMessage string
	// InitialImages attach only to InitialMessage, like upstream print-mode.ts.
	InitialImages []ai.ImageContent
	// Messages are additional prompts sent after the initial one.
	Messages []string
}

// printSignalNotify and printSignalStop are the signal primitives, replaceable in
// tests so the handler can be driven without a real process signal.
var (
	printSignalNotify = func(ch chan os.Signal) func() {
		if runtime.GOOS == "windows" {
			signal.Notify(ch, syscall.SIGTERM)
		} else {
			signal.Notify(ch, syscall.SIGTERM, syscall.SIGHUP)
		}
		return func() { signal.Stop(ch) }
	}
	printSignalStop = func(ch chan os.Signal) { signal.Stop(ch) }
)

// printStdout serializes writes from the agent and caller. Each JSONL record
// flushes immediately; a slow consumer backpressures the producer.
//
// D241: upstream's core/output-guard.ts takes stdout over so a stray
// process.stdout.write cannot corrupt the protocol stream, and serializes raw
// output with an ENOBUFS retry. The port does not patch os.Stdout: the mutex
// plus Go's blocking write give ordering and backpressure, and headless
// diagnostics are written to stderr directly.
type printStdout struct {
	mu  sync.Mutex
	w   *bufio.Writer
	err error
}

func (p *printStdout) writeLine(line string) {
	p.mu.Lock()
	if p.err != nil {
		p.mu.Unlock()
		return
	}
	_, err := p.w.WriteString(line)
	if err == nil {
		err = p.w.WriteByte('\n')
	}
	if err == nil {
		err = p.w.Flush()
	}
	if err != nil {
		p.err = err
	}
	p.mu.Unlock()
}

func (p *printStdout) flush() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		p.err = p.w.Flush()
	}
	return p.err
}

// reportPrintDiagnostics writes the session's prompt, skill and model-fallback
// diagnostics to w in the CLI format.
func reportPrintDiagnostics(session *AgentSession, w io.Writer) {
	diagnostics := append(session.PromptDiagnostics(), session.SkillDiagnostics()...)
	if fallback := session.ModelFallbackMessage(); fallback != "" {
		diagnostics = append(diagnostics, ResourceDiagnostic{Type: "warning", Message: fallback})
	}
	seen := map[string]bool{}
	for _, diagnostic := range diagnostics {
		if diagnostic.Message == "" || seen[diagnostic.Message] {
			continue
		}
		seen[diagnostic.Message] = true
		_, _ = fmt.Fprintln(w, FormatCLIDiagnostic(CLIDiagnostic{Type: diagnostic.Type, Message: diagnostic.Message}))
	}
}

// RunPrintMode returns 0 on success, 1 on prompt/persistence failure,
// or 129/143 on SIGHUP/SIGTERM. The caller exits only after its queues drain.
func RunPrintMode(session *AgentSession, sessions *SessionManager, options PrintModeOptions) (exitCode int) {
	ctx, cancel := context.WithCancel(context.Background())
	out := &printStdout{w: bufio.NewWriter(os.Stdout)}
	signals := make(chan os.Signal, 1)
	unsubscribeSignals := printSignalNotify(signals)
	signalDone := make(chan struct{})
	// drainDone closes when the deferred shutdown finishes; cancelDrain closes
	// when a repeated signal should cut it short.
	cancelDrain := make(chan struct{})
	drainDone := make(chan struct{})
	signalCode := 0 // Read only after signalDone, including ordinary returns.
	go func() {
		defer close(signalDone)
		select {
		case sig := <-signals:
			signalCode = 143
			if sig == syscall.SIGHUP {
				signalCode = 129
			}
			// Every signal sweeps the tracked shell trees before the shutdown,
			// like print-mode.ts: a `!` command's background descendant must not
			// outlive the process, even when the repeated signal forces the exit.
			KillTrackedShellChildren()
			cancel()
			// print-mode.ts exits at once on `signalCount > 1`: a repeated signal
			// says the shutdown itself is stuck, so cut the drain short.
			// ctx.Done() is already closed by the cancel() above, so it cannot be
			// an arm here: the handler waits for a second signal or for the drain.
			select {
			case <-signals:
				KillTrackedShellChildren()
				close(cancelDrain)
			case <-drainDone:
			}
		case <-ctx.Done():
		}
	}()
	var unsubscribe func()
	defer func() {
		printSignalStop(signals)
		cancel()
		if unsubscribeSignals != nil {
			unsubscribeSignals()
		}
		// Do not exit from a signal goroutine: cancellation must reap tool children
		// and finish event producers before accepted saves and output are drained.
		// A repeated signal closes cancelDrain and cuts that work short.
		// drainFailed is written by the drain goroutine and read only after
		// <-finished: a drain cut short by cancelDrain may still be running when
		// this function returns, so it must not touch the named result.
		var drainFailed bool
		drain := func() {
			session.Abort(context.Background())
			if unsubscribe != nil {
				unsubscribe()
			}
			session.Dispose()
			// D210: queue completion alone does not prove that the transcript was saved.
			writeErr := sessions.FlushWrites()
			for _, failure := range sessions.DrainWriteErrors() {
				fmt.Fprintln(os.Stderr, failure.String())
			}
			drainFailed = writeErr != nil
		}
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			drain()
		}()
		select {
		case <-finished:
			if drainFailed {
				exitCode = 1
			}
		case <-cancelDrain:
		}
		close(drainDone)
		<-signalDone
		if out.flush() != nil {
			exitCode = 1
		}
		if signalCode != 0 {
			exitCode = signalCode
		}
	}()

	// Diagnostics go to stderr in every mode, before the first turn: the model
	// fallback and the resource warnings belong to the user's log, never to
	// stdout, which carries the answer (print-mode.ts, v1.6.0, #12115/#12234).
	reportPrintDiagnostics(session, os.Stderr)

	if options.Mode == CLIModeJSON {
		if header := sessions.GetHeader(); header != nil {
			if encoded, err := MarshalFileEntry(FileEntry{Header: header}); err == nil {
				out.writeLine(strings.TrimSuffix(encoded, "\n"))
			}
		}
		unsubscribe = session.Subscribe(func(event *SessionEvent) {
			encoded, err := MarshalJSONSessionEvent(event)
			if err != nil {
				fmt.Fprintln(os.Stderr, "json event error: "+err.Error())
				return
			}
			out.writeLine(string(encoded))
		})
	}
	prompt := func(text string, images []ai.ImageContent) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := session.Prompt(ctx, text, &PromptOptions{Images: images}); err != nil {
			return err
		}
		return session.WaitForIdle(ctx)
	}
	runErr := func() error {
		if options.InitialMessage != "" {
			if err := prompt(options.InitialMessage, options.InitialImages); err != nil {
				return err
			}
		}
		for _, message := range options.Messages {
			if err := prompt(message, nil); err != nil {
				return err
			}
		}
		return nil
	}()
	if runErr != nil {
		// A failed request's message carries the provider's HTTP body, so it is
		// remote text (D463). stdout stays raw: it is the model's answer.
		fmt.Fprintln(os.Stderr, tui.SanitizeUntrustedText(runErr.Error()))
		return 1
	}

	if options.Mode == CLIModeText {
		messages := session.Agent.State().Messages
		if len(messages) > 0 {
			if assistant, ok := messages[len(messages)-1].(*ai.AssistantMessage); ok {
				if assistant.StopReason == ai.StopError || assistant.StopReason == ai.StopAborted {
					message := ""
					if assistant.ErrorMessage != nil {
						message = *assistant.ErrorMessage
					}
					if message == "" {
						message = "Request " + assistant.StopReason
					}
					fmt.Fprintln(os.Stderr, tui.SanitizeUntrustedText(message))
					return 1
				}
				for _, block := range assistant.Content {
					switch text := block.(type) {
					case ai.TextContent:
						out.writeLine(text.Text)
					case *ai.TextContent:
						if text != nil {
							out.writeLine(text.Text)
						}
					}
				}
				if assistant.StopReason == ai.StopLength {
					fmt.Fprintln(os.Stderr, "Response was truncated: the model reached its output token limit.")
					exitCode = 1
				}
			}
		}
	}
	return exitCode
}
