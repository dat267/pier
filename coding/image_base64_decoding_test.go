package coding

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// TestDecodeImageBase64MatchesNode pins the lenient decoder the image paths use
// against Node's Buffer.from(text, "base64"), which upstream relies on
// (utils/tool-result-images.ts normalizeToolResultImages and
// core/agent-session.ts _normalizePromptImages both call
// Buffer.from(image.data, "base64")). Node ignores characters outside the
// alphabet, accepts padding or none, and takes the URL-safe alphabet too.
func TestDecodeImageBase64MatchesNode(t *testing.T) {
	cases := []struct {
		name string
		data string
		want string // hex
	}{
		{"padded", "aGVsbG8=", "68656c6c6f"},
		{"unpadded", "aGVsbG8", "68656c6c6f"},
		{"urlsafe", "a-_b", "6befdb"},
		{"standard", "a+b/", "6be6ff"},
		{"wrapped", "aGVs\nbG8=", "68656c6c6f"},
		{"spaces", "aGVs bG8=", "68656c6c6f"},
		{"tabs", "aGVs\tbG8=", "68656c6c6f"},
		{"stops-at-padding", "aG=sbG8", "68"},
		{"single-char-dropped", "a", ""},
		// Node truncates each UTF-16 code unit to its low byte before decoding,
		// so a non-ASCII character whose low byte is a base64 letter IS that
		// letter: U+0141 ("Ł") is 0x41, and the payload grows. A low byte of
		// 0x3D ends it like a pad, and 0x00 is skipped like any other
		// character outside the alphabet.
		{"low-byte-letter", "QUJD\u0141QUJD", "414243010509"},
		{"low-byte-pad", "QUJD\u013dQUJD", "414243"},
		{"low-byte-nul", "QUJD\u0100QUJD", "414243414243"},
		{"astral-low-byte", "QUJD\U0001F600", "414243"},
		{"empty", "", ""},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			data, ok := DecodeImageBase64(test.data)
			if !ok {
				t.Fatalf("%q was rejected", test.data)
			}
			if got := hex.EncodeToString(data); got != test.want {
				t.Errorf("decoded %q to %s, want %s", test.data, got, test.want)
			}
		})
	}
}

// TestToolResultImagesNormalizeUnpaddedAndURLSafeBase64 pins that an image
// block reaches the same size limits whatever base64 alphabet carried it.
// Upstream decodes with Buffer.from(data, "base64"), so an unpadded payload is
// the same image and goes through processImage, which resizes it under the
// 4.5MB inline cap.
func TestToolResultImagesNormalizeUnpaddedAndURLSafeBase64(t *testing.T) {
	raw := noisyPNG(t, 300, 300)
	standard := base64.StdEncoding.EncodeToString(raw)
	unpadded := strings.TrimRight(standard, "=")
	urlsafe := strings.NewReplacer("+", "-", "/", "_").Replace(unpadded)
	for _, test := range []struct{ name, data string }{
		{"standard", standard},
		{"unpadded", unpadded},
		{"urlsafe", urlsafe},
	} {
		t.Run(test.name, func(t *testing.T) {
			content := ai.UserContentList{ai.ImageContent{Data: test.data, MimeType: "image/png"}}
			normalized, changed := NormalizeToolResultImages(content, nil)
			if len(normalized) != 1 {
				t.Fatalf("normalized = %d blocks", len(normalized))
			}
			block, ok := normalized[0].(ai.ImageContent)
			if !ok {
				t.Fatalf("normalized block = %T", normalized[0])
			}
			decoded, err := base64.StdEncoding.DecodeString(block.Data)
			if err != nil {
				t.Fatalf("normalized data is not standard base64: %v", err)
			}
			if len(decoded) != len(raw) {
				t.Errorf("%s: normalized image is %d bytes, want the original %d (changed=%v)",
					test.name, len(decoded), len(raw), changed)
			}
		})
	}
}

// pi v1.4.0 (4a080252), utils/mime.ts detectSupportedImageMimeType.
// Regenerate:
//
//	node --experimental-strip-types coding/testdata/image-mime/generate.mjs ./pi > coding/testdata/image-mime/golden.json
func TestDetectSupportedImageMimeTypeMatchesUpstream(t *testing.T) {
	raw, err := os.ReadFile("testdata/image-mime/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []struct {
		Name     string  `json:"name"`
		Hex      string  `json:"hex"`
		Expected *string `json:"expected"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	if len(fixtures) == 0 {
		t.Fatal("empty image-mime corpus")
	}
	for _, fixture := range fixtures {
		t.Run(fixture.Name, func(t *testing.T) {
			buffer, err := hex.DecodeString(fixture.Hex)
			if err != nil {
				t.Fatal(err)
			}
			got := DetectSupportedImageMimeType(buffer)
			want := ""
			if fixture.Expected != nil {
				want = *fixture.Expected
			}
			if got != want {
				t.Fatalf("mime = %q, want %q", got, want)
			}
		})
	}
}
