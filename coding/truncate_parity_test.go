package coding

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

type truncateFixtureResult struct {
	Content               string  `json:"content"`
	Truncated             bool    `json:"truncated"`
	TruncatedBy           *string `json:"truncatedBy"`
	TotalLines            int     `json:"totalLines"`
	TotalBytes            int     `json:"totalBytes"`
	OutputLines           int     `json:"outputLines"`
	OutputBytes           int     `json:"outputBytes"`
	LastLinePartial       bool    `json:"lastLinePartial"`
	FirstLineExceedsLimit bool    `json:"firstLineExceedsLimit"`
	MaxLines              int64   `json:"maxLines"`
	MaxBytes              int     `json:"maxBytes"`
}

type truncateFixtureLineResult struct {
	Text          string `json:"text"`
	WasTruncated  bool   `json:"wasTruncated"`
	TextSHA256    string `json:"-"`
	ExpectedBytes int    `json:"-"`
}

// pi v1.4.0 core/tools/truncate.ts drives every tool's output limits. The
// corpus executes the pinned functions over head, tail, line, middle and size
// cases. Regenerate:
// node coding/testdata/truncate/generate.mjs ./pi > coding/testdata/truncate/golden.json
func TestTruncationMatchesUpstream(t *testing.T) {
	raw, err := os.ReadFile("testdata/truncate/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		Content string `json:"content"`
		Options struct {
			MaxLines *int64 `json:"maxLines"`
			MaxBytes *int   `json:"maxBytes"`
		} `json:"options"`
		Line     string `json:"line"`
		MaxChars *int   `json:"maxChars"`
		Bytes    int    `json:"bytes"`
		SavePath string `json:"savePath"`
		Blocks   []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			MimeType string `json:"mimeType"`
			Repeat   *struct {
				Char  string `json:"char"`
				Count int    `json:"count"`
			} `json:"repeat"`
		} `json:"blocks"`
		SaveError      bool            `json:"saveError"`
		FullOutputPath *string         `json:"fullOutputPath"`
		MaxBytes       *int            `json:"maxBytes"`
		Expected       json.RawMessage `json:"expected"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("empty truncate corpus")
	}
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			switch test.Kind {
			case "size":
				var want string
				if err := json.Unmarshal(test.Expected, &want); err != nil {
					t.Fatal(err)
				}
				if got := FormatSize(int64(test.Bytes)); got != want {
					t.Errorf("FormatSize(%d) = %q, want %q", test.Bytes, got, want)
				}
			case "line":
				var want truncateFixtureLineResult
				if err := json.Unmarshal(test.Expected, &want); err != nil {
					t.Fatal(err)
				}
				maxChars := GrepMaxLineLength
				if test.MaxChars != nil {
					maxChars = *test.MaxChars
				}
				got := TruncateLine(test.Line, maxChars)
				if got.Text != want.Text || got.WasTruncated != want.WasTruncated {
					t.Errorf("TruncateLine = %+v, want %+v", got, want)
				}
			case "mcp":
				// Middle truncation moved into the pin's mcp package behind
				// limitMcpContent, which caps at a fixed budget, so the behavior
				// is pinned through that entry point.
				var want string
				if err := json.Unmarshal(test.Expected, &want); err != nil {
					t.Fatal(err)
				}
				limited, _ := LimitMcpContent(
					[]ai.Content{ai.TextContent{Text: test.Content}},
					func([]byte, string) (string, error) { return test.SavePath, nil },
				)
				var got strings.Builder
				for _, block := range limited {
					if text, ok := block.(ai.TextContent); ok {
						got.WriteString(text.Text)
					}
				}
				if got.String() != want {
					t.Errorf("LimitMcpContent = %q, want %q", got.String(), want)
				}
			case "mcp-blocks":
				// The truncated result keeps the text and the images and drops
				// every other block, and a failing saver only changes the notice.
				var want string
				if err := json.Unmarshal(test.Expected, &want); err != nil {
					t.Fatal(err)
				}
				var content []ai.Content
				for _, block := range test.Blocks {
					switch block.Type {
					case "text":
						text := block.Text
						if block.Repeat != nil {
							text = strings.Repeat(block.Repeat.Char, block.Repeat.Count)
						}
						content = append(content, ai.TextContent{Text: text})
					case "image":
						content = append(content, ai.ImageContent{Data: "cG5nLWJ5dGVz", MimeType: block.MimeType})
					default:
						// The pin's only non-text non-image block is a resource
						// link; pier converts those to text before limiting, so a
						// thinking block stands in for the dropped-kind rule.
						content = append(content, ai.ThinkingContent{Thinking: "dropped"})
					}
				}
				save := func([]byte, string) (string, error) { return test.SavePath, nil }
				if test.SaveError {
					save = func([]byte, string) (string, error) { return "", errors.New("disk full") }
				}
				limited, path := LimitMcpContent(content, save)
				var blocks []map[string]string
				for _, block := range limited {
					switch typed := block.(type) {
					case ai.TextContent:
						blocks = append(blocks, map[string]string{"type": "text", "text": typed.Text})
					case ai.ImageContent:
						blocks = append(blocks, map[string]string{"type": "image", "mimeType": typed.MimeType})
					}
				}
				var wantBlocks []map[string]string
				if err := json.Unmarshal([]byte(want), &wantBlocks); err != nil {
					t.Fatal(err)
				}
				// Key order differs between the two encoders; compare the blocks.
				if !reflect.DeepEqual(blocks, wantBlocks) {
					got, _ := json.Marshal(blocks)
					t.Errorf("LimitMcpContent blocks = %s, want %s", got, want)
				}
				if (path == nil) != (test.FullOutputPath == nil) || (path != nil && *path != *test.FullOutputPath) {
					t.Errorf("fullOutputPath = %v, want %v", path, test.FullOutputPath)
				}
			default:
				var want truncateFixtureResult
				if err := json.Unmarshal(test.Expected, &want); err != nil {
					t.Fatal(err)
				}
				options := TruncationOptions{}
				if test.Options.MaxLines != nil {
					options.MaxLines = *test.Options.MaxLines
				}
				if test.Options.MaxBytes != nil {
					options.MaxBytes = *test.Options.MaxBytes
				}
				var got TruncationResult
				if strings.HasPrefix(test.Name, "tail/") {
					got = TruncateTail(test.Content, options)
				} else {
					got = TruncateHead(test.Content, options)
				}
				wantBy := ""
				if want.TruncatedBy != nil {
					wantBy = *want.TruncatedBy
				}
				gotSummary := summarizeTruncation(got)
				wantSummary := summarizeTruncation(TruncationResult{
					Content: want.Content, Truncated: want.Truncated, TruncatedBy: TruncatedBy(wantBy),
					TotalLines: want.TotalLines, TotalBytes: want.TotalBytes,
					OutputLines: want.OutputLines, OutputBytes: want.OutputBytes,
					LastLinePartial: want.LastLinePartial, FirstLineExceedsLimit: want.FirstLineExceedsLimit,
					MaxLines: want.MaxLines, MaxBytes: want.MaxBytes,
				})
				if gotSummary != wantSummary {
					t.Errorf("result = %+v, want %+v (content sha %s vs %s)",
						gotSummary, wantSummary, shortSHA(got.Content), shortSHA(want.Content))
				}
			}
		})
	}
}

// truncateSummary is a comparable projection of a TruncationResult: the
// truncatedBy pointer is compared by value, since JSON null and "lines"/"bytes"
// are the only states.
type truncateSummary struct {
	Content               string
	Truncated             bool
	TruncatedBy           string
	TotalLines            int
	TotalBytes            int
	OutputLines           int
	OutputBytes           int
	LastLinePartial       bool
	FirstLineExceedsLimit bool
	MaxLines              int64
	MaxBytes              int
}

func summarizeTruncation(result TruncationResult) truncateSummary {
	return truncateSummary{
		Content: result.Content, Truncated: result.Truncated, TruncatedBy: string(result.TruncatedBy),
		TotalLines: result.TotalLines, TotalBytes: result.TotalBytes,
		OutputLines: result.OutputLines, OutputBytes: result.OutputBytes,
		LastLinePartial: result.LastLinePartial, FirstLineExceedsLimit: result.FirstLineExceedsLimit,
		MaxLines: result.MaxLines, MaxBytes: result.MaxBytes,
	}
}

func shortSHA(value string) string {
	sum := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x/%d", sum[:6], len(value))
}

// Reference: pi v1.4.0 core/tools/truncate.ts, `truncateLine(line, maxChars)`:
// the default applies to an omitted argument only, so an explicit 0 truncates
// everything and keeps the suffix. The port treated 0 as "use the default".
func TestTruncateLineZeroLimit(t *testing.T) {
	result := TruncateLine("abcdef", 0)
	if !result.WasTruncated || result.Text != "... [truncated]" {
		t.Fatalf("TruncateLine(abcdef, 0) = %+v", result)
	}
	if got := TruncateLine("abc", 3); got.WasTruncated || got.Text != "abc" {
		t.Fatalf("TruncateLine(abc, 3) = %+v", got)
	}
}

// D517: pi v1.6.0 (faac5858) core/tools/truncate.ts sliceHead keeps at most
// maxUnits UTF-16 code units without splitting a surrogate pair, and
// truncateLine compares `line.length`. The port keeps that result while reading
// only the bytes it keeps: it no longer encodes the whole text to UTF-16, and
// invalid UTF-8 in the kept prefix still becomes U+FFFD byte by byte.
func TestSliceHeadKeepsWholeCharactersAndScansOnlyThePrefix(t *testing.T) {
	for _, tc := range []struct {
		text     string
		maxUnits int
		want     string
	}{
		{"abcdef", 3, "abc"},
		{"abc", 10, "abc"},
		{"a😀b", 2, "a"}, // the pair would be split: the character is left out
		{"a😀b", 3, "a😀"},
		{"héllo", 2, "hé"},
		{"ab\xffcd", 4, "ab�c"}, // an invalid byte decodes to U+FFFD
		{"ab�cd", 4, "ab�c"},
		{"abc", 0, ""},
		{"abc", -1, ""},
	} {
		if got := SliceHead(tc.text, tc.maxUnits); got != tc.want {
			t.Errorf("SliceHead(%q, %d) = %q, want %q", tc.text, tc.maxUnits, got, tc.want)
		}
	}
	// `"".length <= -1` is false upstream, so a negative limit truncates even
	// an empty line; a zero limit keeps it whole.
	if got := TruncateLine("", -1); !got.WasTruncated || got.Text != "... [truncated]" {
		t.Fatalf(`TruncateLine("", -1) = %+v`, got)
	}
	if got := TruncateLine("", 0); got.WasTruncated || got.Text != "" {
		t.Fatalf(`TruncateLine("", 0) = %+v`, got)
	}
	if got := TruncateLine("a😀", 2); !got.WasTruncated || got.Text != "a... [truncated]" {
		t.Fatalf(`TruncateLine("a😀", 2) = %+v`, got)
	}

	// A megabyte line costs the kept prefix, not the line.
	for name, line := range map[string]string{
		"ascii": strings.Repeat("hello world, some grep output line ", 30000),
		"mixed": strings.Repeat("héllo wörld 😀 ", 70000),
	} {
		if allocs := testing.AllocsPerRun(10, func() { _ = SliceHead(line, 2000) }); allocs != 0 {
			t.Errorf("%s: SliceHead allocated %v times, want 0", name, allocs)
		}
	}
}

// pi v1.6.1 truncate.ts (#12350): when the last line over the byte limit is
// followed only by blank lines, the end of that line is kept so the output is
// not just the blank lines. Expected values come from running the pinned
// truncateTail on the same input.
func TestTruncateTailKeepsTheEndOfAnOverLongLineBeforeBlankLines(t *testing.T) {
	result := TruncateTail("a long line of text here\n\n", TruncationOptions{MaxBytes: 10})
	if result.Content != "text here\n" || !result.Truncated || result.TruncatedBy != TruncatedByBytes ||
		!result.LastLinePartial || result.OutputLines != 2 || result.OutputBytes != 10 {
		t.Fatalf("result = %+v", result)
	}
}

// Empty content with a negative byte limit takes the first-line branch
// (upstream's split yields one empty line of length 0) instead of panicking
// on the nil split (H24).
func TestTruncateHeadEmptyNegativeBytes(t *testing.T) {
	out := TruncateHead("", TruncationOptions{MaxBytes: -1})
	if !out.Truncated || !out.FirstLineExceedsLimit || out.Content != "" {
		t.Fatalf("out = %+v, want first-line-exceeds truncation with empty content", out)
	}
}
