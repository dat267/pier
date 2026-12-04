package ai

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// AWS Signature Version 4 signing for the Bedrock Converse API. The AWS SDK
// performs this internally upstream; the Go port implements the documented
// algorithm (canonical request, string to sign, derived signing key).

// AWSCredentials is one resolved AWS credential set.
type AWSCredentials struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
}

// IsZero reports whether the credential set is empty.
func (c AWSCredentials) IsZero() bool {
	return c.AccessKeyID == "" || c.SecretAccessKey == ""
}

// AWSSignatureResult is the outcome of signing one request.
type AWSSignatureResult struct {
	Authorization string
	SignedHeaders string
	Canonical     string
	StringToSign  string
	Signature     string
}

// SignAWSRequest signs an HTTP request with SigV4 for the given service and
// region, using the request body's SHA-256 hash as the payload hash. The
// request's Host header is included in the signature.
func SignAWSRequest(request *http.Request, body []byte, credentials AWSCredentials, service, region string, now time.Time) (*AWSSignatureResult, error) {
	if request == nil {
		return nil, errors.New("request is required")
	}
	if credentials.IsZero() {
		return nil, errors.New("AWS credentials are required")
	}
	amzDate := now.UTC().Format("20060102T150405Z")
	dateStamp := now.UTC().Format("20060102")

	payloadHash := sha256Hex(body)
	request.Header.Set("x-amz-date", amzDate)
	if credentials.SessionToken != "" {
		request.Header.Set("x-amz-security-token", credentials.SessionToken)
	}

	host := request.Host
	if host == "" {
		host = request.URL.Host
	}

	// Canonical headers: host, all x-amz-* headers, and content-type when set.
	headerValues := map[string]string{"host": host}
	for name, values := range request.Header {
		lower := strings.ToLower(name)
		if lower == "content-type" || strings.HasPrefix(lower, "x-amz-") {
			headerValues[lower] = strings.Join(values, ",")
		}
	}
	headerValues["x-amz-date"] = amzDate
	if credentials.SessionToken != "" {
		headerValues["x-amz-security-token"] = credentials.SessionToken
	}
	names := slices.Sorted(maps.Keys(headerValues))

	var canonicalHeaders strings.Builder
	for _, name := range names {
		canonicalHeaders.WriteString(name)
		canonicalHeaders.WriteString(":")
		canonicalHeaders.WriteString(canonicalAWSHeaderValue(headerValues[name]))
		canonicalHeaders.WriteString("\n")
	}
	signedHeaders := strings.Join(names, ";")

	canonicalURI := canonicalAWSPath(request.URL.EscapedPath())
	canonicalQuery := canonicalizeAWSQuery(request.URL)

	canonicalRequest := strings.Join([]string{
		request.Method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := strings.Join([]string{dateStamp, region, service, "aws4_request"}, "/")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	signingKey := deriveAWSSigningKey(credentials.SecretAccessKey, dateStamp, region, service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	authorization := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		credentials.AccessKeyID, scope, signedHeaders, signature)
	request.Header.Set("Authorization", authorization)

	return &AWSSignatureResult{
		Authorization: authorization,
		SignedHeaders: signedHeaders,
		Canonical:     canonicalRequest,
		StringToSign:  stringToSign,
		Signature:     signature,
	}, nil
}

// canonicalAWSPath is the canonical URI of a non-S3 service: the path as sent
// is normalized (empty and "." segments dropped, ".." pops one) and then
// URI-encoded a second time, so a "%3A" in a Bedrock model id signs as "%253A"
// (@smithy/signature-v4 getCanonicalPath with uriEscapePath).
func canonicalAWSPath(path string) string {
	var segments []string
	for segment := range strings.SplitSeq(path, "/") {
		switch segment {
		case "", ".":
		case "..":
			if len(segments) > 0 {
				segments = segments[:len(segments)-1]
			}
		default:
			segments = append(segments, awsURIEncode(segment))
		}
	}
	canonical := strings.Join(segments, "/")
	if strings.HasPrefix(path, "/") {
		canonical = "/" + canonical
	}
	if len(segments) > 0 && strings.HasSuffix(path, "/") {
		canonical += "/"
	}
	return cmp.Or(canonical, "/")
}

// canonicalAWSHeaderValue trims a header value and collapses each run of
// whitespace to one space, as the AWS SDK does before signing
// (@smithy/signature-v4: `value.trim().replace(/\s+/g, " ")`).
//
// The whitespace set is JavaScript's `\s` (jsnum.Whitespace), not the Unicode
// space set strings.Fields uses: `\s` holds U+FEFF and does not hold U+0085,
// where Unicode space is the other way round. Signing the wrong bytes makes the
// server reject a request whose header carries either character (D595).
func canonicalAWSHeaderValue(value string) string {
	fields := strings.FieldsFunc(value, jsnum.Whitespace)
	return strings.Join(fields, " ")
}

// deriveAWSSigningKey derives the SigV4 signing key.
func deriveAWSSigningKey(secret, dateStamp, region, service string) []byte {
	dateKey := hmacSHA256([]byte("AWS4"+secret), dateStamp)
	regionKey := hmacSHA256(dateKey, region)
	serviceKey := hmacSHA256(regionKey, service)
	return hmacSHA256(serviceKey, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// canonicalizeAWSQuery renders the canonical query string: each name and value
// URI-encoded (space as %20), then the ENCODED pairs sorted by name, then value
// (D758; AWS canonical-request step 3).
func canonicalizeAWSQuery(requestURL *url.URL) string {
	if requestURL == nil || requestURL.RawQuery == "" {
		return ""
	}
	// The raw query is split and decoded with the URI rule, not the HTML form rule:
	// url.ParseQuery decodes '+' as a space, which re-encodes to %20 and would
	// change the signature. AWS treats a literal '+' in the query as a plus.
	type pair struct{ name, value string }
	var pairs []pair
	for segment := range strings.SplitSeq(requestURL.RawQuery, "&") {
		if segment == "" {
			continue
		}
		rawName, rawValue, _ := strings.Cut(segment, "=")
		name, err := url.PathUnescape(rawName)
		if err != nil {
			return ""
		}
		value, err := url.PathUnescape(rawValue)
		if err != nil {
			return ""
		}
		pairs = append(pairs, pair{name: name, value: value})
	}
	// D758: the canonical request sorts the ENCODED names and values, not the
	// decoded ones (AWS "Create a canonical request" step 3). Sorting decoded
	// diverges whenever a character's percent encoding reorders it, because '%'
	// (U+0025) sorts below most printables: "z" is unreserved and "{" encodes to
	// %7B, so decoded order is z < { while encoded order is %7B < z.
	encoded := make([]pair, 0, len(pairs))
	for _, entry := range pairs {
		encoded = append(encoded, pair{name: awsURIEncode(entry.name), value: awsURIEncode(entry.value)})
	}
	sort.Slice(encoded, func(i, j int) bool {
		if encoded[i].name != encoded[j].name {
			return encoded[i].name < encoded[j].name
		}
		return encoded[i].value < encoded[j].value
	})
	parts := make([]string, 0, len(encoded))
	for _, entry := range encoded {
		parts = append(parts, entry.name+"="+entry.value)
	}
	return strings.Join(parts, "&")
}

// awsURIEncode encodes per SigV4: unreserved characters are kept, everything
// else is percent-encoded (including "/" in query values).
func awsURIEncode(value string) string {
	encoded := url.QueryEscape(value)
	encoded = strings.ReplaceAll(encoded, "+", "%20")
	encoded = strings.ReplaceAll(encoded, "%7E", "~")
	return encoded
}
