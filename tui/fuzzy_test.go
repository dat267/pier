package tui

import (
	"slices"
	"testing"
)

func TestMatchFuzzyASCIIPathDoesNotAllocate(t *testing.T) {
	allocations := testing.AllocsPerRun(10, func() {
		match := MatchFuzzy("alpha", "src/alphabeta.txt")
		if !match.Matches {
			t.Fatal("ASCII query did not match")
		}
	})
	if allocations != 0 {
		t.Fatalf("ASCII fuzzy match allocated %.0f objects, want 0", allocations)
	}
}

func TestMatchFuzzyASCIINoMatchPathDoesNotAllocate(t *testing.T) {
	allocations := testing.AllocsPerRun(10, func() {
		match := MatchFuzzy("NoMatch", "src/file.txt")
		if match.Matches {
			t.Fatal("unexpected match")
		}
	})
	if allocations != 0 {
		t.Fatalf("ASCII non-match allocated %.0f objects, want 0", allocations)
	}
}

func TestMatchFuzzyASCIISwapFallbackDoesNotAllocate(t *testing.T) {
	allocations := testing.AllocsPerRun(10, func() {
		match := MatchFuzzy("a2", "2ab")
		if !match.Matches || match.Score != -19.9 {
			t.Fatalf("match = %+v, want a match with score -19.9", match)
		}
	})
	if allocations != 0 {
		t.Fatalf("ASCII alpha-numeric swap allocated %.0f objects, want 0", allocations)
	}
}

// Upstream fuzzyMatch indexes by UTF-16 code units and treats every JS
// whitespace character as a word boundary.
func TestFuzzyMatchUsesUTF16IndicesAndWhitespace(t *testing.T) {
	// An astral character before the match is two code units, not one.
	if got, want := MatchFuzzy("a", "\U0001F600a").Score, unfusedProduct(2, 0.1); got != want {
		t.Fatalf("astral score = %v; want %v", got, want)
	}
	// NBSP is a JS whitespace boundary.
	if got, want := MatchFuzzy("a", "x\u00a0a").Score, unfusedProduct(2, 0.1)-10; got != want {
		t.Fatalf("nbsp score = %v; want %v", got, want)
	}
}

// pi v1.5.0 8c03fef4d (#11220): the greedy alignment can scatter the query over
// an earlier unrelated part of the text, so every contiguous occurrence is
// scored and the best alignment wins ("opus" must not match via "openRouter").
func TestFuzzyMatchRanksContiguousOccurrences(t *testing.T) {
	cases := []struct {
		query   string
		scatter string
	}{
		{"opus", "openrouter openrouter/anthropic/claude-opus"},
		{"astra", "radius radius/gpt astra-1"},
		{"gpt", "google openai gpt-4o openrouter"},
	}
	for _, probe := range cases {
		scattered := MatchFuzzy(probe.query, probe.scatter)
		if !scattered.Matches {
			t.Fatalf("%q did not match %q", probe.query, probe.scatter)
		}
		// A wholly contiguous match always scores better than the scattered one.
		contiguous := MatchFuzzy(probe.query, probe.query+"-tail")
		if contiguous.Score >= scattered.Score {
			t.Fatalf("%q: contiguous score %v, scattered %v", probe.query, contiguous.Score, scattered.Score)
		}
	}
}

// pi v1.11.0 b60ee7a4c + f2fd9fe4f (packages/tui/src/fuzzy.ts): align from
// every occurrence of the query's leading letter/digit run (or the whole
// query), and try the swapped alphanumeric query even when the primary query
// matches, keeping it only when its score is better.
func TestFuzzyRankingPrefersModelWordFollowedByVersion(t *testing.T) {
	opusBase := "anthropic anthropic/claude-opus-5-5 anthropic claude-opus-5-5 Claude Opus 5.5"
	sonnetBase := "anthropic anthropic/claude-sonnet-5-5 anthropic claude-sonnet-5-5 Claude Sonnet 5.5"
	// The empty prefix exercises the ASCII fast path; the accented prefix forces
	// the UTF-16 path.
	for _, prefix := range []string{"", "é "} {
		opus := prefix + opusBase
		sonnet := prefix + sonnetBase
		for _, query := range []string{"opus55", "opus5"} {
			opusMatch := MatchFuzzy(query, opus)
			sonnetMatch := MatchFuzzy(query, sonnet)
			if !opusMatch.Matches || !sonnetMatch.Matches {
				t.Fatalf("%q (prefix %q) did not match both models: opus=%+v sonnet=%+v", query, prefix, opusMatch, sonnetMatch)
			}
			if opusMatch.Score >= sonnetMatch.Score {
				t.Fatalf("%q (prefix %q): opus score %v, sonnet score %v; want opus better", query, prefix, opusMatch.Score, sonnetMatch.Score)
			}
		}

		swapped := MatchFuzzy("55opus", opus)
		direct := MatchFuzzy("opus55", opus)
		sonnetSwapped := MatchFuzzy("55opus", sonnet)
		if !swapped.Matches || !sonnetSwapped.Matches {
			t.Fatalf("swapped query (prefix %q) did not match: opus=%+v sonnet=%+v", prefix, swapped, sonnetSwapped)
		}
		if swapped.Score >= sonnetSwapped.Score {
			t.Fatalf("55opus (prefix %q): opus score %v, sonnet score %v; want opus better", prefix, swapped.Score, sonnetSwapped.Score)
		}
		if swapped.Score != direct.Score+5 {
			t.Fatalf("55opus (prefix %q) score %v, want opus55 score %v + 5", prefix, swapped.Score, direct.Score)
		}
	}
}

// pi v1.10.0 93b64ba7f (packages/tui/src/fuzzy.ts, fuzzyFilter's getPenalty):
// a penalty adds to the match score, so it reorders close matches but not a
// clearly better one, and an equal score keeps the input order.
func TestFuzzyFilterPenalty(t *testing.T) {
	type entry struct {
		text    string
		penalty float64
	}
	items := []entry{
		{text: "qwen3.8-27b-draft", penalty: 40},
		{text: "qwen3.8-27b", penalty: 0},
		{text: "llama-3b", penalty: 20},
	}
	text := func(item entry) string { return item.text }
	penalty := func(item entry) float64 { return item.penalty }
	texts := func(entries []entry) []string {
		out := make([]string, len(entries))
		for i, item := range entries {
			out[i] = item.text
		}
		return out
	}

	if got, want := texts(FuzzyFilter(items, "qwen", text)), []string{"qwen3.8-27b-draft", "qwen3.8-27b"}; !slices.Equal(got, want) {
		t.Fatalf("without a penalty = %v, want %v", got, want)
	}
	if got, want := texts(FuzzyFilter(items, "qwen", text, penalty)), []string{"qwen3.8-27b", "qwen3.8-27b-draft"}; !slices.Equal(got, want) {
		t.Fatalf("with a penalty = %v, want %v", got, want)
	}
	if got, want := texts(FuzzyFilter(items, "3b", text, penalty)), []string{"llama-3b", "qwen3.8-27b", "qwen3.8-27b-draft"}; !slices.Equal(got, want) {
		t.Fatalf("penalized order for 3b = %v, want %v", got, want)
	}
}
