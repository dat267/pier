package ai

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/dat267/pier/internal/boundedio"
)

// oauthDocumentBodyLimit bounds one OAuth document this package reads from an
// authorization or token endpoint, and openRouterImagesBodyLimit bounds one
// image-generation response (D341).
const (
	oauthDocumentBodyLimit    = 1 << 20
	openRouterImagesBodyLimit = 8 << 20
)

// tokenErrorDetail is the text a failed token request reports after its status,
// which the reference spells `${body || response.statusText}`
// (openai-chatgpt.ts:139, openai-codex.ts:125). In JavaScript only the empty
// string is falsy, so a whitespace-only body is kept as it is and the reason
// phrase is used only for a truly empty one.
func tokenErrorDetail(body []byte, response *http.Response) string {
	if text := string(body); text != "" {
		return text
	}
	if response != nil {
		if phrase := strings.TrimSpace(strings.TrimPrefix(response.Status, strconv.Itoa(response.StatusCode))); phrase != "" {
			return phrase
		}
		if phrase := http.StatusText(response.StatusCode); phrase != "" {
			return phrase
		}
	}
	return "unknown error"
}

// readCappedDocument reads a response body of at most limit bytes and reports
// both the bytes read and a protocol error. D341 requires a successful remote
// JSON document to fail at its cap instead of being read as a silent prefix,
// and an interrupted read must not look like a short document. The bytes
// stay available so an error response can still be reported from the part of
// its body that arrived.
func readCappedDocument(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(data)) > limit {
		return data[:limit], fmt.Errorf("%w: more than %d bytes", boundedio.ErrTooLarge, limit)
	}
	return data, err
}
