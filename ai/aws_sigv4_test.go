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

// D758: the AWS SigV4 canonical query string sorts the ENCODED names and values,
// not the decoded ones. docs.aws.amazon.com "Create a canonical request for AWS
// Signature Version 4" step 3: "Sort the encoded parameter names by character
// code point (ASCII order)... and then sort by encoded value". Sorting the
// decoded form diverges whenever a name holds a character whose percent
// encoding reorders it, because '%' (U+0025) sorts below most printable
// characters: "z" is unreserved and "{"/"}" encode to %7B/%7D, so decoded order
// is z < { while encoded order is %7B < z. The signature the server recomputes
// differs, so the request fails AuthorizationHeaderMalformed instead of
// reaching the model.
func TestCanonicalizeAWSQuerySortsEncodedNamesAndValues(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		// "{" encodes to %7B, which sorts before the unreserved "z".
		{"z=1&%7B=2", "%7B=2&z=1"},
		{"%7B=1&z=2", "%7B=1&z=2"},
		// The same rule for two values of one name.
		{"k=z&k=%7B", "k=%7B&k=z"},
		// Unreserved characters keep their natural order, so nothing else moves.
		{"b=2&a=1", "a=1&b=2"},
		{"a=2&a=1", "a=1&a=2"},
		{"a=x+y", "a=x%2By"},
	} {
		requestURL := &url.URL{Scheme: "https", Host: "x", RawQuery: tc.raw}
		if got := canonicalizeAWSQuery(requestURL); got != tc.want {
			t.Errorf("canonicalizeAWSQuery(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
