package interactive

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/session-selector.ts: the resume
// session selector with the tree view, search, delete and rename.
//
// Divergences: AbortController becomes a context; the status-message timer and
// the session-file deleter are injectable (D155); loader results are applied
// under a state mutex with a settle helper because the Go port has no
// single-threaded event loop (D143).

// SessionScope selects the loaded session set.
type SessionScope = string

// Session scopes.
const (
	SessionScopeCurrent SessionScope = "current"
	SessionScopeAll     SessionScope = "all"
)

// SessionListProgress reports partial session loads.
type SessionListProgress func(loaded int, total int, partialSessions []coding.SessionInfo)

// SessionsLoader loads sessions (upstream SessionsLoader).
type SessionsLoader func(ctx context.Context, onProgress SessionListProgress) ([]coding.SessionInfo, error)

// SessionDeleteResult is the outcome of deleting a session file.
type SessionDeleteResult struct {
	OK     bool
	Method string // "trash" | "unlink"
	Error  string
}

// SessionFileDeleter deletes a session file (D155).
type SessionFileDeleter func(sessionPath string) SessionDeleteResult

var sessionFileDeleter SessionFileDeleter = DeleteSessionFile

// DeleteSessionFile removes a session file permanently.
//
// The reference hands the path to the `trash` CLI first, so a mistaken delete
// can be undone from the desktop trash. A `trash` that stalls blocks the picker
// behind it — the reporter's did — and the file is recoverable from the
// session's own history only, so the port unlinks directly (D443). A missing
// file counts as deleted: deleting twice is not an error.
func DeleteSessionFile(sessionPath string) SessionDeleteResult {
	if err := os.Remove(sessionPath); err != nil && !os.IsNotExist(err) {
		return SessionDeleteResult{OK: false, Method: "unlink", Error: err.Error()}
	}
	return SessionDeleteResult{OK: true, Method: "unlink"}
}

func shortenSessionPath(path string) string {
	if path == "" {
		return path
	}
	homeDir, _ := os.UserHomeDir()
	return coding.ShortenHomePath(path, homeDir)
}

func formatSessionDate(date time.Time, now time.Time) string {
	diffMs := now.Sub(date).Milliseconds()
	diffMins := diffMs / 60000
	diffHours := diffMs / 3600000
	diffDays := diffMs / 86400000

	switch {
	case diffMins < 1:
		return "now"
	case diffMins < 60:
		return strconv.Itoa(int(diffMins)) + "m"
	case diffHours < 24:
		return strconv.Itoa(int(diffHours)) + "h"
	case diffDays < 7:
		return strconv.Itoa(int(diffDays)) + "d"
	case diffDays < 30:
		return strconv.Itoa(int(diffDays/7)) + "w"
	case diffDays < 365:
		return strconv.Itoa(int(diffDays/30)) + "mo"
	default:
		return strconv.Itoa(int(diffDays/365)) + "y"
	}
}

// sessionPathKey is the comparison key for a session file path: canonicalized
// (symlinks followed) and case-folded on Windows, so parent/child paths that
// differ only in case still form one tree (pi v1.5.0 session-selector.ts).
func sessionPathKey(path string) string {
	if path == "" {
		return path
	}
	return coding.PathComparisonKey(coding.CanonicalizePath(path))
}

// pathKey is sessionPathKey with a per-path cache. The picker calls it for every
// visible row of every frame and twice per session of every filter, and
// canonicalization is a filesystem walk (D480).
func (l *SessionList) pathKey(path string) string {
	if path == "" {
		return ""
	}
	if key, ok := l.pathKeys[path]; ok {
		return key
	}
	key := sessionPathKey(path)
	if l.pathKeys == nil {
		l.pathKeys = map[string]string{}
	}
	l.pathKeys[path] = key
	return key
}

// seedPathKeys resolves every session's path and parent path once, so a later
// filter or render only reads the map.
func (l *SessionList) seedPathKeys(sessions []coding.SessionInfo) {
	l.pathKeys = make(map[string]string, 2*len(sessions)+1)
	for _, session := range sessions {
		l.pathKey(session.Path)
		l.pathKey(session.ParentSessionPath)
	}
}

type sessionStatusMessage struct {
	Type    string // "info" | "error"
	Message string
}

// SessionSelectorHeader renders the selector title, scope and hints.
// mobileTerminalWidth is the width below which the session picker switches to
// the stacked layout (D158). Upstream keeps one line per header part and one
// column of metadata on the right, which on a phone-sized terminal leaves the
// header showing the title and at most one control, and the session's message a
// handful of characters. Both are usable from about 60 columns up.
const mobileTerminalWidth = 60

// wrapParts lays out already-styled parts on as few lines as width allows,
// keeping separator between the parts on a line. It is what keeps the narrow
// header's controls and hints readable instead of truncating them.
func wrapParts(parts []string, separator string, width int) []string {
	if len(parts) == 0 {
		return nil
	}
	separatorWidth := tui.VisibleWidth(separator)
	var lines []string
	current := ""
	currentWidth := 0
	for _, part := range parts {
		partWidth := tui.VisibleWidth(part)
		switch {
		case current == "":
			current, currentWidth = part, partWidth
		case currentWidth+separatorWidth+partWidth <= width:
			current += separator + part
			currentWidth += separatorWidth + partWidth
		default:
			lines = append(lines, tui.TruncateToWidth(current, width, "…", false))
			current, currentWidth = part, partWidth
		}
	}
	if current != "" {
		lines = append(lines, tui.TruncateToWidth(current, width, "…", false))
	}
	return lines
}

type SessionSelectorHeader struct {
	scope      SessionScope
	sortMode   SortMode
	nameFilter NameFilter

	requestRender func()

	loading              bool
	loadProgress         *[2]int
	showPath             bool
	confirmingDeletePath *string
	statusMessage        *sessionStatusMessage
	showRenameHint       bool

	clearStatus func()
	schedule    func(ms int, fn func())
}

// NewSessionSelectorHeader creates the header.
func NewSessionSelectorHeader(scope SessionScope, sortMode SortMode, nameFilter NameFilter, requestRender func()) *SessionSelectorHeader {
	return &SessionSelectorHeader{
		scope: scope, sortMode: sortMode, nameFilter: nameFilter, requestRender: requestRender,
		schedule: func(ms int, fn func()) { time.AfterFunc(time.Duration(ms)*time.Millisecond, fn) },
	}
}

// SetScope updates the scope.
func (h *SessionSelectorHeader) SetScope(scope SessionScope) { h.scope = scope }

// SetSortMode updates the sort mode.
func (h *SessionSelectorHeader) SetSortMode(sortMode SortMode) { h.sortMode = sortMode }

// SetNameFilter updates the name filter.
func (h *SessionSelectorHeader) SetNameFilter(nameFilter NameFilter) { h.nameFilter = nameFilter }

// SetLoading updates the loading state and clears the progress.
func (h *SessionSelectorHeader) SetLoading(loading bool) {
	h.loading = loading
	h.loadProgress = nil
}

// SetProgress updates the load progress.
func (h *SessionSelectorHeader) SetProgress(loaded int, total int) {
	h.loadProgress = &[2]int{loaded, total}
}

// SetShowPath toggles the path display.
func (h *SessionSelectorHeader) SetShowPath(showPath bool) { h.showPath = showPath }

// SetShowRenameHint toggles the rename hint.
func (h *SessionSelectorHeader) SetShowRenameHint(show bool) { h.showRenameHint = show }

// SetConfirmingDeletePath sets the delete-confirmation path.
func (h *SessionSelectorHeader) SetConfirmingDeletePath(path *string) {
	h.confirmingDeletePath = path
}

func (h *SessionSelectorHeader) clearStatusTimeout() {
	if h.clearStatus != nil {
		h.clearStatus()
		h.clearStatus = nil
	}
}

// SetStatusMessage sets (or clears) the status message.
func (h *SessionSelectorHeader) SetStatusMessage(message *sessionStatusMessage, autoHideMs int) {
	h.clearStatusTimeout()
	h.statusMessage = message
	if message == nil || autoHideMs == 0 {
		return
	}
	h.clearStatus = scheduleOnce(h.schedule, autoHideMs, func() {
		h.statusMessage = nil
		h.clearStatus = nil
		if h.requestRender != nil {
			h.requestRender()
		}
	})
}

// scheduleOnce wraps a scheduler and returns a cancel function. The timer may
// fire on another goroutine, so the cancel flag is atomic (stage 4: no lock).
func scheduleOnce(schedule func(ms int, fn func()), ms int, fn func()) func() {
	var canceled atomic.Bool
	schedule(ms, func() {
		if canceled.Load() {
			return
		}
		fn()
	})
	return func() { canceled.Store(true) }
}

// Invalidate is a no-op.
func (h *SessionSelectorHeader) Invalidate() {}

// Render renders the header.
func (h *SessionSelectorHeader) Render(width int) []string {
	theme := ActiveTheme()
	titleText := "Resume Session (Current Folder)"
	if h.scope == SessionScopeAll {
		titleText = "Resume Session (All)"
	}
	leftText := theme.Bold(titleText)

	sortLabel := "Fuzzy"
	switch h.sortMode {
	case SortThreaded:
		sortLabel = "Threaded"
	case SortRecent:
		sortLabel = "Recent"
	}
	sortText := theme.Fg("muted", "Sort: ") + theme.Fg("accent", sortLabel)

	nameLabel := "All"
	if h.nameFilter == NameFilterNamed {
		nameLabel = "Named"
	}
	nameText := theme.Fg("muted", "Name: ") + theme.Fg("accent", nameLabel)

	var scopeText string
	switch {
	case h.loading:
		progressText := "..."
		if h.loadProgress != nil {
			progressText = strconv.Itoa(h.loadProgress[0]) + "/" + strconv.Itoa(h.loadProgress[1])
		}
		scopeText = theme.Fg("muted", "○ Current Folder | ") + theme.Fg("accent", "Loading "+progressText)
	case h.scope == SessionScopeCurrent:
		scopeText = theme.Fg("accent", "◉ Current Folder") + theme.Fg("muted", " | ○ All")
	default:
		scopeText = theme.Fg("muted", "○ Current Folder | ") + theme.Fg("accent", "◉ All")
	}

	var lines []string
	if width < mobileTerminalWidth {
		// Narrow: the title keeps its line and the controls take their own, so
		// none of them is cut off (D158).
		lines = append(lines, tui.TruncateToWidth(leftText, width, "", false))
		lines = append(lines, wrapParts([]string{scopeText, nameText, sortText}, "  ", width)...)
	} else {
		rightText := tui.TruncateToWidth(scopeText+"  "+nameText+"  "+sortText, width, "", false)
		availableLeft := max(0, width-tui.VisibleWidth(rightText)-1)
		left := tui.TruncateToWidth(leftText, availableLeft, "", false)
		spacing := max(0, width-tui.VisibleWidth(left)-tui.VisibleWidth(rightText))
		lines = append(lines, left+strings.Repeat(" ", spacing)+rightText)
	}

	// Upstream's two hint lines, plus the same hints as parts so a narrow
	// terminal can wrap them instead of ending them in an ellipsis.
	var hintLine1, hintLine2 string
	var narrowHints [][]string
	switch {
	case h.confirmingDeletePath != nil:
		confirmHint := "Delete session? " + KeyHint("tui.select.confirm", "confirm") + " · " + KeyHint("tui.select.cancel", "cancel")
		hintLine1 = theme.Fg("error", tui.TruncateToWidth(confirmHint, width, "…", false))
		narrowHints = [][]string{{
			theme.Fg("error", "Delete session? "+KeyHint("tui.select.confirm", "confirm")),
			theme.Fg("error", KeyHint("tui.select.cancel", "cancel")),
		}}
	case h.statusMessage != nil:
		color := "accent"
		if h.statusMessage.Type == "error" {
			color = "error"
		}
		hintLine1 = theme.Fg(color, tui.TruncateToWidth(tui.SanitizeUntrustedText(h.statusMessage.Message), width, "…", false))
		narrowHints = [][]string{{hintLine1}}
	default:
		pathState := "(off)"
		if h.showPath {
			pathState = "(on)"
		}
		sep := theme.Fg("muted", " · ")
		hint1 := KeyHint("tui.input.tab", "scope") + sep + theme.Fg("muted", `re:<pattern> regex · "phrase" exact`)
		hint2Parts := []string{
			KeyHint("app.session.toggleSort", "sort"),
			KeyHint("app.session.toggleNamedFilter", "named"),
			KeyHint("app.session.delete", "delete"),
			KeyHint("app.session.togglePath", "path "+pathState),
		}
		if h.showRenameHint {
			hint2Parts = append(hint2Parts, KeyHint("app.session.rename", "rename"))
		}
		hintLine1 = tui.TruncateToWidth(hint1, width, "…", false)
		hintLine2 = tui.TruncateToWidth(strings.Join(hint2Parts, sep), width, "…", false)
		narrowHints = [][]string{
			{KeyHint("tui.input.tab", "scope"), theme.Fg("muted", `re:<pattern> regex · "phrase" exact`)},
			hint2Parts,
		}
	}
	if width >= mobileTerminalWidth {
		return append(lines, hintLine1, hintLine2)
	}
	// The narrow path drops upstream's empty trailing hint line: the wrapped
	// hints end where they end.
	for _, parts := range narrowHints {
		lines = append(lines, wrapParts(parts, theme.Fg("muted", " · "), width)...)
	}
	return lines
}

// sessionTreeNode is a session tree node.
type sessionTreeNode struct {
	Session        coding.SessionInfo
	Children       []*sessionTreeNode
	LatestActivity int64
}

// flatSessionNode is a flattened tree node with the tree metadata.
type flatSessionNode struct {
	Session           coding.SessionInfo
	Depth             int
	IsLast            bool
	AncestorContinues []bool
}

// buildSessionTree builds a tree from the sessions' parent paths.
func buildSessionTree(sessions []coding.SessionInfo, pathKey func(string) string) []*sessionTreeNode {
	byPath := map[string]*sessionTreeNode{}
	for _, session := range sessions {
		sessionPath := pathKey(session.Path)
		byPath[sessionPath] = &sessionTreeNode{Session: session, LatestActivity: session.Modified.UnixMilli()}
	}

	var roots []*sessionTreeNode
	for _, session := range sessions {
		sessionPath := pathKey(session.Path)
		node := byPath[sessionPath]
		parentPath := pathKey(session.ParentSessionPath)
		// A path that canonicalizes to its own session is not a parent link:
		// appending it to itself would make the activity walk recurse forever.
		if parentPath != "" && parentPath != sessionPath {
			if parent, ok := byPath[parentPath]; ok {
				parent.Children = append(parent.Children, node)
				continue
			}
		}
		roots = append(roots, node)
	}

	// Break parent cycles. A session names its parent in its own file, so a stale
	// or hand-edited path can point two sessions at each other; neither is then
	// reachable from a root, and the walks below never see them, so the picker
	// silently dropped both. Reachability from the roots marks the tree proper;
	// every node still unmarked sits in a cycle, and promoting it to a root shows
	// it instead of hiding it (D567).
	if len(roots) < len(byPath) {
		reachable := make(map[*sessionTreeNode]bool, len(byPath))
		var mark func(node *sessionTreeNode)
		mark = func(node *sessionTreeNode) {
			if reachable[node] {
				return
			}
			reachable[node] = true
			for _, child := range node.Children {
				mark(child)
			}
		}
		for _, root := range roots {
			mark(root)
		}
		parentOf := make(map[*sessionTreeNode]*sessionTreeNode, len(byPath))
		for _, parent := range byPath {
			for _, child := range parent.Children {
				parentOf[child] = parent
			}
		}
		for _, session := range sessions {
			node := byPath[pathKey(session.Path)]
			if reachable[node] {
				continue
			}
			// A cycle member becomes a root, and every edge into it is cut, or the
			// promoted node would still be its own descendant. The walk stops at
			// the first ancestor already cut rather than waiting to come back to
			// node: a chain hanging off a cycle (/x -> /a -> /b -> /a) never
			// reaches node at all, and the walk used to spin forever, hanging the
			// picker on the UI thread (D801).
			cut := map[*sessionTreeNode]bool{node: true}
			for parent := parentOf[node]; parent != nil && !cut[parent]; parent = parentOf[parent] {
				cut[parent] = true
				kept := parent.Children[:0]
				for _, child := range parent.Children {
					if child != node {
						kept = append(kept, child)
					}
				}
				parent.Children = kept
			}
			reachable[node] = true
			for _, child := range node.Children {
				mark(child)
			}
			roots = append(roots, node)
		}
	}

	var updateLatestActivity func(node *sessionTreeNode) int64
	updateLatestActivity = func(node *sessionTreeNode) int64 {
		latest := node.Session.Modified.UnixMilli()
		for _, child := range node.Children {
			if childLatest := updateLatestActivity(child); childLatest > latest {
				latest = childLatest
			}
		}
		node.LatestActivity = latest
		return latest
	}
	for _, root := range roots {
		updateLatestActivity(root)
	}

	var sortNodes func(nodes []*sessionTreeNode)
	sortNodes = func(nodes []*sessionTreeNode) {
		sortNodesByActivity(nodes)
		for _, node := range nodes {
			sortNodes(node.Children)
		}
	}
	sortNodes(roots)
	return roots
}

// sortNodesByActivity orders nodes newest first, as the reference's
// `nodes.sort((a, b) => b.latestActivity - a.latestActivity)` does. The port's
// insertion sort was quadratic and every loader progress update rebuilds the
// tree: 125 ms at 10,000 sessions against 18 ms with the stable comparison sort
// (`BenchmarkBuildSessionTreeAllSessions`).
func sortNodesByActivity(nodes []*sessionTreeNode) {
	slices.SortStableFunc(nodes, func(a, b *sessionTreeNode) int {
		return cmp.Compare(b.LatestActivity, a.LatestActivity)
	})
}

// flattenSessionTree flattens the tree with tree-drawing metadata.
func flattenSessionTree(roots []*sessionTreeNode) []flatSessionNode {
	var result []flatSessionNode
	var walk func(node *sessionTreeNode, depth int, ancestorContinues []bool, isLast bool)
	walk = func(node *sessionTreeNode, depth int, ancestorContinues []bool, isLast bool) {
		result = append(result, flatSessionNode{
			Session: node.Session, Depth: depth, IsLast: isLast, AncestorContinues: ancestorContinues,
		})
		for index, child := range node.Children {
			childIsLast := index == len(node.Children)-1
			continues := depth > 0 && !isLast
			nextAncestors := append(append([]bool{}, ancestorContinues...), continues)
			walk(child, depth+1, nextAncestors, childIsLast)
		}
	}
	for index, root := range roots {
		walk(root, 0, nil, index == len(roots)-1)
	}
	return result
}

// SessionList is the focusable session list.
type SessionList struct {
	allSessions []coding.SessionInfo
	// pathKeys caches sessionPathKey per session path: canonicalizing follows
	// symlinks with a syscall per component, and the picker filters on every
	// keystroke and renders the tree on every frame (D480).
	pathKeys         map[string]string
	filtered         []flatSessionNode
	selectedIndex    int
	selectionTouched bool
	// pendingSelectedPath is the selected path a partial load has not delivered
	// yet; it is restored when the path arrives.
	pendingSelectedPath         string
	searchInput                 *tui.Input
	showCwd                     bool
	sortMode                    SortMode
	nameFilter                  NameFilter
	keybindings                 *tui.KeybindingsManager
	showPath                    bool
	confirmingDeletePath        *string
	currentSessionCanonicalPath string
	// searchCache keeps the lowercased fields across keystrokes (M137).
	searchCache *sessionSearchCache

	OnSelect                   func(sessionPath string)
	OnCancel                   func()
	OnExit                     func()
	OnToggleScope              func()
	OnToggleSort               func()
	OnToggleNameFilter         func()
	OnTogglePath               func(showPath bool)
	OnDeleteConfirmationChange func(path *string)
	OnDeleteSession            func(sessionPath string)
	OnRenameSession            func(sessionPath string)
	OnError                    func(message string)

	maxVisible int
	// lastWidth is the width of the most recent render, so paging and the window
	// use the same rules the layout did.
	lastWidth int

	now func() time.Time

	focused bool
}

// NewSessionList creates the session list.
func NewSessionList(sessions []coding.SessionInfo, showCwd bool, sortMode SortMode, nameFilter NameFilter, keybindings *tui.KeybindingsManager, currentSessionFilePath string) *SessionList {
	list := &SessionList{
		allSessions:                 sessions,
		searchInput:                 tui.NewInput(tui.InputOptions{}),
		showCwd:                     showCwd,
		sortMode:                    sortMode,
		nameFilter:                  nameFilter,
		keybindings:                 keybindings,
		currentSessionCanonicalPath: sessionPathKey(currentSessionFilePath),
		maxVisible:                  10,
		now:                         time.Now,
		searchCache:                 newSessionSearchCache(),
	}
	list.seedPathKeys(sessions)
	list.searchInput.OnSubmit = func(string) {
		if list.selectedIndex >= 0 && list.selectedIndex < len(list.filtered) {
			if list.OnSelect != nil {
				list.OnSelect(list.filtered[list.selectedIndex].Session.Path)
			}
		}
	}
	list.FilterSessions("")
	return list
}

// GetSelectedSessionPath returns the selected session path.
func (l *SessionList) GetSelectedSessionPath() string {
	if l.selectedIndex < 0 || l.selectedIndex >= len(l.filtered) {
		return ""
	}
	return l.filtered[l.selectedIndex].Session.Path
}

// SetFocused focuses the list and its search input.
func (l *SessionList) SetFocused(focused bool) {
	l.focused = focused
	l.searchInput.SetFocused(focused)
}

// Focused reports the focus state.
func (l *SessionList) Focused() bool { return l.focused }

// SetSortMode updates the sort mode.
func (l *SessionList) SetSortMode(sortMode SortMode) {
	l.sortMode = sortMode
	l.FilterSessions(l.searchInput.Value())
}

// SetNameFilter updates the name filter.
func (l *SessionList) SetNameFilter(nameFilter NameFilter) {
	l.nameFilter = nameFilter
	l.FilterSessions(l.searchInput.Value())
}

// SetSessions replaces the sessions and restores the selection. A partial list
// (a progressive load) keeps the selected path pending until the path arrives, so
// the highlight does not jump to row 0 while the list fills
// (session-selector.ts setSessions, v1.6.0, #12111).
func (l *SessionList) SetSessions(sessions []coding.SessionInfo, showCwd bool, partial bool) {
	pendingPath := ""
	if l.selectionTouched {
		pendingPath = l.pendingSelectedPath
	}
	selectedPath := ""
	if l.selectionTouched {
		selectedPath = pendingPath
		if selectedPath == "" {
			selectedPath = l.GetSelectedSessionPath()
		}
	}
	l.allSessions = sessions
	l.showCwd = showCwd
	l.seedPathKeys(sessions)
	l.FilterSessions(l.searchInput.Value())
	switch {
	case !l.selectionTouched:
		l.selectedIndex = 0
	case selectedPath != "":
		restored := slices.IndexFunc(l.filtered, func(node flatSessionNode) bool {
			return node.Session.Path == selectedPath
		})
		if restored >= 0 {
			l.selectedIndex = restored
			l.pendingSelectedPath = ""
		} else if partial {
			l.pendingSelectedPath = selectedPath
		} else {
			l.pendingSelectedPath = ""
		}
	}
}

// FilterSessions applies the search and sort to the sessions.
func (l *SessionList) FilterSessions(query string) {
	trimmed := ai.JSTrim(query)
	nameFiltered := l.allSessions
	if l.nameFilter != NameFilterAll {
		nameFiltered = nil
		for _, session := range l.allSessions {
			if HasSessionName(session) {
				nameFiltered = append(nameFiltered, session)
			}
		}
	}

	if l.sortMode == SortThreaded && trimmed == "" {
		roots := buildSessionTree(nameFiltered, l.pathKey)
		l.filtered = flattenSessionTree(roots)
	} else {
		filtered := FilterAndSortSessionsCached(nameFiltered, query, l.sortMode, NameFilterAll, l.searchCache)
		l.filtered = make([]flatSessionNode, 0, len(filtered))
		for _, session := range filtered {
			l.filtered = append(l.filtered, flatSessionNode{Session: session, Depth: 0, IsLast: true})
		}
	}
	if l.selectedIndex > len(l.filtered)-1 {
		l.selectedIndex = max(0, len(l.filtered)-1)
	}
}

// handleSearchInput applies a key to the query; a changed, non-empty query
// selects the top row, the best match (session-selector.ts handleSearchInput,
// v1.6.0, #12245). Cursor keys that leave the query unchanged keep the
// selection, and sorting or partial refreshes call FilterSessions directly so
// they only clamp the index.
func (l *SessionList) handleSearchInput(keyData string) {
	previous := l.searchInput.Value()
	l.searchInput.HandleInput(keyData)
	query := l.searchInput.Value()
	if query == previous {
		return
	}
	l.FilterSessions(query)
	if ai.JSTrim(query) == "" {
		return
	}
	l.selectedIndex = 0
	l.selectionTouched = false
	l.pendingSelectedPath = ""
}

// SelectedIndex returns the selection index.
func (l *SessionList) SelectedIndex() int { return l.selectedIndex }

// SearchInput exposes the search input.
func (l *SessionList) SearchInput() *tui.Input { return l.searchInput }

func (l *SessionList) setConfirmingDeletePath(path *string) {
	l.confirmingDeletePath = path
	if l.OnDeleteConfirmationChange != nil {
		l.OnDeleteConfirmationChange(path)
	}
}

func (l *SessionList) startDeleteConfirmationForSelectedSession() {
	if l.selectedIndex < 0 || l.selectedIndex >= len(l.filtered) {
		return
	}
	selected := l.filtered[l.selectedIndex]
	if l.isCurrentSessionPath(selected.Session.Path) {
		if l.OnError != nil {
			l.OnError("Cannot delete the currently active session")
		}
		return
	}
	path := selected.Session.Path
	l.setConfirmingDeletePath(&path)
}

func (l *SessionList) isCurrentSessionPath(path string) bool {
	if l.currentSessionCanonicalPath == "" {
		return false
	}
	return l.pathKey(path) == l.currentSessionCanonicalPath
}

// Invalidate is a no-op.
func (l *SessionList) Invalidate() {}

// Render renders the list.
// visibleSessions is how many sessions fit a screenful at the current width:
// each takes two lines below mobileTerminalWidth (D158).
func (l *SessionList) visibleSessions() int {
	visible := l.maxVisible
	if l.lastWidth < mobileTerminalWidth {
		visible = max(1, l.maxVisible/2)
	}
	return visible
}

func (l *SessionList) Render(width int) []string {
	theme := ActiveTheme()
	var lines []string
	lines = append(lines, l.searchInput.Render(width)...)
	lines = append(lines, "")

	if len(l.filtered) == 0 {
		var emptyMessage string
		switch {
		case l.nameFilter == NameFilterNamed:
			toggleKey := KeyText("app.session.toggleNamedFilter")
			if l.showCwd {
				emptyMessage = "  No named sessions found. Press " + toggleKey + " to show all."
			} else {
				emptyMessage = "  No named sessions in current folder. Press " + toggleKey + " to show all, or " + KeyText("tui.input.tab") + " to view all."
			}
		case l.showCwd:
			emptyMessage = "  No sessions found"
		default:
			emptyMessage = "  No sessions in current folder. Press " + KeyText("tui.input.tab") + " to view all."
		}
		lines = append(lines, theme.Fg("muted", tui.TruncateToWidth(emptyMessage, width, "…", false)))
		return lines
	}

	// A narrow terminal shows each session on two lines (D158), so a screenful
	// holds half as many of them.
	l.lastWidth = width
	visibleSessions := l.visibleSessions()
	startIndex := max(0, min(l.selectedIndex-visibleSessions/2, len(l.filtered)-visibleSessions))
	endIndex := min(startIndex+visibleSessions, len(l.filtered))

	now := l.now()
	for i := startIndex; i < endIndex; i++ {
		node := l.filtered[i]
		session := node.Session
		isSelected := i == l.selectedIndex
		isConfirmingDelete := l.confirmingDeletePath != nil && session.Path == *l.confirmingDeletePath
		isCurrent := l.isCurrentSessionPath(session.Path)

		prefix := l.buildTreePrefix(node)

		hasName := session.Name != ""
		displayText := session.Name
		if !hasName {
			displayText = session.FirstMessage
		}
		normalizedMessage := ai.JSTrim(stripControlCharacters(displayText))

		age := formatSessionDate(session.Modified, now)
		msgCount := strconv.Itoa(session.MessageCount)
		rightPart := msgCount + " " + age
		// The header's cwd and the file path are untrusted text: a session file
		// can carry escape sequences, and this column reaches the terminal. The
		// reference renders them verbatim; the port follows D342/D422 (D445).
		if l.showCwd && session.Cwd != "" {
			rightPart = sanitizeSessionMetadata(shortenSessionPath(session.Cwd)) + " " + rightPart
		}
		if l.showPath {
			rightPart = sanitizeSessionMetadata(shortenSessionPath(session.Path)) + " " + rightPart
		}

		cursor := "  "
		if isSelected {
			cursor = theme.Fg("accent", "› ")
		}

		prefixWidth := tui.VisibleWidth(prefix)
		rightWidth := tui.VisibleWidth(rightPart) + 2
		availableForMsg := width - 2 - prefixWidth - rightWidth
		stacked := width < mobileTerminalWidth

		if stacked {
			// The metadata moves below the message, which then keeps the full
			// width instead of being squeezed into a few characters (D158).
			availableForMsg = width - 2 - prefixWidth
		}

		truncatedMsg := tui.TruncateToWidth(normalizedMessage, max(10, availableForMsg), "…", false)

		messageColor := ""
		switch {
		case isConfirmingDelete:
			messageColor = "error"
		case isCurrent:
			messageColor = "accent"
		case hasName:
			messageColor = "warning"
		}
		styledMsg := truncatedMsg
		if messageColor != "" {
			styledMsg = theme.Fg(messageColor, truncatedMsg)
		}
		if isSelected {
			styledMsg = theme.Bold(styledMsg)
		}

		leftPart := cursor + theme.Fg("dim", prefix) + styledMsg
		leftWidth := tui.VisibleWidth(leftPart)
		spacing := max(1, width-leftWidth-tui.VisibleWidth(rightPart))
		rightColor := "dim"
		if isConfirmingDelete {
			rightColor = "error"
		}
		styledRight := theme.Fg(rightColor, rightPart)

		if stacked {
			lines = append(lines, tui.TruncateToWidth(leftPart, width, "", false))
			metadata := strings.Repeat(" ", 2+prefixWidth) + styledRight
			lines = append(lines, tui.TruncateToWidth(metadata, width, "…", false))
			continue
		}

		line := leftPart + strings.Repeat(" ", spacing) + styledRight
		if isSelected {
			line = theme.Bg("selectedBg", line)
		}
		lines = append(lines, tui.TruncateToWidth(line, width, "...", false))
	}

	if startIndex > 0 || endIndex < len(l.filtered) {
		scrollText := "  (" + strconv.Itoa(l.selectedIndex+1) + "/" + strconv.Itoa(len(l.filtered)) + ")"
		lines = append(lines, theme.Fg("muted", tui.TruncateToWidth(scrollText, width, "", false)))
	}
	return lines
}

// stripControlCharacters replaces control characters with spaces.
// sanitizeSessionMetadata makes a stored path or cwd safe for a row: escape
// sequences are removed and remaining control characters become spaces, the
// treatment the name and message columns already get.
func sanitizeSessionMetadata(text string) string {
	return stripControlCharacters(tui.SanitizeUntrustedText(text))
}

func stripControlCharacters(text string) string {
	var builder strings.Builder
	for _, r := range text {
		if r < 0x20 || r == 0x7f {
			builder.WriteRune(' ')
			continue
		}
		builder.WriteRune(r)
	}
	return builder.String()
}

func (l *SessionList) buildTreePrefix(node flatSessionNode) string {
	if node.Depth == 0 {
		return ""
	}
	var builder strings.Builder
	for _, continues := range node.AncestorContinues {
		if continues {
			builder.WriteString("│  ")
		} else {
			builder.WriteString("   ")
		}
	}
	if node.IsLast {
		builder.WriteString("└─ ")
	} else {
		builder.WriteString("├─ ")
	}
	return builder.String()
}

// HandleInput processes the list input.
func (l *SessionList) HandleInput(keyData string) {
	kb := tui.GetKeybindings()

	if l.confirmingDeletePath != nil {
		switch {
		case kb.Matches(keyData, "tui.select.confirm"):
			pathToDelete := *l.confirmingDeletePath
			l.setConfirmingDeletePath(nil)
			if l.OnDeleteSession != nil {
				l.OnDeleteSession(pathToDelete)
			}
		case kb.Matches(keyData, "tui.select.cancel"):
			l.setConfirmingDeletePath(nil)
		}
		return
	}

	switch {
	case kb.Matches(keyData, "tui.input.tab"):
		if l.OnToggleScope != nil {
			l.OnToggleScope()
		}
		return
	case kb.Matches(keyData, "app.session.toggleSort"):
		if l.OnToggleSort != nil {
			l.OnToggleSort()
		}
		return
	case l.keybindings != nil && l.keybindings.Matches(keyData, "app.session.toggleNamedFilter"):
		if l.OnToggleNameFilter != nil {
			l.OnToggleNameFilter()
		}
		return
	case kb.Matches(keyData, "app.session.togglePath"):
		l.showPath = !l.showPath
		if l.OnTogglePath != nil {
			l.OnTogglePath(l.showPath)
		}
		return
	case kb.Matches(keyData, "app.session.delete"):
		l.startDeleteConfirmationForSelectedSession()
		return
	case kb.Matches(keyData, "app.session.rename"):
		if l.selectedIndex >= 0 && l.selectedIndex < len(l.filtered) && l.OnRenameSession != nil {
			l.OnRenameSession(l.filtered[l.selectedIndex].Session.Path)
		}
		return
	case kb.Matches(keyData, "app.session.deleteNoninvasive"):
		if len(l.searchInput.Value()) > 0 {
			l.handleSearchInput(keyData)
			return
		}
		l.startDeleteConfirmationForSelectedSession()
		return
	}

	l.selectionTouched = true
	l.pendingSelectedPath = ""
	switch {
	case kb.Matches(keyData, "tui.select.up"):
		l.selectedIndex = max(0, l.selectedIndex-1)
	case kb.Matches(keyData, "tui.select.down"):
		l.selectedIndex = min(len(l.filtered)-1, l.selectedIndex+1)
	case kb.Matches(keyData, "tui.select.pageUp"):
		l.selectedIndex = max(0, l.selectedIndex-l.visibleSessions())
	case kb.Matches(keyData, "tui.select.pageDown"):
		l.selectedIndex = min(len(l.filtered)-1, l.selectedIndex+l.visibleSessions())
	case kb.Matches(keyData, "tui.select.confirm"):
		if l.selectedIndex >= 0 && l.selectedIndex < len(l.filtered) && l.OnSelect != nil {
			l.OnSelect(l.filtered[l.selectedIndex].Session.Path)
		}
	case kb.Matches(keyData, "tui.select.cancel"):
		if l.OnCancel != nil {
			l.OnCancel()
		}
	default:
		l.handleSearchInput(keyData)
	}
}

// SessionSelectorOptions configure the selector.
type SessionSelectorOptions struct {
	// Post marshals background loader results onto the UI loop. It must be set
	// at construction: the initial load starts inside the constructor.
	Post                   func(fn func())
	RenameSession          func(sessionPath string, currentName string, onDone func(error))
	ShowRenameHint         *bool
	Keybindings            *tui.KeybindingsManager
	CurrentSessionFilePath string
	// Now overrides the clock (test seam).
	Now func() time.Time
	// ScheduleTimer overrides the status-message timer (test seam, D155).
	ScheduleTimer func(ms int, fn func())
	// DeleteSession overrides the session file deleter (test seam, D155).
	DeleteSession func(sessionPath string) SessionDeleteResult
}

// SessionSelectorComponent is the resume session selector.
type SessionSelectorComponent struct {
	*tui.Container

	sessionList *SessionList
	header      *SessionSelectorHeader
	keybindings *tui.KeybindingsManager
	scope       SessionScope
	sortMode    SortMode
	nameFilter  NameFilter

	currentSessions []coding.SessionInfo
	allSessions     []coding.SessionInfo

	currentSessionsLoader SessionsLoader
	allSessionsLoader     SessionsLoader
	requestRender         func()

	// renameSession records a display name; it reports through onDone because a
	// session other than the active one is opened to append the name, and that
	// file read belongs off the owner loop.
	renameSession func(sessionPath string, currentName string, onDone func(error))
	canRename     bool

	currentLoad context.CancelFunc
	allLoad     context.CancelFunc
	loads       sync.WaitGroup

	// Post marshals background loader results onto the UI loop (stage 4).
	// It must be set for any loader that reports progress or results; without a
	// sink the loader's apply is dropped rather than run on the loader goroutine.
	Post func(fn func())

	mode             string // "list" | "rename"
	renameInput      *tui.Input
	renameTargetPath string

	onSelect func(sessionPath string)
	onCancel func()
	onExit   func()

	now           func() time.Time
	scheduleTimer func(ms int, fn func())
	deleteSession func(sessionPath string) SessionDeleteResult

	focused bool
}

// NewSessionSelectorComponent creates the selector.
func NewSessionSelectorComponent(currentSessionsLoader SessionsLoader, allSessionsLoader SessionsLoader, onSelect func(string), onCancel func(), onExit func(), requestRender func(), options SessionSelectorOptions) *SessionSelectorComponent {
	keybindings := options.Keybindings
	if keybindings == nil {
		keybindings = tui.GetKeybindings()
	}
	component := &SessionSelectorComponent{
		Container:             &tui.Container{},
		Post:                  options.Post,
		keybindings:           keybindings,
		currentSessionsLoader: currentSessionsLoader,
		allSessionsLoader:     allSessionsLoader,
		requestRender:         requestRender,
		scope:                 SessionScopeCurrent,
		sortMode:              SortThreaded,
		nameFilter:            NameFilterAll,
		mode:                  "list",
		renameInput:           tui.NewInput(tui.InputOptions{}),
		onSelect:              onSelect,
		onCancel:              onCancel,
		onExit:                onExit,
		renameSession:         options.RenameSession,
		now:                   time.Now,
		scheduleTimer:         func(ms int, fn func()) { time.AfterFunc(time.Duration(ms)*time.Millisecond, fn) },
		deleteSession:         sessionFileDeleter,
	}
	if options.Now != nil {
		component.now = options.Now
	}
	if options.ScheduleTimer != nil {
		component.scheduleTimer = options.ScheduleTimer
	}
	if options.DeleteSession != nil {
		component.deleteSession = options.DeleteSession
	}
	component.canRename = options.RenameSession != nil

	component.header = NewSessionSelectorHeader(component.scope, component.sortMode, component.nameFilter, requestRender)
	component.header.schedule = func(ms int, fn func()) {
		component.scheduleTimer(ms, func() { component.postApply(fn) })
	}
	showRenameHint := component.canRename
	if options.ShowRenameHint != nil {
		showRenameHint = *options.ShowRenameHint
	}
	component.header.SetShowRenameHint(showRenameHint)

	component.sessionList = NewSessionList(nil, false, component.sortMode, component.nameFilter, keybindings, options.CurrentSessionFilePath)
	component.sessionList.now = component.now
	component.buildBaseLayout(component.sessionList, true)

	component.renameInput.OnSubmit = func(value string) { component.confirmRename(value) }

	component.sessionList.OnSelect = func(sessionPath string) {
		component.header.SetStatusMessage(nil, 0)
		component.cancelLoads()
		if component.onSelect != nil {
			component.onSelect(sessionPath)
		}
	}
	component.sessionList.OnCancel = func() {
		component.header.SetStatusMessage(nil, 0)
		component.cancelLoads()
		if component.onCancel != nil {
			component.onCancel()
		}
	}
	component.sessionList.OnExit = func() {
		component.header.SetStatusMessage(nil, 0)
		component.cancelLoads()
		if component.onExit != nil {
			component.onExit()
		}
	}
	component.sessionList.OnToggleScope = component.toggleScope
	component.sessionList.OnToggleSort = component.toggleSortMode
	component.sessionList.OnToggleNameFilter = component.toggleNameFilter
	component.sessionList.OnRenameSession = func(sessionPath string) {
		if component.renameSession == nil {
			return
		}
		loading := component.currentLoad != nil
		if component.scope == SessionScopeAll {
			loading = component.allLoad != nil
		}
		sessions := component.currentSessions
		if component.scope == SessionScopeAll {
			sessions = component.allSessions
		}
		if loading {
			return
		}
		currentName := ""
		for _, session := range sessions {
			if session.Path == sessionPath {
				currentName = session.Name
				break
			}
		}
		component.enterRenameMode(sessionPath, currentName)
	}
	component.sessionList.OnTogglePath = func(showPath bool) {
		component.header.SetShowPath(showPath)
		component.requestRenderNow()
	}
	component.sessionList.OnDeleteConfirmationChange = func(path *string) {
		component.header.SetConfirmingDeletePath(path)
		component.requestRenderNow()
	}
	component.sessionList.OnError = func(message string) {
		component.header.SetStatusMessage(&sessionStatusMessage{Type: "error", Message: message}, 3000)
		component.requestRenderNow()
	}
	component.sessionList.OnDeleteSession = func(sessionPath string) {
		component.deleteSessionAndRefresh(sessionPath)
	}

	component.loadScope(SessionScopeCurrent)
	return component
}

// Render drains queued load results (under the renderer's lock, serialized
// with input handling) before rendering.
func (c *SessionSelectorComponent) Render(width int) []string {
	return c.Container.Render(width)
}

// requestRenderNow schedules a render.
func (c *SessionSelectorComponent) requestRenderNow() {
	if c.requestRender != nil {
		c.requestRender()
	}
}

// WaitForPendingLoads blocks until the in-flight loaders have finished (test
// seam). It does not run the posted applies; a test without a UI loop installs
// a Post queue and drains it after this returns.
func (c *SessionSelectorComponent) WaitForPendingLoads() {
	c.loads.Wait()
}

func (c *SessionSelectorComponent) buildBaseLayout(content tui.Component, showHeader bool) {
	c.Container.Clear()
	c.AddChild(tui.NewSpacer(1))
	c.AddChild(NewDynamicBorder(func(text string) string { return ActiveTheme().Fg("accent", text) }))
	c.AddChild(tui.NewSpacer(1))
	if showHeader {
		c.AddChild(c.header)
		c.AddChild(tui.NewSpacer(1))
	}
	c.AddChild(content)
	c.AddChild(tui.NewSpacer(1))
	c.AddChild(NewDynamicBorder(func(text string) string { return ActiveTheme().Fg("accent", text) }))
}

// HandleInput processes the selector input.
func (c *SessionSelectorComponent) HandleInput(data string) {
	if c.mode == "rename" {
		if tui.GetKeybindings().Matches(data, "tui.select.cancel") {
			c.exitRenameMode()
			return
		}
		c.renameInput.HandleInput(data)
		return
	}
	c.sessionList.HandleInput(data)
}

// SetFocused focuses the selector.
func (c *SessionSelectorComponent) SetFocused(focused bool) {
	c.focused = focused
	c.sessionList.SetFocused(focused)
	c.renameInput.SetFocused(focused)
	if focused && c.mode == "rename" {
		c.renameInput.SetFocused(true)
	}
}

// CapturesViewportInput reports that the list owns page keys; the rename input
// must let them through (upstream session-selector.ts).
func (c *SessionSelectorComponent) CapturesViewportInput() bool { return c.mode != "rename" }

// Focused reports the focus state.
func (c *SessionSelectorComponent) Focused() bool { return c.focused }

func (c *SessionSelectorComponent) cancelLoads() {
	if c.currentLoad != nil {
		c.currentLoad()
		c.currentLoad = nil
		c.currentSessions = nil
	}
	if c.allLoad != nil {
		c.allLoad()
		c.allLoad = nil
		c.allSessions = nil
	}
}

func (c *SessionSelectorComponent) enterRenameMode(sessionPath string, currentName string) {
	c.mode = "rename"
	c.renameTargetPath = sessionPath
	// The name comes from the session file: the editor would otherwise draw its
	// escape sequences (D342, D448).
	c.renameInput.SetValue(tui.SanitizeUntrustedText(currentName))
	c.renameInput.SetFocused(true)

	theme := ActiveTheme()
	panel := &tui.Container{}
	panel.AddChild(tui.NewText(theme.Bold("Rename Session"), 1, 0, nil))
	panel.AddChild(tui.NewSpacer(1))
	panel.AddChild(c.renameInput)
	panel.AddChild(tui.NewSpacer(1))
	panel.AddChild(tui.NewText(theme.Fg("muted",
		KeyText("tui.input.submit")+" to save · "+KeyText("tui.select.cancel")+" to cancel"), 1, 0, nil))

	c.buildBaseLayout(panel, false)
	c.requestRenderNow()
}

func (c *SessionSelectorComponent) exitRenameMode() {
	c.mode = "list"
	c.renameTargetPath = ""
	c.buildBaseLayout(c.sessionList, true)
	c.requestRenderNow()
}

func (c *SessionSelectorComponent) confirmRename(value string) {
	next := ai.JSTrim(value)
	if next == "" {
		return
	}
	target := c.renameTargetPath
	if target == "" {
		c.exitRenameMode()
		return
	}
	if c.renameSession == nil {
		c.exitRenameMode()
		return
	}
	c.renameSession(target, next, func(err error) {
		if err != nil {
			c.exitRenameMode()
			return
		}
		c.refreshSessionsAfterMutationThen(func() { c.exitRenameMode() })
	})
}

// deleteSessionAndRefresh deletes the file and updates the list in one step.
//
// It runs inline because the delete is now a single unlink (D443): there is no
// subprocess to stall the loop behind. An async version would only add the
// window where a second key event sees the row the first one is deleting.
func (c *SessionSelectorComponent) deleteSessionAndRefresh(sessionPath string) {
	result := c.deleteSession(sessionPath)
	if result.OK {
		c.currentSessions = filterOutSession(c.currentSessions, sessionPath)
		c.allSessions = filterOutSession(c.allSessions, sessionPath)
		sessions := c.currentSessions
		if c.scope == SessionScopeAll {
			sessions = c.allSessions
		}

		c.sessionList.SetSessions(sessions, c.scope == SessionScopeAll, false)
		message := "Session deleted"
		if result.Method == "trash" {
			message = "Session moved to trash"
		}
		c.header.SetStatusMessage(&sessionStatusMessage{Type: "info", Message: message}, 2000)
		c.refreshSessionsAfterMutation()
	} else {
		errorMessage := cmp.Or(result.Error, "Unknown error")
		c.header.SetStatusMessage(&sessionStatusMessage{Type: "error", Message: "Failed to delete: " + errorMessage}, 3000)
	}
	c.requestRenderNow()
}

func filterOutSession(sessions []coding.SessionInfo, sessionPath string) []coding.SessionInfo {
	if sessions == nil {
		return nil
	}
	filtered := make([]coding.SessionInfo, 0, len(sessions))
	for _, session := range sessions {
		if session.Path != sessionPath {
			filtered = append(filtered, session)
		}
	}
	return filtered
}

func (c *SessionSelectorComponent) loadScope(scope SessionScope) {
	c.loadScopeThen(scope, nil)
}

func (c *SessionSelectorComponent) loadScopeThen(scope SessionScope, onSettled func()) {
	alreadyLoading := c.currentLoad != nil
	if scope == SessionScopeAll {
		alreadyLoading = c.allLoad != nil
	}
	if alreadyLoading {
		if onSettled != nil {
			onSettled()
		}
		return
	}
	showCwd := scope == SessionScopeAll
	ctx, cancel := context.WithCancel(context.Background())
	if scope == SessionScopeCurrent {
		c.currentLoad = cancel
	} else {
		c.allLoad = cancel
	}

	c.header.SetScope(scope)
	c.header.SetLoading(true)
	c.requestRenderNow()

	c.loads.Go(func() {
		// A result can wait in the UI queue while its load is canceled.
		postApply := func(fn func()) {
			c.postApply(func() {
				if ctx.Err() == nil {
					fn()
				}
			})
		}
		// The worker is a pure producer: results are handed to the loop, which
		// owns the selector state (stage 4). Cancellation is observed through
		// the load context instead of shared state.
		onProgress := func(loaded int, total int, partialSessions []coding.SessionInfo) {
			if ctx.Err() != nil {
				return
			}
			if partialSessions != nil {
				sessions := append([]coding.SessionInfo{}, partialSessions...)
				postApply(func() {
					if scope == SessionScopeCurrent {
						c.currentSessions = sessions
					} else {
						c.allSessions = sessions
					}
					if scope == c.scope {
						c.sessionList.SetSessions(sessions, showCwd, true)
					}
				})
			}
			postApply(func() {
				if scope != c.scope {
					return
				}
				c.header.SetProgress(loaded, total)
				c.requestRenderNow()
			})
		}

		loader := c.currentSessionsLoader
		if scope == SessionScopeAll {
			loader = c.allSessionsLoader
		}
		sessions, err := loader(ctx, onProgress)
		if ctx.Err() != nil {
			if onSettled != nil {
				c.postApply(onSettled)
			}
			return
		}

		message := ""
		if err != nil {
			message = err.Error()
			// Upstream's catch clears the scope's cache even if a loader
			// returned rows alongside its error.
			sessions = nil
		}
		postApply(func() {
			if scope == SessionScopeCurrent {
				c.currentSessions = sessions
				c.currentLoad = nil
			} else {
				c.allSessions = sessions
				c.allLoad = nil
			}
			if scope != c.scope {
				return
			}
			if message != "" {
				c.header.SetLoading(false)
				c.header.SetStatusMessage(&sessionStatusMessage{Type: "error", Message: "Failed to load sessions: " + message}, 4000)
				c.sessionList.SetSessions(nil, showCwd, false)
			} else {
				c.header.SetLoading(false)
				c.sessionList.SetSessions(sessions, showCwd, false)
			}
			c.requestRenderNow()
		})
		if onSettled != nil {
			c.postApply(onSettled)
		}
	})
}

// postApply hands a background loader result to the UI loop through the Post
// sink. The loader worker is a pure producer: it must never touch the selector
// state off the owner goroutine, so with no sink the result is dropped instead
// of run inline (running it inline raced the loader's container mutation
// against the owner's Render). Tests without a loop install a Post queue.
func (c *SessionSelectorComponent) postApply(fn func()) {
	if c.Post == nil {
		return
	}
	c.Post(fn)
}

func (c *SessionSelectorComponent) toggleSortMode() {
	switch c.sortMode {
	case SortThreaded:
		c.sortMode = SortRecent
	case SortRecent:
		c.sortMode = SortRelevance
	default:
		c.sortMode = SortThreaded
	}
	c.header.SetSortMode(c.sortMode)
	c.sessionList.SetSortMode(c.sortMode)
	c.requestRenderNow()
}

func (c *SessionSelectorComponent) toggleNameFilter() {
	if c.nameFilter == NameFilterAll {
		c.nameFilter = NameFilterNamed
	} else {
		c.nameFilter = NameFilterAll
	}
	c.header.SetNameFilter(c.nameFilter)
	c.sessionList.SetNameFilter(c.nameFilter)
	c.requestRenderNow()
}

func (c *SessionSelectorComponent) refreshSessionsAfterMutation() {
	c.refreshSessionsAfterMutationThen(nil)
}

func (c *SessionSelectorComponent) refreshSessionsAfterMutationThen(onSettled func()) {
	c.cancelLoads()
	c.currentSessions = nil
	c.allSessions = nil
	scope := c.scope
	c.loadScopeThen(scope, onSettled)
}

func (c *SessionSelectorComponent) toggleScope() {
	if c.scope == SessionScopeCurrent {
		c.scope = SessionScopeAll
	} else {
		c.scope = SessionScopeCurrent
	}
	sessions := c.currentSessions
	loading := c.currentLoad != nil
	if c.scope == SessionScopeAll {
		sessions = c.allSessions
		loading = c.allLoad != nil
	}

	c.header.SetScope(c.scope)
	c.header.SetLoading(loading)
	partial := loading || sessions == nil
	startLoad := sessions == nil && !loading
	if sessions == nil {
		sessions = []coding.SessionInfo{}
	}
	c.sessionList.SetSessions(sessions, c.scope == SessionScopeAll, partial)
	c.requestRenderNow()
	if startLoad {
		c.loadScope(c.scope)
	}
}

// GetSessionList returns the session list.
func (c *SessionSelectorComponent) GetSessionList() *SessionList { return c.sessionList }

// GetHeader returns the header.
func (c *SessionSelectorComponent) GetHeader() *SessionSelectorHeader { return c.header }

// Mode returns the current mode (test helper).
func (c *SessionSelectorComponent) Mode() string { return c.mode }
