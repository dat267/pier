package coding

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/tui"
)

// Port of packages/tui/src/terminal-image.ts detectCapabilities and
// detectCapabilitiesFromEnvironment. The tui package injects terminal
// capabilities instead of detecting them itself, so the detection lives
// here and the CLI installs the result at boot.

// tmuxTermfeaturesTimeoutMS bounds the tmux probe; upstream allows it 250 ms.
const tmuxTermfeaturesTimeoutMS = 250

// detectedTerminalCapabilities is the environment-derived capability triplet.
type detectedTerminalCapabilities struct {
	images     string
	trueColor  bool
	hyperlinks bool
}

// detectTerminalCapabilities mirrors upstream's environment switch. The image
// protocols are only enabled for terminals upstream positively recognizes;
// tmux, screen and an unknown terminal report none.
func detectTerminalCapabilities(env func(string) string, platform string, tmuxForwardsHyperlinks func() bool) detectedTerminalCapabilities {
	if env == nil {
		env = os.Getenv
	}
	// Upstream lowercases with `?.toLowerCase()`, the full JavaScript mapping, so
	// U+0130 becomes "i" plus a combining dot and matches no ASCII keyword
	// (D603). strings.ToLower folds it to a bare "i" and would recognise
	// "\u0130TERM.APP" as iTerm.
	termProgram := ai.JSLower(env("TERM_PROGRAM"))
	terminalEmulator := ai.JSLower(env("TERMINAL_EMULATOR"))
	term := ai.JSLower(env("TERM"))
	colorTerm := ai.JSLower(env("COLORTERM"))
	hasTrueColorHint := colorTerm == "truecolor" || colorTerm == "24bit" || strings.HasSuffix(term, "-direct")
	isWindowsConsole := platform == "windows"

	switch {
	case env("TMUX") != "" || strings.HasPrefix(term, "tmux"):
		// tmux strips OSC 8 unless its client forwards it, and image protocols
		// are unreliable through it.
		return detectedTerminalCapabilities{images: "", trueColor: hasTrueColorHint, hyperlinks: tmuxForwardsHyperlinks()}
	case strings.HasPrefix(term, "screen"):
		// screen drops 24-bit color unless its own `truecolor` option is on, which
		// an inherited COLORTERM cannot tell; only a TERM ending in "-direct" means
		// screen itself runs with it (pi v1.8.0 d87e3273f).
		return detectedTerminalCapabilities{images: "", trueColor: strings.HasSuffix(term, "-direct"), hyperlinks: false}
	case termProgram == "herdr":
		// Herdr forwards OSC 8 and supports kitty graphics; it is checked
		// before KITTY_WINDOW_ID, which can leak into its panes (#10573).
		return detectedTerminalCapabilities{images: tui.ImageProtocolKitty, trueColor: hasTrueColorHint, hyperlinks: true}
	case termProgram == "rex":
		// Rex forwards OSC 8 and implements enough of the Kitty graphics protocol
		// for pi's images (no Unicode placeholders). Checked before the outer
		// terminal checks, so a leaked KITTY_WINDOW_ID does not decide it
		// (upstream 0ed1b0431 and 396ecd7b8, #11131).
		return detectedTerminalCapabilities{images: tui.ImageProtocolKitty, trueColor: true, hyperlinks: true}
	case termProgram == "orca" && env("ORCA_IMAGE_PROTOCOL") == "kitty":
		// Orca supports Kitty graphics but only advertises it through
		// ORCA_IMAGE_PROTOCOL; requiring both keeps older Orca releases on the
		// text fallback instead of reserving rows nothing renders (pi v1.5.0
		// terminal-image.ts).
		return detectedTerminalCapabilities{images: tui.ImageProtocolKitty, trueColor: true, hyperlinks: true}
	case env("KITTY_WINDOW_ID") != "" || termProgram == "kitty":
		return detectedTerminalCapabilities{images: tui.ImageProtocolKitty, trueColor: true, hyperlinks: true}
	case termProgram == "ghostty" || strings.Contains(term, "ghostty") || env("GHOSTTY_RESOURCES_DIR") != "":
		return detectedTerminalCapabilities{images: tui.ImageProtocolKitty, trueColor: true, hyperlinks: true}
	case env("WEZTERM_PANE") != "" || termProgram == "wezterm":
		return detectedTerminalCapabilities{images: tui.ImageProtocolKitty, trueColor: true, hyperlinks: true}
	case termProgram == "warpterminal" || env("WARP_SESSION_ID") != "" || env("WARP_TERMINAL_SESSION_UUID") != "":
		return detectedTerminalCapabilities{images: tui.ImageProtocolKitty, trueColor: true, hyperlinks: true}
	case env("ITERM_SESSION_ID") != "" || termProgram == "iterm.app":
		return detectedTerminalCapabilities{images: tui.ImageProtocolITerm2, trueColor: true, hyperlinks: true}
	case env("WT_SESSION") != "":
		return detectedTerminalCapabilities{images: "", trueColor: true, hyperlinks: true}
	// Alacritty does not set TERM_PROGRAM. It sets TERM=alacritty when its
	// terminfo entry is installed and ALACRITTY_WINDOW_ID on Unix and macOS
	// (pi v1.5.2 terminal-image.ts).
	case termProgram == "alacritty" || strings.HasPrefix(term, "alacritty") ||
		env("ALACRITTY_WINDOW_ID") != "" || termProgram == "vscode" || termProgram == "zed":
		return detectedTerminalCapabilities{images: "", trueColor: true, hyperlinks: true}
	case terminalEmulator == "jetbrains-jediterm":
		return detectedTerminalCapabilities{images: "", trueColor: true, hyperlinks: false}
	case isWindowsConsole:
		return detectedTerminalCapabilities{images: "", trueColor: true, hyperlinks: false}
	default:
		return detectedTerminalCapabilities{images: "", trueColor: hasTrueColorHint, hyperlinks: false}
	}
}

// HyperlinksSupported reports whether the terminal at the end of the current
// environment re-emits OSC 8 hyperlinks. The default is no: a terminal that
// swallows the escape renders the link as plain text and the URL disappears
// from the output, so only the terminals upstream recognizes are answered yes.
func HyperlinksSupported(env func(string) string, platform string, tmuxForwardsHyperlinks func() bool) bool {
	return detectTerminalCapabilities(env, platform, tmuxForwardsHyperlinks).hyperlinks
}

func parseBooleanCapabilityOverride(value string) (bool, bool) {
	switch value {
	case "1":
		return true, true
	case "0":
		return false, true
	}
	return false, false
}

// DetectTerminalCapabilities resolves the terminal capabilities the renderer
// uses (upstream detectCapabilities). PI_HYPERLINKS, PI_IMAGE_PROTOCOL and
// PI_TRUE_COLOR override the environment detection; "auto" and any other value
// keep the detected result.
func DetectTerminalCapabilities(env func(string) string, platform string, tmuxForwardsHyperlinks func() bool) tui.TerminalCapabilities {
	if env == nil {
		env = os.Getenv
	}
	probe := tmuxForwardsHyperlinks
	hyperlinksOverride, hasHyperlinksOverride := false, false
	if value, ok := parseBooleanCapabilityOverride(env("PI_HYPERLINKS")); ok {
		hyperlinksOverride, hasHyperlinksOverride = value, true
		probe = func() bool { return value }
	}
	detected := detectTerminalCapabilities(env, platform, probe)
	hyperlinks := detected.hyperlinks
	if hasHyperlinksOverride {
		hyperlinks = hyperlinksOverride
	}

	images := detected.images
	// `process.env.PI_IMAGE_PROTOCOL?.toLowerCase()` in upstream: the same full
	// mapping as the keywords above (D603).
	switch imageProtocol := ai.JSLower(env("PI_IMAGE_PROTOCOL")); imageProtocol {
	case "kitty", "iterm2":
		images = imageProtocol
	case "none", "0":
		images = ""
	}
	trueColor := detected.trueColor
	if value, ok := parseBooleanCapabilityOverride(env("PI_TRUE_COLOR")); ok {
		trueColor = value
	}
	return tui.TerminalCapabilities{Images: images, TrueColor: trueColor, Hyperlinks: hyperlinks}
}

// TmuxForwardsHyperlinks asks the attached tmux client whether it re-emits OSC 8
// hyperlinks, which is what its client_termfeatures lists. Every failure reports no
// forwarding, including tmux not being installed.
//
// The budget is enforced on the clock, not only by the command's context: a
// deadline cancels the direct child, but `Output` waits for the stdout pipe to
// close, and a child that leaves a process holding it keeps the read alive long
// after the kill (D731). The reference's execSync timeout aborts at 250 ms, so
// this does too.
func TmuxForwardsHyperlinks() bool {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxTermfeaturesTimeoutMS*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", "display-message", "-p", "#{client_termfeatures}")
	type probeResult struct {
		output []byte
		err    error
	}
	done := make(chan probeResult, 1)
	go func() {
		out, err := cmd.Output()
		done <- probeResult{output: out, err: err}
	}()
	var output []byte
	select {
	case result := <-done:
		if result.err != nil {
			return false
		}
		output = result.output
	case <-ctx.Done():
		// The reader goroutine may still be blocked on the pipe; it exits when
		// the process's writers close, and the answer is already settled.
		return false
	}
	for feature := range strings.SplitSeq(string(output), ",") {
		if strings.TrimSpace(feature) == "hyperlinks" {
			return true
		}
	}
	return false
}
