package ai

import (
	"net/url"
	"testing"
)

// AWS SigV4's canonical query is built from the raw query string: each name and
// value is URI-encoded with RFC 3986 rules, so a literal '+' is a plus and encodes
// to %2B, never a space. `url.ParseQuery` follows the HTML form rule and decodes
// '+' as a space, which re-encodes to %20 and would change the signature. The
// reference has no SigV4 code (Bedrock goes through the AWS SDK), so the
// specification is the oracle here.
func TestCanonicalizeAWSQueryTreatsPlusAsALiteral(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
	}{
		{"a=x+y", "a=x%2By"},
		{"a=+", "a=%2B"},
		{"a=%2B", "a=%2B"},
		{"a=x%20y", "a=x%20y"},
		{"a=1&b=2", "a=1&b=2"},
		{"b=2&a=1", "a=1&b=2"},
		{"a=2&a=1", "a=1&a=2"},
		{"a", "a="},
		{"a=1&", "a=1"},
	} {
		requestURL := &url.URL{Scheme: "https", Host: "x", RawQuery: tc.raw}
		if got := canonicalizeAWSQuery(requestURL); got != tc.want {
			t.Errorf("canonicalizeAWSQuery(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// pi v1.7.0 (fb0fe823) signs Bedrock through @smithy/signature-v4, which
// canonicalizes a header value with `value.trim().replace(/\s+/g, " ")`. A
// JavaScript `\s` is jsnum.Whitespace: it holds U+FEFF and does not hold
// U+0085 (NEL). Go's strings.Fields is the Unicode space set, which has it the
// other way round, so a NEL was collapsed to a space (changing the signature the
// server recomputes) and a BOM was kept (the reference collapses it).
func TestCanonicalAWSHeaderValueUsesJavaScriptWhitespace(t *testing.T) {
	cases := []struct{ value, want string }{
		{"  a   b  ", "a b"},
		{"a\tb", "a b"},
		{"a\u00A0b", "a b"},
		{"a\u2003b", "a b"},
		// JavaScript `\s`, unlike Unicode space: the BOM collapses...
		{"a\uFEFFb", "a b"},
		{"\uFEFFa\uFEFF", "a"},
		// ...and NEL does not.
		{"a\u0085b", "a\u0085b"},
		{"a\u200Bb", "a\u200Bb"},
		{"a\u180Eb", "a\u180Eb"},
		{"", ""},
		{"   ", ""},
	}
	for _, testCase := range cases {
		if got := canonicalAWSHeaderValue(testCase.value); got != testCase.want {
			t.Errorf("canonicalAWSHeaderValue(%q) = %q, want %q", testCase.value, got, testCase.want)
		}
	}
}
