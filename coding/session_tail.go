package coding

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/goal"
)

// errNothingToTail refuses a tail of a session with no conversation yet.
var errNothingToTail = errors.New("Nothing to tail yet")

// TailSession writes a new session that starts from the current live context
// and opens it. Pier-only (D378): upstream has no equivalent command, only the
// `setup(sessionManager)` hook on newSession that extension code uses to seed a
// session, and extension mechanics are out of scope here (D41).
//
// The live context is the same window `ProjectedContextEstimate` reads: the
// newest compaction plus the entries its window keeps, including context edits.
// Copying those entries re-rooted onto fresh model/thinking entries reproduces
// the projection exactly while dropping the cold prefix, so a long session's
// history stops traveling with every resume. Without a compaction there is no
// window to cut, so the whole branch is copied and the new session still matches
// the source context.
func TailSession(source *SessionManager, model *ai.Model, thinking ai.ThinkingLevel, targetCwd string, sessionDir string, manageDir bool, options *NewSessionOptions) (*SessionManager, error) {
	if source == nil {
		return nil, errNothingToTail
	}
	branch := source.GetBranch("")
	if len(branch) == 0 {
		return nil, errNothingToTail
	}

	// The re-chained chain is written from each entry's retained line, so a
	// lazily loaded branch entry must be read before it is mutated. Clone
	// first: GetBranch("") hands out the manager's shared cached slice, and
	// hydrating in place would rewrite the source's lazy shells (D488).
	branch = slices.Clone(branch)
	for i := range branch {
		branch[i] = source.HydrateEntry(branch[i])
	}
	window := dropOrphanGoalEntries(tailWindow(branch))
	hasConversation := false
	for i := range window {
		if window[i].Type == "message" && projectedRole(&window[i], nil) != ai.RoleSystem {
			hasConversation = true
			break
		}
	}
	if !hasConversation {
		// A fresh session already holds model/thinking bookkeeping and its system
		// prompt, so "no leaf" is not enough to tell there is no conversation yet.
		return nil, errNothingToTail
	}
	hasModelChange, hasThinkingChange := false, false
	for _, entry := range window {
		switch entry.Type {
		case "model_change":
			hasModelChange = true
		case "thinking_level_change":
			hasThinkingChange = true
		}
	}

	entries := make([]SessionEntry, 0, len(window)+2)
	if model != nil && !hasModelChange {
		entries = append(entries, newSessionEntry("model_change"))
		entries[len(entries)-1].Provider = model.Provider
		entries[len(entries)-1].ModelID = model.ID
	}
	if thinking != "" && !hasThinkingChange {
		entries = append(entries, newSessionEntry("thinking_level_change"))
		entries[len(entries)-1].ThinkingLevel = thinking
	}
	entries = append(entries, window...)
	// A loaded entry marshals its retained JSON line, so the chain must change
	// through setParentID; assigning the field alone would leave the written
	// parent pointing at an entry the window drops.
	for i := range entries {
		if i == 0 {
			entries[i].setParentID(nil)
			continue
		}
		parent := entries[i-1].ID
		entries[i].setParentID(&parent)
	}

	parentSession := source.GetSessionFile()
	var parent *string
	if parentSession != "" {
		parent = &parentSession
	}
	return writeForkedSession(targetCwd, sessionDir, manageDir, parent, entries, options)
}

// dropOrphanGoalEntries removes goal lifecycle entries whose create is not in
// the window. A goal can start before the newest compaction, so the window then
// holds its later operations alone; replaying them warns that an operation
// arrived without a goal, and the goal is not live in the tailed session either
// way (D378).
func dropOrphanGoalEntries(entries []SessionEntry) []SessionEntry {
	created := false
	kept := entries[:0]
	for _, entry := range entries {
		if entry.Type == "custom" && (entry.CustomType == goal.GoalCustomType || entry.CustomType == goal.GoalTurnType) {
			if entry.CustomType == goal.GoalCustomType && goalOperation(entry.Data) == "create" {
				created = true
			} else if !created {
				continue
			}
		}
		kept = append(kept, entry)
	}
	return kept
}

// goalOperation is the operation a goal state entry records.
func goalOperation(data json.RawMessage) string {
	var change struct {
		Operation string `json:"operation"`
	}
	if json.Unmarshal(data, &change) != nil {
		return ""
	}
	return change.Operation
}

// tailWindow returns the entries the live context keeps, in branch order:
// the newest compaction, the entries its window keeps before it (system messages
// are not replayed there, matching walkCompactionWindow), and everything after
// it. The compaction's first kept entry stays valid because IDs are preserved.
func tailWindow(branch []SessionEntry) []SessionEntry {
	compactionIndex := -1
	for i := range branch {
		if branch[i].Type == "compaction" {
			compactionIndex = i
		}
	}
	if compactionIndex < 0 {
		return append([]SessionEntry{}, branch...)
	}

	compaction := branch[compactionIndex]
	start := compactionIndex
	for i := range compactionIndex {
		if branch[i].ID == compaction.FirstKeptEntryID {
			start = i
			break
		}
	}
	window := make([]SessionEntry, 0, compactionIndex-start+1+len(branch)-compactionIndex)
	for i := start; i < compactionIndex; i++ {
		entry := &branch[i]
		if entry.Type == "message" && projectedRole(entry, nil) == ai.RoleSystem {
			continue
		}
		window = append(window, *entry)
	}
	kept := compaction
	if start == compactionIndex || branch[start].ID != compaction.FirstKeptEntryID {
		// The first kept entry was outside the branch (or the compaction pointed
		// at itself); a window without it replays as the compaction alone. The
		// retained line carries the old target too, so rewrite it the same way.
		kept.setFirstKeptEntryID(kept.ID)
	} else if len(window) > 0 && window[0].ID != compaction.FirstKeptEntryID {
		// The first kept entry was a system message, which the window does not
		// replay. walkCompactionWindow starts at the entry that carries this ID,
		// so with it gone nothing before the compaction would replay: point the
		// compaction at the first entry the window does keep.
		kept.setFirstKeptEntryID(window[0].ID)
	} else if len(window) == 0 {
		kept.setFirstKeptEntryID(kept.ID)
	}
	window = append(window, kept)
	window = append(window, branch[compactionIndex+1:]...)
	return window
}

// newSessionEntry builds a fresh entry the way the session appends build them.
func newSessionEntry(entryType string) SessionEntry {
	return SessionEntry{Type: entryType, ID: UUIDv7(), Timestamp: sessionTimestamp()}
}
