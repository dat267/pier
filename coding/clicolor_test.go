package coding

import (
	"encoding/json"
	"os"
	"testing"
)

// The pinned pi prints diagnostics with chalk, whose supports-color decision
// this ports (see coding/clicolor.go). The fixture is generated from the pinned
// supports-color itself, over environments, argv searches, stream states and
// both platform branches.
// Regenerate with node coding/testdata/clicolor/generate.mjs ./pi.
func TestResolveCLIColorsMatchesTheReference(t *testing.T) {
	data, err := os.ReadFile("testdata/clicolor/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Env     map[string]string `json:"env"`
		IsTTY   bool              `json:"isTTY"`
		Args    []string          `json:"args"`
		Goos    string            `json:"goos"`
		Level   any               `json:"level"`
		Colored bool              `json:"colored"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("empty color fixture")
	}
	for index, testCase := range cases {
		env := func(name string) (string, bool) {
			value, ok := testCase.Env[name]
			return value, ok
		}
		// The fixture records Node's platform names; the decision takes Go's.
		goos := testCase.Goos
		if goos == "win32" {
			goos = "windows"
		}
		if got := ResolveCLIColors(testCase.IsTTY, env, testCase.Args, goos); got != testCase.Colored {
			t.Fatalf("case %d %v tty=%v args=%v goos=%s: got %v, want %v (level %v)",
				index, testCase.Env, testCase.IsTTY, testCase.Args, testCase.Goos, got, testCase.Colored, testCase.Level)
		}
	}
}

// pi v1.7.0 (fb0fe823) is pinned to chalk 6.0.0, which vendors its own
// supports-color (node_modules/chalk/source/vendor/supports-color/index.js)
// rather than the standalone supports-color package. Two rules differ there:
//
//   - a numeric FORCE_COLOR requests an EXACT level and is returned before the
//     TEAMCITY_VERSION, TERM=dumb and CI branches run, while the standalone
//     package only turns the number into a minimum;
//   - FORCE_COLOR must be entirely digits (`/^\d+$/`) to count, so "2abc" is
//     ignored, while the standalone package parses its leading digits with
//     parseInt and treats it as 2.
//
// The committed testdata/clicolor golden was generated from the standalone
// package, so it pinned the wrong answers for these shapes; the expected values
// below come from running the vendored module itself.
func TestResolveCLIColorsHonoursTheVendoredSupportsColor(t *testing.T) {
	lookup := func(env map[string]string) func(string) (string, bool) {
		return func(name string) (string, bool) { value, ok := env[name]; return value, ok }
	}
	for _, testCase := range []struct {
		name  string
		env   map[string]string
		args  []string
		isTTY bool
		want  bool
	}{
		// A numeric level short-circuits before TERM and TEAMCITY.
		{"3 with TERM=dumb", map[string]string{"FORCE_COLOR": "3", "TERM": "dumb"}, nil, true, true},
		{"3 with TeamCity 8", map[string]string{"FORCE_COLOR": "3", "TEAMCITY_VERSION": "8.0.0"}, nil, true, true},
		{"1 with TERM=dumb", map[string]string{"FORCE_COLOR": "1", "TERM": "dumb"}, nil, true, true},
		{"9 clamps to 3 and still colors", map[string]string{"FORCE_COLOR": "9", "TEAMCITY_VERSION": "8.0.0"}, nil, true, true},
		// FORCE_COLOR must be all digits.
		{"2abc is ignored", map[string]string{"FORCE_COLOR": "2abc"}, nil, true, false},
		{"2abc with TERM=xterm stays detected", map[string]string{"FORCE_COLOR": "2abc", "TERM": "xterm"}, nil, true, true},
		// `true` enables without naming a level, so TERM=dumb keeps the minimum
		// it established (min = forceColor || 0 = 1), the same as the standalone
		// package.
		{"true with a dumb terminal keeps the minimum", map[string]string{"FORCE_COLOR": "true", "TERM": "dumb"}, nil, true, true},
		{"true with an unknown terminal", map[string]string{"FORCE_COLOR": "true", "TERM": "unknown"}, nil, true, true},
		// The argv level flags short-circuit the same way, before TEAMCITY/TERM.
		{"--color=16m with TeamCity 8", map[string]string{"TEAMCITY_VERSION": "8.0.0"}, []string{"--color=16m"}, true, true},
		{"--color=256 with TERM=dumb", map[string]string{"TERM": "dumb"}, []string{"--color=256"}, true, true},
		// Controls: these must keep their old answers.
		{"plain dumb terminal", map[string]string{"TERM": "dumb"}, nil, true, false},
		{"TeamCity 8", map[string]string{"TEAMCITY_VERSION": "8.0.0"}, nil, true, false},
		{"numeric level on a pipe", map[string]string{"FORCE_COLOR": "2"}, nil, false, true},
		{"FORCE_COLOR=false on a terminal", map[string]string{"FORCE_COLOR": "false"}, nil, true, false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ResolveCLIColors(testCase.isTTY, lookup(testCase.env), testCase.args, "linux"); got != testCase.want {
				t.Fatalf("%v tty=%v: got %v, want %v", testCase.env, testCase.isTTY, got, testCase.want)
			}
		})
	}
}

func TestFormatCLIDiagnosticDropsColorWhenDisabled(t *testing.T) {
	previous := CLIColorsEnabled()
	SetCLIColorsEnabled(false)
	t.Cleanup(func() { SetCLIColorsEnabled(previous) })
	if got := FormatCLIDiagnostic(CLIDiagnostic{Type: "error", Message: "Unknown option: --x"}); got != "Error: Unknown option: --x" {
		t.Fatalf("plain = %q", got)
	}
	if got := FormatCLIWarning("Warning: x"); got != "Warning: x" {
		t.Fatalf("plain warning = %q", got)
	}
	SetCLIColorsEnabled(true)
	if got := FormatCLIWarning("Warning: x"); got != "\x1b[33mWarning: x\x1b[39m" {
		t.Fatalf("colored warning = %q", got)
	}
}
