package coding

import "testing"

// replaceControlCharacterRuns replaces a run of C0 *or* C1 controls with one
// space (core/utils/replace-control-character-runs.ts). A sanitizer that only
// handled C0 would leave the C1 block (0x7f-0x9f, including NEL and the CSI
// single-character introducer) in place.
func TestReplaceControlCharacterRuns(t *testing.T) {
	for _, testCase := range []struct{ name, input, want string }{
		{"plain text", "hello", "hello"},
		{"C0 run", "a\x00\x01\x02b", "a b"},
		{"C1 run", "a\u0085\u009bb", "a b"},
		{"delete", "a\x7fb", "a b"},
		{"mixed run", "a\x01\u009b\x7fb", "a b"},
		{"separate runs", "a\x01b\x02c", "a b c"},
		{"unicode kept", "a\u00e9b", "a\u00e9b"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ReplaceControlCharacterRuns(testCase.input); got != testCase.want {
				t.Fatalf("ReplaceControlCharacterRuns(%q) = %q, want %q", testCase.input, got, testCase.want)
			}
		})
	}
}

// webUrl parses with WHATWG URL, which trims C0 controls and spaces from the
// ends, drops tabs and newlines and percent-encodes other controls before
// parsing (pi v1.6.0, faac5858, utils/web-url.ts). Go's url.Parse rejects any
// control character, so a login URL read with its trailing newline was refused.
func TestWebURLPreprocessesLikeWHATWG(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://x.y/\n", "https://x.y/"},
		{"  https://x.y/a\r\n", "https://x.y/a"},
		{"https://x.y/a\tb", "https://x.y/ab"},
		{"https://x.y/\x1bz", "https://x.y/%1Bz"},
		{"\x00https://x.y/", "https://x.y/"},
	} {
		if got, ok := WebURL(tc.in); !ok || got != tc.want {
			t.Errorf("WebURL(%q) = %q, %v; want %q", tc.in, got, ok, tc.want)
		}
	}
}

// web-url.ts:9 uses `new URL(value).href`, and the WHATWG query encoder
// percent-encodes a space, a non-ASCII rune and `"`, `<`, `>` in the query
// (it leaves `|`, `^`, backtick and `+` alone). Go's url.Parse keeps the raw
// query, so the sign-in URL handed to the browser and printed in the dialog was
// not the normalized form the reference produces. D685.
func TestWebURLEncodesTheQueryLikeWHATWG(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://x/?q=a b", "https://x/?q=a%20b"},
		{"https://x/?q=\u00e9", "https://x/?q=%C3%A9"},
		{`https://x/?q="<>` + "`", "https://x/?q=%22%3C%3E`"},
		// Characters the WHATWG query set leaves alone.
		{"https://x/?q=a+b", "https://x/?q=a+b"},
		{"https://x/?q=a|b", "https://x/?q=a|b"},
		{"https://x/?q=a^b", "https://x/?q=a^b"},
		// WHATWG's special-query percent-encode set adds U+0027 for http(s).
		{"https://x/?q=a'b", "https://x/?q=a%27b"},
	} {
		if got, ok := WebURL(tc.in); !ok || got != tc.want {
			t.Errorf("WebURL(%q) = %q, %v; want %q", tc.in, got, ok, tc.want)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) utils/web-url.ts webUrl returns
// new URL(value).href for http(s) URLs. For special schemes that lowercases the
// scheme and host, drops the default port, treats backslash as a path separator
// before any query or fragment, and resolves dot segments. Go's url.Parse kept
// all of those as written, so login links opened a different path than the
// reference showed.
func TestWebURLCanonicalizesSpecialSchemeLikeWHATWG(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`https://x.y/a\b?x=1\2`, `https://x.y/a/b?x=1\2`},
		{"https://x.y/a/./b/../c", "https://x.y/a/c"},
		{"HTTPS://X.Y:443/a b?q=a b#f g", "https://x.y/a%20b?q=a%20b#f%20g"},
		{"https://x.y/a%2Fb/../c", "https://x.y/c"},
		{"https://x.y/%7e", "https://x.y/%7e"},
	} {
		if got, ok := WebURL(tc.in); !ok || got != tc.want {
			t.Errorf("WebURL(%q) = %q, %v; want %q, true", tc.in, got, ok, tc.want)
		}
	}
}
