package coding

import (
	"cmp"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Cases ported from packages/tui/test/terminal-image.test.ts, for the hyperlink half
// of detectCapabilitiesFromEnvironment that this port keeps.
func TestHyperlinksSupported(t *testing.T) {
	cases := []struct {
		name     string
		env      map[string]string
		platform string
		tmux     bool
		want     bool
	}{
		{name: "nothing set", want: false},
		{name: "herdr", env: map[string]string{"TERM_PROGRAM": "herdr"}, want: true},
		{
			// Herdr may inherit another terminal's variables, so it is checked first.
			name: "herdr beats a leaked kitty window id",
			env:  map[string]string{"TERM_PROGRAM": "herdr", "KITTY_WINDOW_ID": "1"},
			want: true,
		},
		{name: "kitty by window id", env: map[string]string{"KITTY_WINDOW_ID": "1"}, want: true},
		{name: "kitty by term program", env: map[string]string{"TERM_PROGRAM": "kitty"}, want: true},
		{name: "rex", env: map[string]string{"TERM_PROGRAM": "rex"}, want: true},
		{name: "ghostty by term program", env: map[string]string{"TERM_PROGRAM": "ghostty"}, want: true},
		{name: "ghostty by term", env: map[string]string{"TERM": "xterm-ghostty"}, want: true},
		{name: "ghostty by resources dir", env: map[string]string{"GHOSTTY_RESOURCES_DIR": "/x"}, want: true},
		{name: "wezterm by pane", env: map[string]string{"WEZTERM_PANE": "0"}, want: true},
		{name: "wezterm by term program", env: map[string]string{"TERM_PROGRAM": "WezTerm"}, want: true},
		{name: "warp by session id", env: map[string]string{"WARP_SESSION_ID": "x"}, want: true},
		{name: "warp by terminal session uuid", env: map[string]string{"WARP_TERMINAL_SESSION_UUID": "x"}, want: true},
		{name: "warp by term program", env: map[string]string{"TERM_PROGRAM": "WarpTerminal"}, want: true},
		{name: "iterm by session id", env: map[string]string{"ITERM_SESSION_ID": "w0t0p0"}, want: true},
		{name: "iterm by term program", env: map[string]string{"TERM_PROGRAM": "iTerm.app"}, want: true},
		{name: "windows terminal", env: map[string]string{"WT_SESSION": "x"}, want: true},
		{name: "alacritty", env: map[string]string{"TERM_PROGRAM": "alacritty"}, want: true},
		// pi v1.5.2 (b4afdddf) terminal-image.ts: Alacritty does not set
		// TERM_PROGRAM. It sets TERM=alacritty when its terminfo entry is
		// installed and ALACRITTY_WINDOW_ID on Unix and macOS.
		{name: "alacritty by term", env: map[string]string{"TERM": "alacritty"}, want: true},
		{name: "alacritty by term suffix", env: map[string]string{"TERM": "alacritty-direct"}, want: true},
		{name: "alacritty by window id", env: map[string]string{"ALACRITTY_WINDOW_ID": "1"}, want: true},
		{name: "vscode", env: map[string]string{"TERM_PROGRAM": "vscode"}, want: true},
		{name: "zed", env: map[string]string{"TERM_PROGRAM": "zed"}, want: true},
		{name: "screen does not forward", env: map[string]string{"TERM": "screen-256color"}, want: false},
		{
			name: "screen wins over what is inside it",
			env:  map[string]string{"TERM": "screen-256color", "KITTY_WINDOW_ID": "1"},
			want: false,
		},
		{name: "tmux asks the client", env: map[string]string{"TMUX": "/tmp/tmux-0,1,0"}, tmux: true, want: true},
		{name: "tmux client without the feature", env: map[string]string{"TMUX": "/tmp/tmux-0,1,0"}, tmux: false, want: false},
		{name: "tmux by term", env: map[string]string{"TERM": "tmux-256color"}, tmux: true, want: true},
		{name: "jediterm does not forward", env: map[string]string{"TERMINAL_EMULATOR": "JetBrains-JediTerm"}, want: false},
		{name: "unknown windows console", env: map[string]string{"TERM": "xterm-256color"}, platform: "windows", want: false},
		{name: "unknown terminal", env: map[string]string{"TERM": "xterm-256color"}, want: false},
		{name: "apple terminal", env: map[string]string{"TERM_PROGRAM": "Apple_Terminal"}, want: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			platform := cmp.Or(testCase.platform, "linux")
			probeCalls := 0
			probe := func() bool {
				probeCalls++
				return testCase.tmux
			}
			env := func(key string) string { return testCase.env[key] }
			if got := HyperlinksSupported(env, platform, probe); got != testCase.want {
				t.Fatalf("HyperlinksSupported = %v, want %v", got, testCase.want)
			}
			// The probe costs a subprocess, so only tmux may reach for it.
			wantCalls := 0
			if testCase.env["TMUX"] != "" || strings.HasPrefix(strings.ToLower(testCase.env["TERM"]), "tmux") {
				wantCalls = 1
			}
			if probeCalls != wantCalls {
				t.Fatalf("tmux probe calls = %d, want %d", probeCalls, wantCalls)
			}
		})
	}
}

// Cases ported from packages/tui/test/terminal-image.test.ts detectCapabilities,
// covering the image protocol and the PI_* overrides.
func TestDetectTerminalCapabilities(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		env        map[string]string
		platform   string
		tmux       bool
		wantImages string
		wantTrue   bool
		wantLinks  bool
	}{
		{name: "unknown terminal", env: map[string]string{"TERM": "xterm-256color"}},
		{name: "kitty", env: map[string]string{"KITTY_WINDOW_ID": "1"}, wantImages: "kitty", wantTrue: true, wantLinks: true},
		{name: "ghostty", env: map[string]string{"TERM_PROGRAM": "ghostty"}, wantImages: "kitty", wantTrue: true, wantLinks: true},
		{name: "wezterm", env: map[string]string{"TERM_PROGRAM": "wezterm"}, wantImages: "kitty", wantTrue: true, wantLinks: true},
		{name: "warp", env: map[string]string{"TERM_PROGRAM": "WarpTerminal"}, wantImages: "kitty", wantTrue: true, wantLinks: true},
		{name: "iterm2", env: map[string]string{"TERM_PROGRAM": "iterm.app"}, wantImages: "iterm2", wantTrue: true, wantLinks: true},
		{name: "herdr", env: map[string]string{"TERM_PROGRAM": "herdr", "KITTY_WINDOW_ID": "1"}, wantImages: "kitty", wantLinks: true},
		// Rex implements enough of the Kitty graphics protocol for pi's images
		// and forwards OSC 8; a leaked KITTY_WINDOW_ID must not decide it
		// (upstream 0ed1b0431 and 396ecd7b8, #11131).
		{name: "rex", env: map[string]string{"TERM_PROGRAM": "rex", "TERM": "xterm-256color"}, wantImages: "kitty", wantTrue: true, wantLinks: true},
		{name: "rex with a leaked kitty window id", env: map[string]string{"TERM_PROGRAM": "rex", "KITTY_WINDOW_ID": "1"}, wantImages: "kitty", wantTrue: true, wantLinks: true},
		// Orca advertises Kitty graphics only through ORCA_IMAGE_PROTOCOL; both
		// signals are required (pi v1.5.0 terminal-image.ts).
		{name: "orca with the image protocol", env: map[string]string{"TERM_PROGRAM": "Orca", "ORCA_IMAGE_PROTOCOL": "kitty"}, wantImages: "kitty", wantTrue: true, wantLinks: true},
		{name: "orca without the image protocol", env: map[string]string{"TERM_PROGRAM": "Orca"}},
		{name: "windows terminal", env: map[string]string{"WT_SESSION": "x"}, wantTrue: true, wantLinks: true},
		{name: "tmux keeps no images", env: map[string]string{"TMUX": "/tmp/t,1,0", "TERM_PROGRAM": "ghostty"}, tmux: true, wantLinks: true},
		// screen drops 24-bit color unless its own `truecolor` option is on, which
		// an inherited COLORTERM cannot tell: only a TERM ending in "-direct" means
		// screen itself runs with it. tmux keeps the hint. The two were one branch
		// (pi v1.8.0 d87e3273f, terminal-image.ts).
		{name: "screen with an inherited COLORTERM", env: map[string]string{"TERM": "screen-256color", "COLORTERM": "truecolor"}},
		{name: "screen-direct", env: map[string]string{"TERM": "screen-direct"}, wantTrue: true},
		{name: "tmux with an inherited COLORTERM", env: map[string]string{"TERM": "tmux-256color", "COLORTERM": "truecolor"}, wantTrue: true},
		{
			name:       "PI_IMAGE_PROTOCOL and PI_TRUE_COLOR override",
			env:        map[string]string{"PI_IMAGE_PROTOCOL": "kitty", "PI_TRUE_COLOR": "1", "PI_HYPERLINKS": "1"},
			wantImages: "kitty", wantTrue: true, wantLinks: true,
		},
		{
			name:       "PI_IMAGE_PROTOCOL none clears a detected protocol",
			env:        map[string]string{"TERM_PROGRAM": "iterm.app", "PI_IMAGE_PROTOCOL": "none"},
			wantImages: "", wantTrue: true, wantLinks: true,
		},
		{
			name:       "PI_IMAGE_PROTOCOL auto keeps detection",
			env:        map[string]string{"TERM_PROGRAM": "ghostty", "PI_IMAGE_PROTOCOL": "auto"},
			wantImages: "kitty", wantTrue: true, wantLinks: true,
		},
		{
			name:       "PI_HYPERLINKS 0 forces hyperlinks off without probing",
			env:        map[string]string{"TMUX": "/tmp/t,1,0", "PI_HYPERLINKS": "0", "PI_IMAGE_PROTOCOL": "kitty", "PI_TRUE_COLOR": "0"},
			tmux:       true,
			wantImages: "kitty", wantTrue: false, wantLinks: false,
		},
		{
			name:       "rex honors PI_HYPERLINKS 0",
			env:        map[string]string{"TERM_PROGRAM": "rex", "PI_HYPERLINKS": "0"},
			wantImages: "kitty", wantTrue: true, wantLinks: false,
		},
		{
			name:       "PI_TRUE_COLOR 0 overrides a detected truecolor",
			env:        map[string]string{"KITTY_WINDOW_ID": "1", "PI_TRUE_COLOR": "0"},
			wantImages: "kitty", wantTrue: false, wantLinks: true,
		},
		{
			// A keyword is matched after `?.toLowerCase()`, the FULL JavaScript
			// mapping (D603). U+0130 lowers to "i" plus a combining dot there, so
			// it never equals "iterm.app"; strings.ToLower folds it to plain "i"
			// and wrongly recognises the terminal.
			name: "dotted capital I is not iterm",
			env:  map[string]string{"TERM_PROGRAM": "\u0130TERM.APP"},
		},
		{
			name: "dotted capital I is not jediterm",
			env:  map[string]string{"TERMINAL_EMULATOR": "JETBRA\u0130NS-JEDITERM"},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			platform := cmp.Or(testCase.platform, "linux")
			env := func(key string) string { return testCase.env[key] }
			probeCalls := 0
			got := DetectTerminalCapabilities(env, platform, func() bool {
				probeCalls++
				return testCase.tmux
			})
			if got.Images != testCase.wantImages || got.TrueColor != testCase.wantTrue || got.Hyperlinks != testCase.wantLinks {
				t.Fatalf("caps = %+v, want images=%q trueColor=%v hyperlinks=%v", got, testCase.wantImages, testCase.wantTrue, testCase.wantLinks)
			}
			// PI_HYPERLINKS answers before any detection, so this tmux environment
			// would probe once without the override.
			if testCase.env["PI_HYPERLINKS"] == "0" && probeCalls != 0 {
				t.Fatalf("PI_HYPERLINKS=0 ran the tmux probe %d times", probeCalls)
			}
		})
	}
}

// D731: the tmux probe gives up after 250 ms, as the reference's execSync
// timeout does. exec.CommandContext alone does not bound it: the deadline kills
// the direct child but `Output` keeps reading the pipe until every writer
// closes it, so a `tmux` wrapper or a child that leaves a process holding
// stdout held startup for as long as that process lived. Measured 3 s here
// where Node's execSync throws ETIMEDOUT at 254 ms.
//
// Reference: pi v1.7.0 (fb0fe823), packages/tui/src/terminal-image.ts:55-69.
//
// Test: TestTmuxForwardsHyperlinksGivesUpAtTheTimeout
func TestTmuxForwardsHyperlinksGivesUpAtTheTimeout(t *testing.T) {
	dir := t.TempDir()
	previousPath, hadPath := os.LookupEnv("PATH")
	t.Cleanup(func() {
		if hadPath {
			os.Setenv("PATH", previousPath)
		} else {
			os.Unsetenv("PATH")
		}
	})
	writeStub := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.Setenv("PATH", dir+string(os.PathListSeparator)+previousPath)

	// A stub that outlives the budget. The assertion is on the wall clock, so
	// the sleeper must be long enough that finishing it is unmistakable.
	writeStub("#!/bin/sh\nsleep 3\necho hyperlinks\n")
	start := time.Now()
	if got := TmuxForwardsHyperlinks(); got {
		t.Fatalf("TmuxForwardsHyperlinks = true for a timed-out probe")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("probe took %v, want it bounded near 250ms", elapsed)
	}

	// A stub that exits at once but leaves a child holding stdout: the pipe stays
	// open, which is the shape CommandContext alone does not bound.
	writeStub("#!/bin/sh\n(sleep 3; echo late) &\nexit 0\n")
	start = time.Now()
	if got := TmuxForwardsHyperlinks(); got {
		t.Fatalf("TmuxForwardsHyperlinks = true for a backgrounded-output probe")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("backgrounded probe took %v, want it bounded near 250ms", elapsed)
	}
}

// Reference: pi v1.10.0 23b38e60d packages/tui/src/terminal-image.ts:62
// trims each tmux client_termfeatures entry with JavaScript String.trim, which
// strips U+FEFF but not U+0085. Go's strings.TrimSpace does the opposite.
func TestTmuxForwardsHyperlinksTrimsLikeJavaScript(t *testing.T) {
	dir := t.TempDir()
	previousPath, hadPath := os.LookupEnv("PATH")
	t.Cleanup(func() {
		if hadPath {
			os.Setenv("PATH", previousPath)
		} else {
			os.Unsetenv("PATH")
		}
	})
	os.Setenv("PATH", dir+string(os.PathListSeparator)+previousPath)
	script := filepath.Join(dir, "tmux")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec cat \"$0.out\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		name  string
		bytes []byte
		want  bool
	}{
		{"BOM is whitespace", []byte("\xef\xbb\xbfhyperlinks\n"), true},
		{"NEL is not whitespace", []byte("\xc2\x85hyperlinks\n"), false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if err := os.WriteFile(script+".out", testCase.bytes, 0o600); err != nil {
				t.Fatal(err)
			}
			if got := TmuxForwardsHyperlinks(); got != testCase.want {
				t.Fatalf("TmuxForwardsHyperlinks = %v, want %v", got, testCase.want)
			}
		})
	}
}
