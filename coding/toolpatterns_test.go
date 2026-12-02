package coding

import "testing"

// Upstream's `--tools` and `--exclude-tools` entries are names or patterns, where `*` matches any
// run of characters (for example `mcp__radius__*`).
func TestToolNameMatchesPattern(t *testing.T) {
	cases := []struct {
		entry string
		name  string
		want  bool
	}{
		{entry: "read", name: "read", want: true},
		{entry: "read", name: "write", want: false},
		{entry: "mcp__radius__*", name: "mcp__radius__search", want: true},
		{entry: "mcp__radius__*", name: "mcp__other__search", want: false},
		{entry: "mcp__*", name: "mcp__radius__search", want: true},
		{entry: "*__search", name: "mcp__radius__search", want: true},
		{entry: "*", name: "anything", want: true},
		{entry: "re*", name: "read", want: true},
		{entry: "re*d", name: "read", want: true},
		{entry: "re*x", name: "read", want: false},
		{entry: "*a*b*", name: "xaaybz", want: true},
		// A star matches nothing too, so the pattern needs the letters in order.
		{entry: "*a*b*", name: "xb", want: false},
		{entry: "a*b", name: "ab", want: true},
		{entry: "read", name: "mcp__radius__read", want: false},
	}
	for _, testCase := range cases {
		if got := ToolNameMatchesPattern(testCase.entry, testCase.name); got != testCase.want {
			t.Errorf("ToolNameMatchesPattern(%q, %q) = %v, want %v", testCase.entry, testCase.name, got, testCase.want)
		}
	}
}

func TestMatchesAnyToolPattern(t *testing.T) {
	entries := []string{"read", "mcp__radius__*"}
	if !matchesAnyToolPattern(entries, "mcp__radius__search") {
		t.Fatal("a matching pattern was missed")
	}
	if matchesAnyToolPattern(entries, "write") {
		t.Fatal("an unrelated tool matched")
	}
	if matchesAnyToolPattern(nil, "read") {
		t.Fatal("an empty selection matched")
	}
}

// pi v1.7.0 (fb0fe823) core/mcp-servers.ts toolPatternRegExp joins the pattern's
// `*`-split parts with `.*`, and a JavaScript `.` matches every character
// except a line terminator (LF, CR, U+2028, U+2029). A star therefore cannot
// span a line break. A server can offer a tool whose name contains one, since
// upstream derives that name from the server's own `tools/list` reply.
func TestToolNameMatchesPatternDoesNotLetAStarSpanALineBreak(t *testing.T) {
	cases := []struct {
		entry string
		name  string
		want  bool
	}{
		// Every one of the four terminators blocks the star.
		{entry: "*", name: "a\nb", want: false},
		{entry: "*", name: "a\rb", want: false},
		{entry: "*", name: "a\u2028b", want: false},
		{entry: "*", name: "a\u2029b", want: false},
		{entry: "a*b", name: "a\nb", want: false},
		{entry: "a*", name: "a\n", want: false},
		{entry: "*a", name: "\na", want: false},
		// A literal terminator in the pattern still matches itself.
		{entry: "a\n*", name: "a\nb", want: true},
		// Characters a JavaScript `.` does match keep matching.
		{entry: "*", name: "a\tb", want: true},
		{entry: "*", name: "a\u0085b", want: true},
		{entry: "*", name: "a b", want: true},
		{entry: "*", name: "ab", want: true},
	}
	for _, testCase := range cases {
		if got := ToolNameMatchesPattern(testCase.entry, testCase.name); got != testCase.want {
			t.Errorf("ToolNameMatchesPattern(%q, %q) = %v, want %v", testCase.entry, testCase.name, got, testCase.want)
		}
	}
}

// The MCP `toolExposure` matcher compiles the same `*`-pattern into a Go regexp,
// where `.` does match a line break. A server tool named `run\nrm` must not be
// matched by `*` when the reference's `.*` stops at the break.
func TestMcpToolExposurePatternCannotSpanALineBreak(t *testing.T) {
	direct, hidden := McpExposureDirect, McpExposureHidden
	config := &McpServerConfig{
		Exposure:          &hidden,
		ToolExposure:      map[string]McpExposure{"*": direct},
		toolExposureOrder: []string{"*"},
	}
	for _, name := range []string{"plain", "a\nb", "a\rb", "a\u2028b", "a\u2029b", "a\tb"} {
		want := McpExposureDirect
		switch name {
		case "a\nb", "a\rb", "a\u2028b", "a\u2029b":
			want = McpExposureHidden
		}
		if got := McpToolExposure(config, name); got != want {
			t.Errorf("McpToolExposure(%q) = %q, want %q", name, got, want)
		}
	}
}

// The selection matcher runs once per registered tool on every request, so the
// line-terminator check must not compile a regexp on the common path (D594).
func BenchmarkMatchesAnyToolPattern(b *testing.B) {
	entries := []string{"read", "mcp__radius__*", "mcp__*__list", "*", "a*b*c"}
	names := []string{"read", "write", "mcp__radius__search", "mcp__github__list_issues"}
	b.ReportAllocs()
	for b.Loop() {
		for _, name := range names {
			matchesAnyToolPattern(entries, name)
		}
	}
}
