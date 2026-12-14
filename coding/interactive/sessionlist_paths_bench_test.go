package interactive

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// sessionListBenchSessions builds n sessions backed by real files, so a
// canonicalizing path lookup pays the lstat/readlink syscalls a real session
// directory does.
func sessionListBenchSessions(b *testing.B, n int) []coding.SessionInfo {
	b.Helper()
	dir := b.TempDir()
	sessions := make([]coding.SessionInfo, 0, n)
	for i := range n {
		path := filepath.Join(dir, fmt.Sprintf("session-%03d.jsonl", i))
		if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
			b.Fatal(err)
		}
		sessions = append(sessions, coding.SessionInfo{
			Path:         path,
			FirstMessage: fmt.Sprintf("session %d", i),
			Modified:     time.Now().Add(-time.Duration(i) * time.Minute),
			MessageCount: i,
		})
	}
	return sessions
}

func BenchmarkSessionListRender(b *testing.B) {
	SetCustomThemesDir(b.TempDir())
	SetRegisteredThemes(nil)
	InitTheme("dark", false)
	sessions := sessionListBenchSessions(b, 100)
	list := NewSessionList(sessions, false, SortRecent, NameFilterAll, nil, sessions[len(sessions)/2].Path)
	b.ReportAllocs()

	for b.Loop() {
		_ = list.Render(80)
	}
}

func BenchmarkSessionListFilterSessions(b *testing.B) {
	SetCustomThemesDir(b.TempDir())
	SetRegisteredThemes(nil)
	InitTheme("dark", false)
	sessions := sessionListBenchSessions(b, 1000)
	list := NewSessionList(sessions, false, SortThreaded, NameFilterAll, nil, "")
	b.ReportAllocs()

	for b.Loop() {
		list.FilterSessions("")
	}
}

// CR-054: one real search keystroke on recency-ordered rows. Relevance moves
// whole groups; the control has identical-size data already relevance-ordered.
// Keep timing out of ordinary tests. Compare ordered/reordered benchmark results:
// go test ./coding/interactive -run '^$' -bench '^BenchmarkSessionSearchRelevance/8000/' -benchtime=1s -count=3
func BenchmarkSessionSearchRelevance(b *testing.B) {
	for _, count := range []int{1000, 4000, 8000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			for _, reordered := range []bool{false, true} {
				label := "ordered"
				if reordered {
					label = "reordered"
				}
				b.Run(label, func(b *testing.B) {
					rows := make([]coding.SessionInfo, count)
					for i := range rows {
						highScore := i >= count/2
						if reordered {
							highScore = !highScore
						}
						text := "needle"
						if highScore {
							text = "prefix needle"
						}
						rows[i] = coding.SessionInfo{
							ID: fmt.Sprintf("s%05d", i), Path: fmt.Sprintf("/synthetic/session-%05d", i),
							Modified: time.Unix(int64(count-i), 0), AllMessagesText: text,
						}
					}
					list := NewSessionList(rows, false, SortRelevance, NameFilterAll, tui.GetKeybindings(), "")
					b.ReportAllocs()
					for b.Loop() {
						list.SearchInput().SetValue(`"needle`)
						list.HandleInput(`"`)
					}
					// v1.5.0 search tiers both groups are equal-tier text
					// matches (no position penalty), so relevance falls back to
					// recency and the newest row wins in either input order.
					if got := list.GetSelectedSessionPath(); got != rows[0].Path {
						b.Fatalf("selected path = %q, want %q", got, rows[0].Path)
					}
				})
			}
		})
	}
}
