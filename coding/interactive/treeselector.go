package interactive

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of src/modes/interactive/components/tree-selector.ts: the session tree
// navigator with folding, filters, labels and the horizontal viewport.

// FilterMode filters the tree display.
type FilterMode = string

// Filter modes.
const (
	FilterDefault     FilterMode = "default"
	FilterNoTools     FilterMode = "no-tools"
	FilterUserOnly    FilterMode = "user-only"
	FilterLabeledOnly FilterMode = "labeled-only"
	FilterAll         FilterMode = "all"
)

// TreeFilterModes is the filter cycle order.
var TreeFilterModes = []FilterMode{FilterDefault, FilterNoTools, FilterUserOnly, FilterLabeledOnly, FilterAll}

// gutterInfo marks an ancestor branch position.
type gutterInfo struct {
	Position int
	Show     bool
}

type visibleChildrenKey struct {
	EntryID string
	IsRoot  bool
}

// flatNode is a flattened tree node with its visual structure.
type flatNode struct {
	Node               *coding.SessionTreeNode
	Indent             int
	ShowConnector      bool
	IsLast             bool
	Gutters            []gutterInfo
	IsVirtualRootChild bool

	// The tree is immutable while the selector is open except for labels, so
	// the decoded message and the lowercased searchable text are computed once
	// per node instead of once per keystroke (M66).
	messageDecoded  bool
	message         treeMessage
	blocksKnown     bool
	blocks          []treeContentBlock
	searchTextCache string
	searchTextKnown bool
	hasTextKnown    bool
	hasText         bool
}

type horizontalViewportRow struct {
	Gutter     string
	Body       string
	AnchorCol  int
	BodyWidth  int
	IsSelected bool
}

const (
	treeGutterWidth              = 2
	minVisibleAnchorContentWidth = 4
	maxVisibleAnchorContentWidth = 20
	minAnchorContextWidth        = 2
	maxAnchorContextWidth        = 12
)

// renderHorizontalViewport clips the tree rows horizontally, keeping the
// gutter visible and panning only when the selected row's anchor needs it.
func renderHorizontalViewport(rows []horizontalViewportRow, width int) []string {
	viewportWidth := max(0, width-treeGutterWidth)
	maxBodyWidth := 0
	for _, row := range rows {
		maxBodyWidth = max(maxBodyWidth, row.BodyWidth)
	}
	maxHorizontalScroll := max(0, maxBodyWidth-viewportWidth)

	var selectedRow *horizontalViewportRow
	for index := range rows {
		if rows[index].IsSelected {
			selectedRow = &rows[index]
			break
		}
	}

	horizontalScroll := 0
	if selectedRow != nil && maxHorizontalScroll > 0 {
		minVisible := min(maxVisibleAnchorContentWidth,
			max(minVisibleAnchorContentWidth, viewportWidth/3))
		if selectedRow.AnchorCol > viewportWidth-minVisible {
			anchorContext := min(maxAnchorContextWidth,
				max(minAnchorContextWidth, viewportWidth/4))
			horizontalScroll = min(maxHorizontalScroll, selectedRow.AnchorCol-anchorContext)
		}
	}

	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		var line string
		if horizontalScroll > 0 {
			line = row.Gutter + tui.SliceByColumn(row.Body, horizontalScroll, viewportWidth, true) + "\x1b[0m"
		} else {
			line = row.Gutter + row.Body
		}
		lines = append(lines, tui.TruncateToWidth(line, width, "", false))
	}
	return lines
}

// treeMessage is the decoded view of a session entry's message.
type treeMessage struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     *string         `json:"toolName"`
	Command      string          `json:"command"`
}

// toolCallInfo is a tool call extracted from an assistant message. Arguments
// stay raw: a row only formats the calls of the lines on screen, so the whole
// session's argument maps are never materialized.
type toolCallInfo struct {
	Name      string
	Arguments json.RawMessage
}

// toolCallArguments decodes a call's arguments for the row that shows them,
// the way JSON.parse does: an out-of-range number (Infinity) in one member
// must not discard the whole object (ai.ParseJavaScriptRecord).
func (c toolCallInfo) toolCallArguments() map[string]any {
	if len(c.Arguments) == 0 {
		return nil
	}
	args, _ := ai.ParseJavaScriptRecord(c.Arguments)
	return args
}

// treeContentBlock is one decoded content block. Text and tool-call fields share
// the type so a single decode serves has-text, the tool-call map and the search
// text.
type treeContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// TreeList is the tree list component.
type TreeList struct {
	flatNodes       []*flatNode
	filteredNodes   []*flatNode
	selectedIndex   int
	currentLeafID   *string
	maxVisibleLines int
	filterMode      FilterMode
	searchQuery     string
	toolCallMap     map[string]toolCallInfo
	// toolCallArgs caches the decoded arguments of the calls whose rows have
	// been rendered. The tree is immutable while the selector is open.
	toolCallArgs map[string]map[string]any
	// toolCallArgsTexts caches the same calls' JSON.stringify form, with the
	// key order the model sent.
	toolCallArgsTexts   map[string]string
	multipleRoots       bool
	showLabelTimestamps bool
	activePathIDs       map[string]bool
	visibleParentMap    map[string]*string
	visibleChildrenMap  map[visibleChildrenKey][]string
	lastSelectedID      *string
	foldedNodes         map[string]bool
	// contentPreviews and contentTexts cache a decoded row preview and a decoded
	// full content per entry id. Content is immutable after append, and a render
	// shows only a preview of it, so decoding per frame was pure waste.
	contentPreviews map[string]string
	contentTexts    map[string]string

	OnSelect    func(entryID string)
	OnCancel    func()
	OnCopy      func(text string, hasText bool)
	OnLabelEdit func(entryID string, currentLabel string, hasLabel bool)

	now func() time.Time
}

// NewTreeList creates the tree list.
func NewTreeList(tree []*coding.SessionTreeNode, currentLeafID *string, maxVisibleLines int, initialSelectedID *string, initialFilterMode FilterMode) *TreeList {
	list := &TreeList{
		currentLeafID:      currentLeafID,
		maxVisibleLines:    maxVisibleLines,
		filterMode:         FilterDefault,
		toolCallMap:        map[string]toolCallInfo{},
		activePathIDs:      map[string]bool{},
		visibleParentMap:   map[string]*string{},
		visibleChildrenMap: map[visibleChildrenKey][]string{},
		foldedNodes:        map[string]bool{},
		now:                time.Now,
	}
	if initialFilterMode != "" {
		list.filterMode = initialFilterMode
	}
	list.multipleRoots = len(tree) > 1
	list.flatNodes = list.flattenTree(tree)
	list.buildActivePath()
	list.ApplyFilter()

	targetID := initialSelectedID
	if targetID == nil {
		targetID = currentLeafID
	}
	list.selectedIndex = list.findNearestVisibleIndex(targetID)
	if node := list.selectedNode(); node != nil {
		id := node.Node.Entry.ID
		list.lastSelectedID = &id
	}
	return list
}

// SetNow overrides the clock (test seam for label timestamps).
func (t *TreeList) SetNow(now func() time.Time) { t.now = now }

func (t *TreeList) selectedNode() *flatNode {
	if t.selectedIndex < 0 || t.selectedIndex >= len(t.filteredNodes) {
		return nil
	}
	return t.filteredNodes[t.selectedIndex]
}

func (t *TreeList) findNearestVisibleIndex(entryID *string) int {
	if len(t.filteredNodes) == 0 {
		return 0
	}
	entryMap := map[string]*flatNode{}
	for _, node := range t.flatNodes {
		entryMap[node.Node.Entry.ID] = node
	}
	visibleIndex := map[string]int{}
	for index, node := range t.filteredNodes {
		visibleIndex[node.Node.Entry.ID] = index
	}

	currentID := entryID
	for currentID != nil {
		if index, ok := visibleIndex[*currentID]; ok {
			return index
		}
		node, ok := entryMap[*currentID]
		if !ok {
			break
		}
		currentID = node.Node.Entry.ParentID
	}
	return len(t.filteredNodes) - 1
}

func (t *TreeList) buildActivePath() {
	t.activePathIDs = map[string]bool{}
	if t.currentLeafID == nil {
		return
	}
	entryMap := map[string]*flatNode{}
	for _, node := range t.flatNodes {
		entryMap[node.Node.Entry.ID] = node
	}
	currentID := t.currentLeafID
	for currentID != nil {
		t.activePathIDs[*currentID] = true
		node, ok := entryMap[*currentID]
		if !ok {
			break
		}
		currentID = node.Node.Entry.ParentID
	}
}

type treeStackItem struct {
	node               *coding.SessionTreeNode
	indent             int
	justBranched       bool
	showConnector      bool
	isLast             bool
	gutters            []gutterInfo
	isVirtualRootChild bool
}

// childGutters is the gutter list a node's children inherit: the node's own,
// plus, when the node shows a connector, an entry at its connector column that
// draws a continuation line unless the node is its parent's last child
// (upstream flattenTree and recalculateVisualStructure).
func (t *TreeList) childGutters(gutters []gutterInfo, indent int, connectorDisplayed bool, isLast bool) []gutterInfo {
	if !connectorDisplayed {
		return gutters
	}
	displayIndent := indent
	if t.multipleRoots {
		displayIndent = max(0, indent-1)
	}
	return append(append([]gutterInfo{}, gutters...), gutterInfo{Position: max(0, displayIndent-1), Show: !isLast})
}

func (t *TreeList) flattenTree(roots []*coding.SessionTreeNode) []*flatNode {
	var result []*flatNode
	t.toolCallMap = map[string]toolCallInfo{}

	// Post-order computation of which subtrees contain the active leaf.
	containsActive := map[*coding.SessionTreeNode]bool{}
	{
		var allNodes []*coding.SessionTreeNode
		preOrder := append([]*coding.SessionTreeNode{}, roots...)
		for len(preOrder) > 0 {
			node := preOrder[len(preOrder)-1]
			preOrder = preOrder[:len(preOrder)-1]
			allNodes = append(allNodes, node)
			for _, v := range slices.Backward(node.Children) {
				preOrder = append(preOrder, v)
			}
		}
		for _, node := range slices.Backward(allNodes) {

			has := t.currentLeafID != nil && node.Entry.ID == *t.currentLeafID
			for _, child := range node.Children {
				if containsActive[child] {
					has = true
				}
			}
			containsActive[node] = has
		}
	}

	multipleRoots := len(roots) > 1
	// The root holding the current leaf comes first, as the reference's
	// `Number(containsActive.get(b)) - Number(containsActive.get(a))` orders it,
	// so the branch being read is at the top of the view.
	orderedRoots := append([]*coding.SessionTreeNode{}, roots...)
	sort.SliceStable(orderedRoots, func(i int, j int) bool {
		return containsActive[orderedRoots[i]] && !containsActive[orderedRoots[j]]
	})

	var stack []treeStackItem
	for index, orderedRoot := range slices.Backward(orderedRoots) {
		isLast := index == len(orderedRoots)-1
		indent := 0
		if multipleRoots {
			indent = 1
		}
		stack = append(stack, treeStackItem{
			node: orderedRoot, indent: indent, justBranched: multipleRoots,
			showConnector: multipleRoots, isLast: isLast, isVirtualRootChild: multipleRoots,
		})
	}

	for len(stack) > 0 {
		item := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		entry := item.node.Entry
		flat := &flatNode{
			Node: item.node, Indent: item.indent, ShowConnector: item.showConnector,
			IsLast: item.isLast, Gutters: item.gutters, IsVirtualRootChild: item.isVirtualRootChild,
		}
		if entry.Type == "message" {
			message := decodeTreeMessage(entry.Message)
			// Seed the decode so the filter pass, the search text and the display
			// path reuse it rather than decoding the same entry again.
			flat.message = message
			flat.messageDecoded = true
			if message.Role == "assistant" {
				flat.blocks = parseContentBlocks(message.Content)
				flat.blocksKnown = true
				for _, block := range flat.blocks {
					if block.Type == "toolCall" {
						t.toolCallMap[block.ID] = toolCallInfo{Name: block.Name, Arguments: block.Arguments}
					}
				}
			}
		}

		result = append(result, flat)

		children := item.node.Children
		multipleChildren := len(children) > 1

		var prioritized, rest []*coding.SessionTreeNode
		for _, child := range children {
			if containsActive[child] {
				prioritized = append(prioritized, child)
			} else {
				rest = append(rest, child)
			}
		}
		orderedChildren := append(prioritized, rest...)

		childIndent := item.indent
		if multipleChildren {
			childIndent = item.indent + 1
		} else if item.justBranched && item.indent > 0 {
			childIndent = item.indent + 1
		}

		childGutters := t.childGutters(item.gutters, item.indent, item.showConnector && !item.isVirtualRootChild, item.isLast)

		for index, o := range slices.Backward(orderedChildren) {
			childIsLast := index == len(orderedChildren)-1
			stack = append(stack, treeStackItem{
				node: o, indent: childIndent, justBranched: multipleChildren,
				showConnector: multipleChildren, isLast: childIsLast, gutters: childGutters,
			})
		}
	}
	return result
}

// ApplyFilter applies the filter mode, search query and folded nodes.
func (t *TreeList) ApplyFilter() {
	if len(t.filteredNodes) > 0 {
		if node := t.selectedNode(); node != nil {
			id := node.Node.Entry.ID
			t.lastSelectedID = &id
		}
	}

	searchTokens := ai.JSSplitWhitespace(ai.JSLower(t.searchQuery))

	t.filteredNodes = nil
	for _, flatNode := range t.flatNodes {
		entry := flatNode.Node.Entry
		if entry.Type == "usage" {
			continue
		}
		isCurrentLeaf := t.currentLeafID != nil && entry.ID == *t.currentLeafID

		if entry.Type == "message" && !isCurrentLeaf {
			message := t.nodeMessage(flatNode)
			if message.Role == "assistant" {
				hasText := t.nodeHasText(flatNode, message)
				isErrorOrAborted := message.StopReason != "" && message.StopReason != "stop" && message.StopReason != "toolUse"
				if !hasText && !isErrorOrAborted {
					continue
				}
			}
		}

		isSettingsEntry := entry.Type == "label" || entry.Type == "context_edit" || entry.Type == "custom" ||
			entry.Type == "model_change" || entry.Type == "thinking_level_change" || entry.Type == "session_info"

		var passesFilter bool
		switch t.filterMode {
		case FilterUserOnly:
			passesFilter = entry.Type == "message" && t.nodeMessage(flatNode).Role == "user"
		case FilterNoTools:
			passesFilter = !isSettingsEntry && (entry.Type != "message" || t.nodeMessage(flatNode).Role != "toolResult")
		case FilterLabeledOnly:
			passesFilter = flatNode.Node.HasLabel
		case FilterAll:
			passesFilter = true
		default:
			passesFilter = !isSettingsEntry
		}
		if !passesFilter {
			continue
		}

		if len(searchTokens) > 0 {
			nodeText := t.nodeSearchText(flatNode)
			allMatch := true
			for _, token := range searchTokens {
				if !strings.Contains(nodeText, token) {
					allMatch = false
					break
				}
			}
			if !allMatch {
				continue
			}
		}
		t.filteredNodes = append(t.filteredNodes, flatNode)
	}

	if len(t.foldedNodes) > 0 {
		skip := map[string]bool{}
		for _, flatNode := range t.flatNodes {
			entry := flatNode.Node.Entry
			if entry.ParentID != nil && (t.foldedNodes[*entry.ParentID] || skip[*entry.ParentID]) {
				skip[entry.ID] = true
			}
		}
		kept := t.filteredNodes[:0]
		for _, flatNode := range t.filteredNodes {
			if !skip[flatNode.Node.Entry.ID] {
				kept = append(kept, flatNode)
			}
		}
		t.filteredNodes = kept
	}

	t.recalculateVisualStructure()

	if t.lastSelectedID != nil {
		t.selectedIndex = t.findNearestVisibleIndex(t.lastSelectedID)
	} else if t.selectedIndex >= len(t.filteredNodes) {
		t.selectedIndex = max(0, len(t.filteredNodes)-1)
	}

	if len(t.filteredNodes) > 0 {
		if node := t.selectedNode(); node != nil {
			id := node.Node.Entry.ID
			t.lastSelectedID = &id
		}
	}
}

func (t *TreeList) recalculateVisualStructure() {
	if len(t.filteredNodes) == 0 {
		return
	}
	visibleIDs := map[string]bool{}
	for _, node := range t.filteredNodes {
		visibleIDs[node.Node.Entry.ID] = true
	}
	entryMap := map[string]*flatNode{}
	for _, node := range t.flatNodes {
		entryMap[node.Node.Entry.ID] = node
	}

	findVisibleAncestor := func(nodeID string) *string {
		var currentID *string
		if node, ok := entryMap[nodeID]; ok {
			currentID = node.Node.Entry.ParentID
		}
		for currentID != nil {
			if visibleIDs[*currentID] {
				return currentID
			}
			node, ok := entryMap[*currentID]
			if !ok {
				return nil
			}
			currentID = node.Node.Entry.ParentID
		}
		return nil
	}

	visibleParent := map[string]*string{}
	visibleChildren := map[visibleChildrenKey][]string{}
	rootKey := visibleChildrenKey{IsRoot: true}
	visibleChildren[rootKey] = nil

	for _, flatNode := range t.filteredNodes {
		nodeID := flatNode.Node.Entry.ID
		ancestorID := findVisibleAncestor(nodeID)
		visibleParent[nodeID] = ancestorID
		key := rootKey
		if ancestorID != nil {
			key = visibleChildrenKey{EntryID: *ancestorID}
		}
		visibleChildren[key] = append(visibleChildren[key], nodeID)
	}

	visibleRootIDs := visibleChildren[rootKey]
	t.multipleRoots = len(visibleRootIDs) > 1

	filteredNodeMap := map[string]*flatNode{}
	for _, flatNode := range t.filteredNodes {
		filteredNodeMap[flatNode.Node.Entry.ID] = flatNode
	}

	type recalcItem struct {
		nodeID             string
		indent             int
		justBranched       bool
		showConnector      bool
		isLast             bool
		gutters            []gutterInfo
		isVirtualRootChild bool
	}
	var stack []recalcItem
	for index, visibleRootID := range slices.Backward(visibleRootIDs) {
		isLast := index == len(visibleRootIDs)-1
		indent := 0
		if t.multipleRoots {
			indent = 1
		}
		stack = append(stack, recalcItem{
			nodeID: visibleRootID, indent: indent, justBranched: t.multipleRoots,
			showConnector: t.multipleRoots, isLast: isLast, isVirtualRootChild: t.multipleRoots,
		})
	}

	for len(stack) > 0 {
		item := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		flatNode, ok := filteredNodeMap[item.nodeID]
		if !ok {
			continue
		}
		flatNode.Indent = item.indent
		flatNode.ShowConnector = item.showConnector
		flatNode.IsLast = item.isLast
		flatNode.Gutters = item.gutters
		flatNode.IsVirtualRootChild = item.isVirtualRootChild

		children := visibleChildren[visibleChildrenKey{EntryID: item.nodeID}]
		multipleChildren := len(children) > 1

		childIndent := item.indent
		if multipleChildren {
			childIndent = item.indent + 1
		} else if item.justBranched && item.indent > 0 {
			childIndent = item.indent + 1
		}

		childGutters := t.childGutters(item.gutters, item.indent, item.showConnector && !item.isVirtualRootChild, item.isLast)

		for index, c := range slices.Backward(children) {
			childIsLast := index == len(children)-1
			stack = append(stack, recalcItem{
				nodeID: c, indent: childIndent, justBranched: multipleChildren,
				showConnector: multipleChildren, isLast: childIsLast, gutters: childGutters,
			})
		}
	}

	t.visibleParentMap = visibleParent
	t.visibleChildrenMap = visibleChildren
}

// contextEditAction maps a context_edit entry's replacement to upstream's
// action word: a null replacement omits the target, anything else replaces it.
func contextEditAction(entry coding.SessionEntry) string {
	if string(entry.Replacement) == "null" {
		return "omit"
	}
	return "replace"
}

func (t *TreeList) getSearchableText(node *coding.SessionTreeNode) string {
	entry := node.Entry
	var parts []string
	if node.HasLabel && node.Label != "" {
		parts = append(parts, node.Label)
	}
	switch entry.Type {
	case "message":
		message := decodeTreeMessage(entry.Message)
		parts = append(parts, message.Role)
		if len(message.Content) > 0 {
			parts = append(parts, t.entryPreview(entry.ID, message.Content))
		}
		if message.Role == "bashExecution" && message.Command != "" {
			parts = append(parts, message.Command)
		}
	case "custom_message":
		parts = append(parts, entry.CustomType)
		// A string content is searched in full; content blocks go through
		// extractContent like upstream.
		var text string
		if err := json.Unmarshal(entry.Content, &text); err == nil {
			parts = append(parts, text)
		} else {
			parts = append(parts, t.entryPreview(entry.ID, entry.Content))
		}
	case "compaction":
		parts = append(parts, "compaction")
	case "branch_summary":
		parts = append(parts, "branch summary", entry.Summary)
	case "session_info":
		parts = append(parts, "title")
		if entry.Name != nil && *entry.Name != "" {
			parts = append(parts, *entry.Name)
		}
	case "model_change":
		parts = append(parts, "model", entry.ModelID)
	case "thinking_level_change":
		parts = append(parts, "thinking", entry.ThinkingLevel)
	case "custom":
		parts = append(parts, "custom", entry.CustomType)
	case "context_edit":
		parts = append(parts, "context edit", contextEditAction(entry), entry.TargetID)
	case "label":
		label := ""
		if entry.Label != nil {
			label = *entry.Label
		}
		parts = append(parts, "label", label)
	}
	return strings.Join(parts, " ")
}

// Invalidate is a no-op.
func (t *TreeList) Invalidate() {}

// nodeMessage decodes a node's message once and reuses it across filter passes.
func (t *TreeList) nodeMessage(id *flatNode) treeMessage {
	if !id.messageDecoded {
		id.message = decodeTreeMessage(id.Node.Entry.Message)
		id.messageDecoded = true
	}
	return id.message
}

// decodedToolCallArguments returns a call's arguments for the row that shows
// them, decoding once per call rather than once per frame.
func (t *TreeList) decodedToolCallArguments(id string, call toolCallInfo) map[string]any {
	if args, ok := t.toolCallArgs[id]; ok {
		return args
	}
	args := call.toolCallArguments()
	if t.toolCallArgs == nil {
		t.toolCallArgs = map[string]map[string]any{}
	}
	t.toolCallArgs[id] = args
	return args
}

// decodedToolCallArgumentsText is JSON.stringify(args) for the row that shows
// the call, keeping the member order the model sent: the reference's default
// label branch stringifies the object JSON.parse produced, where a
// map[string]any would sort the keys.
func (t *TreeList) decodedToolCallArgumentsText(id string, call toolCallInfo) string {
	if text, ok := t.toolCallArgsTexts[id]; ok {
		return text
	}
	text := ""
	if ordered, ok := ai.ParseJavaScriptJSONValue(call.Arguments); ok {
		text = string(ordered)
	}
	if t.toolCallArgsTexts == nil {
		t.toolCallArgsTexts = map[string]string{}
	}
	t.toolCallArgsTexts[id] = text
	return text
}

// nodeBlocks decodes a node's content blocks once and reuses them for the
// has-text check, the tool-call map and the search text.
func (t *TreeList) nodeBlocks(id *flatNode) []treeContentBlock {
	if !id.blocksKnown {
		id.blocks = parseContentBlocks(t.nodeMessage(id).Content)
		id.blocksKnown = true
	}
	return id.blocks
}

// nodeHasText reports whether a message carries text blocks, reading them from
// the node's single content decode rather than re-parsing the content.
func (t *TreeList) nodeHasText(id *flatNode, message treeMessage) bool {
	if !id.hasTextKnown {
		id.hasText = hasTextContent(message.Content, t.nodeBlocks(id))
		id.hasTextKnown = true
	}
	return id.hasText
}

// nodeSearchText is nodeMessage for the searchable text: the lowercased form is
// reused across keystrokes. A label is part of that text, so UpdateNodeLabel
// drops the cached value.
func (t *TreeList) nodeSearchText(id *flatNode) string {
	if !id.searchTextKnown {
		id.searchTextCache = ai.JSLower(t.getSearchableText(id.Node))
		id.searchTextKnown = true
	}
	return id.searchTextCache
}

// GetSearchQuery returns the current search query.
func (t *TreeList) GetSearchQuery() string { return t.searchQuery }

// GetSelectedNode returns the selected tree node.
func (t *TreeList) GetSelectedNode() *coding.SessionTreeNode {
	node := t.selectedNode()
	if node == nil {
		return nil
	}
	return node.Node
}

// CopySelected copies the selected entry's text.
func (t *TreeList) CopySelected() {
	node := t.GetSelectedNode()
	if node == nil {
		if t.OnCopy != nil {
			t.OnCopy("", false)
		}
		return
	}
	text, ok := t.getEntryCopyText(node)
	if t.OnCopy != nil {
		t.OnCopy(text, ok)
	}
}

// UpdateNodeLabel sets or clears a node's label.
func (t *TreeList) UpdateNodeLabel(entryID string, label *string, labelTimestamp string) {
	for _, flatNode := range t.flatNodes {
		if flatNode.Node.Entry.ID != entryID {
			continue
		}
		if label != nil {
			flatNode.Node.Label = *label
			flatNode.Node.HasLabel = true
			flatNode.Node.LabelTimestamp = ""
			if *label != "" {
				if labelTimestamp != "" {
					flatNode.Node.LabelTimestamp = labelTimestamp
				} else {
					// Upstream stamps new Date().toISOString(): three fractional
					// digits, which RFC3339Nano (nine, or none) does not produce.
					// The session's own entries use the same layout.
					flatNode.Node.LabelTimestamp = t.now().UTC().Format(coding.SessionTimestampLayout)
				}
			}
		} else {
			flatNode.Node.Label = ""
			flatNode.Node.HasLabel = false
			flatNode.Node.LabelTimestamp = ""
		}
		// The label is part of the searchable text; drop the cached form.
		flatNode.searchTextKnown = false
		flatNode.searchTextCache = ""
		return
	}
}

func (t *TreeList) getStatusLabels() string {
	var labels string
	switch t.filterMode {
	case FilterNoTools:
		labels += " [no-tools]"
	case FilterUserOnly:
		labels += " [user]"
	case FilterLabeledOnly:
		labels += " [labeled]"
	case FilterAll:
		labels += " [all]"
	}
	if t.showLabelTimestamps {
		labels += " [+label time]"
	}
	return labels
}

// Render renders the tree list.
func (t *TreeList) Render(width int) []string {
	theme := ActiveTheme()
	var lines []string

	if len(t.filteredNodes) == 0 {
		lines = append(lines, tui.TruncateToWidth(theme.Fg("muted", "  No entries found"), width, "", false))
		lines = append(lines, tui.TruncateToWidth(theme.Fg("muted", "  (0/0)"+t.getStatusLabels()), width, "", false))
		return lines
	}

	startIndex := max(0, min(
		t.selectedIndex-t.maxVisibleLines/2,
		len(t.filteredNodes)-t.maxVisibleLines,
	))
	endIndex := min(startIndex+t.maxVisibleLines, len(t.filteredNodes))

	var rows []horizontalViewportRow
	for i := startIndex; i < endIndex; i++ {
		flatNode := t.filteredNodes[i]
		entry := flatNode.Node.Entry
		isSelected := i == t.selectedIndex

		cursor := "  "
		if isSelected {
			cursor = theme.Fg("accent", "› ")
		}

		displayIndent := flatNode.Indent
		if t.multipleRoots {
			displayIndent = max(0, flatNode.Indent-1)
		}

		connector := ""
		if flatNode.ShowConnector && !flatNode.IsVirtualRootChild {
			if flatNode.IsLast {
				connector = "└─ "
			} else {
				connector = "├─ "
			}
		}
		connectorPosition := -1
		if connector != "" {
			connectorPosition = displayIndent - 1
		}

		totalChars := displayIndent * 3
		prefixChars := make([]string, 0, totalChars)
		isFolded := t.foldedNodes[entry.ID]
		for index := range totalChars {
			level := index / 3
			posInLevel := index % 3

			var gutter *gutterInfo
			for gi := range flatNode.Gutters {
				if flatNode.Gutters[gi].Position == level {
					gutter = &flatNode.Gutters[gi]
					break
				}
			}
			switch {
			case gutter != nil:
				if posInLevel == 0 && gutter.Show {
					prefixChars = append(prefixChars, "│")
				} else {
					prefixChars = append(prefixChars, " ")
				}
			case connector != "" && level == connectorPosition:
				switch posInLevel {
				case 0:
					if flatNode.IsLast {
						prefixChars = append(prefixChars, "└")
					} else {
						prefixChars = append(prefixChars, "├")
					}
				case 1:
					foldable := t.isFoldable(entry.ID)
					switch {
					case isFolded:
						prefixChars = append(prefixChars, "⊞")
					case foldable:
						prefixChars = append(prefixChars, "⊟")
					default:
						prefixChars = append(prefixChars, "─")
					}
				default:
					prefixChars = append(prefixChars, " ")
				}
			default:
				prefixChars = append(prefixChars, " ")
			}
		}
		prefix := strings.Join(prefixChars, "")

		showsFoldInConnector := flatNode.ShowConnector && !flatNode.IsVirtualRootChild
		foldMarker := ""
		if isFolded && !showsFoldInConnector {
			foldMarker = theme.Fg("accent", "⊞ ")
		}

		pathMarker := ""
		if t.activePathIDs[entry.ID] {
			pathMarker = theme.Fg("accent", "• ")
		}

		label := ""
		if flatNode.Node.HasLabel && flatNode.Node.Label != "" {
			// A label is stored in the session file, so a planted or shared
			// session chooses these bytes (D342).
			label = theme.Fg("warning", "["+tui.SanitizeUntrustedText(flatNode.Node.Label)+"] ")
		}
		labelTimestamp := ""
		if t.showLabelTimestamps && flatNode.Node.HasLabel && flatNode.Node.Label != "" && flatNode.Node.LabelTimestamp != "" {
			// Only pad a stamp that actually rendered. The reference always
			// interpolates its formatted stamp, so its own padded text is never
			// empty, but a stamp this port cannot parse (an ISO expanded year, a
			// hand-edited value) formats to "", and appending " " to that put a
			// one-column blank between the label and the entry text (D697).
			if formatted := t.formatLabelTimestamp(flatNode.Node.LabelTimestamp); formatted != "" {
				labelTimestamp = theme.Fg("muted", formatted+" ")
			}
		}
		content := t.getEntryDisplayText(flatNode, isSelected)
		prefixPart := theme.Fg("dim", prefix) + foldMarker + pathMarker
		anchorCol := tui.VisibleWidth(prefixPart)
		gutter := cursor
		body := prefixPart + label + labelTimestamp + content
		if isSelected {
			gutter = theme.Bg("selectedBg", gutter)
			body = theme.Bg("selectedBg", body)
		}
		rows = append(rows, horizontalViewportRow{
			Gutter: gutter, Body: body, AnchorCol: anchorCol,
			BodyWidth: tui.VisibleWidth(body), IsSelected: isSelected,
		})
	}

	lines = append(lines, renderHorizontalViewport(rows, width)...)
	lines = append(lines, tui.TruncateToWidth(theme.Fg("muted",
		"  ("+strconv.Itoa(t.selectedIndex+1)+"/"+strconv.Itoa(len(t.filteredNodes))+")"+t.getStatusLabels()), width, "", false))
	return lines
}

func (t *TreeList) getEntryDisplayText(id *flatNode, isSelected bool) string {
	theme := ActiveTheme()
	entry := id.Node.Entry
	var result string

	normalize := func(value string) string {
		value = tui.SanitizeUntrustedText(value)
		value = strings.ReplaceAll(value, "\n", " ")
		value = strings.ReplaceAll(value, "\t", " ")
		return ai.JSTrim(value)
	}

	switch entry.Type {
	case "message":
		message := t.nodeMessage(id)
		switch message.Role {
		case "user":
			result = theme.Fg("accent", "user: ") + normalize(t.entryPreview(entry.ID, message.Content))
		case "assistant":
			textContent := normalize(t.entryPreview(entry.ID, message.Content))
			switch {
			case textContent != "":
				result = theme.Fg("success", "assistant: ") + textContent
			case message.StopReason == "aborted":
				result = theme.Fg("success", "assistant: ") + theme.Fg("muted", "(aborted)")
			case message.ErrorMessage != "":
				errMsg := ai.JSSlice(normalize(tui.SanitizeUntrustedText(message.ErrorMessage)), 0, 80)
				result = theme.Fg("success", "assistant: ") + theme.Fg("error", errMsg)
			default:
				result = theme.Fg("success", "assistant: ") + theme.Fg("muted", "(no content)")
			}
		case "toolResult":
			call, ok := t.toolCallMap[message.ToolCallID]
			if ok {
				result = theme.Fg("muted", t.formatToolCall(call.Name,
					t.decodedToolCallArguments(message.ToolCallID, call),
					t.decodedToolCallArgumentsText(message.ToolCallID, call)))
			} else {
				name := "tool"
				if message.ToolName != nil {
					name = *message.ToolName
				}
				result = theme.Fg("muted", "["+tui.SanitizeUntrustedText(name)+"]")
			}
		case "bashExecution":
			result = theme.Fg("dim", "[bash]: "+normalize(message.Command))
		default:
			result = theme.Fg("dim", "["+tui.SanitizeUntrustedText(message.Role)+"]")
		}
	case "custom_message":
		result = theme.Fg("customMessageLabel", "["+tui.SanitizeUntrustedText(entry.CustomType)+"]: ") + normalize(t.entryContent(entry.ID, entry.Content))
	case "compaction":
		tokens := entry.TokensBefore / 1000
		remainder := entry.TokensBefore % 1000
		if remainder >= 500 {
			tokens++
		} else if remainder < -500 {
			tokens--
		}
		result = theme.Fg("borderAccent", "[compaction: "+strconv.Itoa(int(tokens))+"k tokens]")
	case "branch_summary":
		result = theme.Fg("warning", "[branch summary]: ") + normalize(entry.Summary)
	case "model_change":
		result = theme.Fg("dim", "[model: "+tui.SanitizeUntrustedText(entry.ModelID)+"]")
	case "thinking_level_change":
		result = theme.Fg("dim", "[thinking: "+tui.SanitizeUntrustedText(entry.ThinkingLevel)+"]")
	case "custom":
		result = theme.Fg("dim", "[custom: "+tui.SanitizeUntrustedText(entry.CustomType)+"]")
	case "context_edit":
		result = theme.Fg("dim", "[context "+tui.SanitizeUntrustedText(contextEditAction(entry))+": "+tui.SanitizeUntrustedText(entry.TargetID)+"]")
	case "label":
		label := "(cleared)"
		if entry.Label != nil {
			label = *entry.Label
		}
		result = theme.Fg("dim", "[label: "+tui.SanitizeUntrustedText(label)+"]")
	case "session_info":
		if entry.Name != nil && *entry.Name != "" {
			result = theme.Fg("dim", "[title: ") + theme.Fg("dim", tui.SanitizeUntrustedText(*entry.Name)) + theme.Fg("dim", "]")
		} else {
			result = theme.Fg("dim", "[title: ") + theme.Italic(theme.Fg("dim", "empty")) + theme.Fg("dim", "]")
		}
	}

	if isSelected {
		return theme.Bold(result)
	}
	return result
}

func (t *TreeList) formatLabelTimestamp(timestamp string) string {
	date, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		date, err = time.Parse(time.RFC3339, timestamp)
		if err != nil {
			return ""
		}
	}
	date = date.Local()
	now := t.now()
	timeText := pad2(date.Hour()) + ":" + pad2(date.Minute())
	if date.Year() == now.Year() && date.Month() == now.Month() && date.Day() == now.Day() {
		return timeText
	}
	month := int(date.Month())
	day := date.Day()
	if date.Year() == now.Year() {
		return strconv.Itoa(month) + "/" + strconv.Itoa(day) + " " + timeText
	}
	year := strconv.Itoa(date.Year())
	if len(year) > 2 {
		year = year[len(year)-2:]
	}
	return year + "/" + strconv.Itoa(month) + "/" + strconv.Itoa(day) + " " + timeText
}

func pad2(value int) string {
	if value < 10 {
		return "0" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}

func (t *TreeList) extractContent(content json.RawMessage) string {
	// Upstream slices by UTF-16 code units (String.slice).
	return ai.JSSlice(t.extractFullContent(content), 0, 200)
}

// entryPreview is extractContent for a known entry, decoded once: a row renders
// the same 200-character preview on every frame, and decoding the whole message
// per frame cost 16 MB and 21 ms for 20 rows of 400 KB.
func (t *TreeList) entryPreview(entryID string, content json.RawMessage) string {
	if entryID == "" {
		return t.extractContent(content)
	}
	if preview, ok := t.contentPreviews[entryID]; ok {
		return preview
	}
	preview := t.extractContent(content)
	if t.contentPreviews == nil {
		t.contentPreviews = map[string]string{}
	}
	t.contentPreviews[entryID] = preview
	return preview
}

// entryContent is extractFullContent for a known entry, decoded once.
func (t *TreeList) entryContent(entryID string, content json.RawMessage) string {
	if entryID == "" {
		return t.extractFullContent(content)
	}
	if text, ok := t.contentTexts[entryID]; ok {
		return text
	}
	text := t.extractFullContent(content)
	if t.contentTexts == nil {
		t.contentTexts = map[string]string{}
	}
	t.contentTexts[entryID] = text
	return text
}

func (t *TreeList) extractFullContent(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(content, &text); err == nil {
		return text
	}
	var builder strings.Builder
	for _, block := range parseContentBlocks(content) {
		if block.Type == "text" {
			builder.WriteString(block.Text)
		}
	}
	return builder.String()
}

func (t *TreeList) getEntryCopyText(node *coding.SessionTreeNode) (string, bool) {
	entry := node.Entry
	var text string
	switch entry.Type {
	case "message":
		message := decodeTreeMessage(entry.Message)
		if message.Role == "bashExecution" {
			text = message.Command
		} else if len(message.Content) > 0 {
			text = t.entryContent(entry.ID, message.Content)
			if text == "" && message.Role == "assistant" {
				text = message.ErrorMessage
			}
		}
	case "custom_message":
		text = t.entryContent(entry.ID, entry.Content)
	case "compaction":
		text = entry.Summary
	case "branch_summary":
		text = entry.Summary
	}
	if ai.JSTrim(text) == "" {
		return text, false
	}
	return text, true
}

// hasTextContent reports whether the content carries non-blank text. A string
// content is checked directly; blocks come from the caller's single decode.
func hasTextContent(content json.RawMessage, blocks []treeContentBlock) bool {
	trimmed := bytes.TrimSpace(content)
	if len(trimmed) == 0 {
		return false
	}
	if trimmed[0] == '"' {
		var text string
		return json.Unmarshal(trimmed, &text) == nil && ai.JSTrim(text) != ""
	}
	for _, block := range blocks {
		if block.Type == "text" && ai.JSTrim(block.Text) != "" {
			return true
		}
	}
	return false
}

func decodeTreeMessage(raw json.RawMessage) treeMessage {
	message := treeMessage{}
	if len(raw) == 0 {
		return message
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return message
	}
	stringMember := func(key string) string {
		value, ok := fields[key]
		if !ok {
			return ""
		}
		var text string
		if json.Unmarshal(value, &text) != nil {
			return ""
		}
		return text
	}
	message.Role = stringMember("role")
	message.StopReason = stringMember("stopReason")
	message.ErrorMessage = stringMember("errorMessage")
	message.ToolCallID = stringMember("toolCallId")
	message.Command = stringMember("command")
	if value, ok := fields["toolName"]; ok && !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		var name string
		if json.Unmarshal(value, &name) == nil {
			message.ToolName = &name
		}
	}
	if value, ok := fields["content"]; ok {
		message.Content = append(json.RawMessage(nil), value...)
	}
	return message
}

// parseContentBlocks decodes a message's content blocks once. The reference
// walks the array value by value and ignores anything that is not an object, so
// one stray element does not discard the sibling text and toolCall blocks.
func parseContentBlocks(content json.RawMessage) []treeContentBlock {
	if len(content) == 0 {
		return nil
	}
	var rawBlocks []json.RawMessage
	if err := json.Unmarshal(content, &rawBlocks); err != nil {
		return nil
	}
	blocks := make([]treeContentBlock, 0, len(rawBlocks))
	for _, rawBlock := range rawBlocks {
		trimmed := bytes.TrimSpace(rawBlock)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &fields); err != nil || fields == nil {
			continue
		}
		stringMember := func(key string) string {
			value, ok := fields[key]
			if !ok {
				return ""
			}
			var text string
			if json.Unmarshal(value, &text) != nil {
				return ""
			}
			return text
		}
		block := treeContentBlock{
			Type: stringMember("type"),
			Text: stringMember("text"),
			ID:   stringMember("id"),
			Name: stringMember("name"),
		}
		if value, ok := fields["arguments"]; ok {
			block.Arguments = append(json.RawMessage(nil), value...)
		}
		blocks = append(blocks, block)
	}
	return blocks
}

func treeShortenPath(path string) string {
	home := os.Getenv("HOME")
	if home == "" {
		home = os.Getenv("USERPROFILE")
	}
	return coding.ShortenHomePath(path, home)
}

func (t *TreeList) formatToolCall(name string, args map[string]any, argsText string) string {
	// The row is display text built from model-supplied arguments, so it can
	// never carry their control sequences (D342).
	return tui.SanitizeUntrustedText(t.formatToolCallText(name, args, argsText))
}

// jsOr renders `first || second` for two decoded JSON values: the first when it
// is truthy, otherwise the second, both through String(). The reference builds
// tool arguments with `String(args.path || args.file_path || "")`, so an array,
// a number or an object reaches the row as JavaScript coerces it rather than as
// an empty field (D618).
func jsOr(first any, second any) string {
	if jsTruthy(first) {
		return ai.JSValueToString(first)
	}
	if jsTruthy(second) {
		return ai.JSValueToString(second)
	}
	return ""
}

// formatToolCallText builds the unprefixed row; formatToolCall sanitizes it.
// argsText is JSON.stringify(args) with the model's key order, empty when the
// call's arguments did not parse.
func (t *TreeList) formatToolCallText(name string, args map[string]any, argsText string) string {
	argString := func(key string) string {
		// `String(args.key || "")`.
		return jsOr(args[key], nil)
	}
	pathArg := func() string {
		return jsOr(args["path"], args["file_path"])
	}

	switch name {
	case "read":
		path := treeShortenPath(pathArg())
		return "[read: " + path + formatReadLineRange(args["offset"], args["limit"]) + "]"
	case "write":
		return "[write: " + treeShortenPath(pathArg()) + "]"
	case "edit":
		return "[edit: " + treeShortenPath(pathArg()) + "]"
	case "bash":
		rawCmd := argString("command")
		cmd := ai.JSTrim(strings.NewReplacer("\n", " ", "\t", " ").Replace(rawCmd))
		// Upstream slices by UTF-16 code units (String.slice), not bytes.
		cmd = ai.JSSlice(cmd, 0, 50)
		suffix := ""
		if ai.JSLength(rawCmd) > 50 {
			suffix = "..."
		}
		return "[bash: " + cmd + suffix + "]"
	case "grep":
		path := jsOr(args["path"], ".")
		return "[grep: /" + argString("pattern") + "/ in " + treeShortenPath(path) + "]"
	case "find":
		path := jsOr(args["path"], ".")
		return "[find: " + argString("pattern") + " in " + treeShortenPath(path) + "]"
	case "ls":
		path := jsOr(args["path"], ".")
		return "[ls: " + treeShortenPath(path) + "]"
	default:
		argsStr := argsText
		if argsStr == "" {
			encoded, _ := ai.MarshalJSON(args)
			argsStr = string(encoded)
		}
		suffix := ""
		if ai.JSLength(argsStr) > 40 {
			argsStr = ai.JSSlice(argsStr, 0, 40)
			suffix = "..."
		}
		return "[" + name + ": " + argsStr + suffix + "]"
	}
}

// HandleInput processes the tree input.
func (t *TreeList) HandleInput(keyData string) {
	kb := tui.GetKeybindings()
	switch {
	case kb.Matches(keyData, "tui.select.up"):
		if t.selectedIndex == 0 {
			t.selectedIndex = len(t.filteredNodes) - 1
		} else {
			t.selectedIndex--
		}
	case kb.Matches(keyData, "tui.select.down"):
		if t.selectedIndex == len(t.filteredNodes)-1 {
			t.selectedIndex = 0
		} else {
			t.selectedIndex++
		}
	case kb.Matches(keyData, "app.tree.foldOrUp"):
		current := t.selectedNode()
		if current != nil && t.isFoldable(current.Node.Entry.ID) && !t.foldedNodes[current.Node.Entry.ID] {
			t.foldedNodes[current.Node.Entry.ID] = true
			t.ApplyFilter()
		} else {
			t.selectedIndex = t.findBranchSegmentStart("up")
		}
	case kb.Matches(keyData, "app.tree.unfoldOrDown"):
		current := t.selectedNode()
		if current != nil && t.foldedNodes[current.Node.Entry.ID] {
			delete(t.foldedNodes, current.Node.Entry.ID)
			t.ApplyFilter()
		} else {
			t.selectedIndex = t.findBranchSegmentStart("down")
		}
	case kb.Matches(keyData, "tui.editor.cursorLeft") || kb.Matches(keyData, "tui.select.pageUp"):
		t.selectedIndex = max(0, t.selectedIndex-t.maxVisibleLines)
	case kb.Matches(keyData, "tui.editor.cursorRight") || kb.Matches(keyData, "tui.select.pageDown"):
		t.selectedIndex = min(len(t.filteredNodes)-1, t.selectedIndex+t.maxVisibleLines)
	case kb.Matches(keyData, "tui.select.confirm"):
		if node := t.selectedNode(); node != nil && t.OnSelect != nil {
			t.OnSelect(node.Node.Entry.ID)
		}
	case kb.Matches(keyData, "app.message.copy"):
		t.CopySelected()
	case kb.Matches(keyData, "tui.select.cancel"):
		if t.searchQuery != "" {
			t.searchQuery = ""
			t.foldedNodes = map[string]bool{}
			t.ApplyFilter()
		} else if t.OnCancel != nil {
			t.OnCancel()
		}
	case kb.Matches(keyData, "app.tree.filter.default"):
		t.filterMode = FilterDefault
		t.foldedNodes = map[string]bool{}
		t.ApplyFilter()
	case kb.Matches(keyData, "app.tree.filter.noTools"):
		t.filterMode = toggleFilterMode(t.filterMode, FilterNoTools)
		t.foldedNodes = map[string]bool{}
		t.ApplyFilter()
	case kb.Matches(keyData, "app.tree.filter.userOnly"):
		t.filterMode = toggleFilterMode(t.filterMode, FilterUserOnly)
		t.foldedNodes = map[string]bool{}
		t.ApplyFilter()
	case kb.Matches(keyData, "app.tree.filter.labeledOnly"):
		t.filterMode = toggleFilterMode(t.filterMode, FilterLabeledOnly)
		t.foldedNodes = map[string]bool{}
		t.ApplyFilter()
	case kb.Matches(keyData, "app.tree.filter.all"):
		t.filterMode = toggleFilterMode(t.filterMode, FilterAll)
		t.foldedNodes = map[string]bool{}
		t.ApplyFilter()
	case kb.Matches(keyData, "app.tree.filter.cycleBackward"):
		index := indexOfFilterMode(t.filterMode)
		t.filterMode = TreeFilterModes[(index-1+len(TreeFilterModes))%len(TreeFilterModes)]
		t.foldedNodes = map[string]bool{}
		t.ApplyFilter()
	case kb.Matches(keyData, "app.tree.filter.cycleForward"):
		index := indexOfFilterMode(t.filterMode)
		t.filterMode = TreeFilterModes[(index+1)%len(TreeFilterModes)]
		t.foldedNodes = map[string]bool{}
		t.ApplyFilter()
	case kb.Matches(keyData, "tui.editor.deleteCharBackward"):
		if len(t.searchQuery) > 0 {
			runes := []rune(t.searchQuery)
			t.searchQuery = string(runes[:len(runes)-1])
			t.foldedNodes = map[string]bool{}
			t.ApplyFilter()
		}
	case kb.Matches(keyData, "app.tree.editLabel"):
		if node := t.selectedNode(); node != nil && t.OnLabelEdit != nil {
			t.OnLabelEdit(node.Node.Entry.ID, node.Node.Label, node.Node.HasLabel)
		}
	case kb.Matches(keyData, "app.tree.toggleLabelTimestamp"):
		t.showLabelTimestamps = !t.showLabelTimestamps
	default:
		// Kitty CSI-u and xterm modifyOtherKeys sequences encode a printable
		// character behind an escape prefix, so appending the bytes matched
		// nothing. Decode first, then apply the control-character filter to the
		// decoded text (pi v1.8.0 84eddd7bb, tree-selector.ts).
		if printable, ok := tui.DecodePrintableKey(keyData); ok {
			t.searchQuery += printable
			t.foldedNodes = map[string]bool{}
			t.ApplyFilter()
			return
		}
		hasControlChars := false
		for _, ch := range keyData {
			code := int(ch)
			if code < 32 || code == 0x7f || (code >= 0x80 && code <= 0x9f) {
				hasControlChars = true
				break
			}
		}
		if !hasControlChars && len(keyData) > 0 {
			t.searchQuery += keyData
			t.foldedNodes = map[string]bool{}
			t.ApplyFilter()
		}
	}
}

func toggleFilterMode(current FilterMode, mode FilterMode) FilterMode {
	if current == mode {
		return FilterDefault
	}
	return mode
}

func indexOfFilterMode(mode FilterMode) int {
	for index, candidate := range TreeFilterModes {
		if candidate == mode {
			return index
		}
	}
	return 0
}

func (t *TreeList) isFoldable(entryID string) bool {
	children := t.visibleChildrenMap[visibleChildrenKey{EntryID: entryID}]
	if len(children) == 0 {
		return false
	}
	parentID := t.visibleParentMap[entryID]
	if parentID == nil {
		return true
	}
	siblings := t.visibleChildrenMap[visibleChildrenKey{EntryID: *parentID}]
	return len(siblings) > 1
}

func (t *TreeList) findBranchSegmentStart(direction string) int {
	current := t.selectedNode()
	if current == nil {
		return t.selectedIndex
	}
	selectedID := current.Node.Entry.ID
	indexByEntryID := map[string]int{}
	for index, node := range t.filteredNodes {
		indexByEntryID[node.Node.Entry.ID] = index
	}
	currentID := selectedID
	if direction == "down" {
		for {
			children := t.visibleChildrenMap[visibleChildrenKey{EntryID: currentID}]
			if len(children) == 0 {
				return indexByEntryID[currentID]
			}
			if len(children) > 1 {
				return indexByEntryID[children[0]]
			}
			currentID = children[0]
		}
	}
	for {
		parentID := t.visibleParentMap[currentID]
		if parentID == nil {
			return indexByEntryID[currentID]
		}
		children := t.visibleChildrenMap[visibleChildrenKey{EntryID: *parentID}]
		if len(children) > 1 {
			segmentStart := indexByEntryID[currentID]
			if segmentStart < t.selectedIndex {
				return segmentStart
			}
		}
		currentID = *parentID
	}
}

// SearchLine renders the current search query. It is focusable so the terminal
// cursor sits in the search field while the tree selector owns focus
// (pi v1.5.2 b4afdddf components/tree-selector.ts).
type SearchLine struct {
	treeList *TreeList
	focused  bool
}

// NewSearchLine creates the search line.
func NewSearchLine(treeList *TreeList) *SearchLine { return &SearchLine{treeList: treeList} }

// Invalidate is a no-op.
func (s *SearchLine) Invalidate() {}

// SetFocused records the focus state.
func (s *SearchLine) SetFocused(focused bool) { s.focused = focused }

// Focused reports the focus state.
func (s *SearchLine) Focused() bool { return s.focused }

// Render renders the search line.
func (s *SearchLine) Render(width int) []string {
	if width <= 0 {
		return []string{""}
	}
	theme := ActiveTheme()
	query := s.treeList.GetSearchQuery()
	// The reference keeps the space after the label so the empty line has the
	// width of the typed form (pi v1.5.2 tree-selector.ts).
	line := "  " + theme.Fg("muted", "Type to search:") + " "
	if query != "" {
		line = "  " + theme.Fg("muted", "Type to search:") + " " + theme.Fg("accent", query)
	}
	if !s.focused {
		return []string{tui.TruncateToWidth(line, width, "", false)}
	}
	content := tui.TruncateToWidth(line, max(0, width-1), "", false)
	return []string{content + tui.CursorMarker + "\x1b[7m \x1b[27m"}
}

// HandleInput is a no-op.
func (s *SearchLine) HandleInput(string) {}

type treeHelpItem struct {
	Keys       []tui.Keybinding
	Label      string
	LabelFirst bool
}

var treeHelpItems = []treeHelpItem{
	{Keys: []tui.Keybinding{"tui.select.up", "tui.select.down"}, Label: "move"},
	{Keys: []tui.Keybinding{"tui.editor.cursorLeft", "tui.editor.cursorRight"}, Label: "page"},
	{Keys: []tui.Keybinding{"app.tree.foldOrUp", "app.tree.unfoldOrDown"}, Label: "branch"},
	{Keys: []tui.Keybinding{"app.message.copy"}, Label: "copy"},
	{Keys: []tui.Keybinding{"app.tree.editLabel"}, Label: "label"},
	{Keys: []tui.Keybinding{"app.tree.toggleLabelTimestamp"}, Label: "label time"},
	{
		Keys: []tui.Keybinding{
			"app.tree.filter.default", "app.tree.filter.noTools", "app.tree.filter.userOnly",
			"app.tree.filter.labeledOnly", "app.tree.filter.all",
		},
		Label: "filters", LabelFirst: true,
	},
	{Keys: []tui.Keybinding{"app.tree.filter.cycleForward", "app.tree.filter.cycleBackward"}, Label: "cycle", LabelFirst: true},
}

// TreeHelp renders the keybinding help.
type TreeHelp struct{}

// Invalidate is a no-op.
func (h *TreeHelp) Invalidate() {}

// Render renders the help rows.
func (h *TreeHelp) Render(width int) []string {
	theme := ActiveTheme()
	items := make([]string, 0, len(treeHelpItems))
	for _, item := range treeHelpItems {
		text := formatHelpKeys(item.Keys)
		if text == "" {
			items = append(items, item.Label)
			continue
		}
		if item.LabelFirst {
			items = append(items, item.Label+" "+text)
		} else {
			items = append(items, text+" "+item.Label)
		}
	}

	availableWidth := max(1, width)
	const indent = "  "
	const separator = " · "
	var lines []string
	currentLine := ""

	for _, item := range items {
		var candidate string
		if currentLine != "" {
			candidate = currentLine + separator + item
		} else if tui.VisibleWidth(indent+item) <= availableWidth {
			candidate = indent + item
		} else {
			candidate = item
		}
		if currentLine == "" || tui.VisibleWidth(candidate) <= availableWidth {
			currentLine = candidate
			continue
		}
		lines = append(lines, tui.WrapTextWithAnsi(strings.TrimRight(currentLine, " "), availableWidth)...)
		if tui.VisibleWidth(indent+item) <= availableWidth {
			currentLine = indent + item
		} else {
			currentLine = item
		}
	}
	if currentLine != "" {
		lines = append(lines, tui.WrapTextWithAnsi(strings.TrimRight(currentLine, " "), availableWidth)...)
	}

	result := make([]string, 0, len(lines))
	for _, line := range lines {
		result = append(result, theme.Fg("muted", line))
	}
	return result
}

func formatHelpKeys(keybindings []tui.Keybinding) string {
	var keys []string
	for _, keybinding := range keybindings {
		all := tui.GetKeybindings().GetKeys(keybinding)
		if len(all) > 0 {
			keys = append(keys, all[0])
		}
	}
	if len(keys) == 0 {
		return ""
	}
	text := FormatKeyText(compactRawKeys(keys), KeyTextFormatOptions{})
	return replaceWholeWords(text)
}

// replaceWholeWords applies the upstream word-boundary replacements.
func replaceWholeWords(text string) string {
	var builder strings.Builder
	for index := 0; index < len(text); {
		matched := false
		for _, pair := range []struct{ from, to string }{
			{"pageUp", "pgup"}, {"pageDown", "pgdn"},
			{"up", "↑"}, {"down", "↓"}, {"left", "←"}, {"right", "→"},
		} {
			if !strings.HasPrefix(text[index:], pair.from) {
				continue
			}
			before := byte(' ')
			if index > 0 {
				before = text[index-1]
			}
			after := byte(' ')
			if index+len(pair.from) < len(text) {
				after = text[index+len(pair.from)]
			}
			if !isWordByte(before) && !isWordByte(after) {
				builder.WriteString(pair.to)
				index += len(pair.from)
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		builder.WriteByte(text[index])
		index++
	}
	return builder.String()
}

func isWordByte(value byte) bool {
	return value == '_' || (value >= '0' && value <= '9') || (value >= 'a' && value <= 'z') || (value >= 'A' && value <= 'Z')
}

func compactRawKeys(keys []string) string {
	if len(keys) == 1 {
		return keys[0]
	}
	type part struct{ prefix, suffix string }
	parts := make([]part, 0, len(keys))
	for _, key := range keys {
		index := strings.LastIndex(key, "+")
		if index == -1 {
			parts = append(parts, part{suffix: key})
		} else {
			parts = append(parts, part{prefix: key[:index+1], suffix: key[index+1:]})
		}
	}
	prefix := parts[0].prefix
	if prefix != "" {
		same := true
		for _, entry := range parts {
			if entry.prefix != prefix {
				same = false
				break
			}
		}
		if same {
			suffixes := make([]string, 0, len(parts))
			for _, entry := range parts {
				suffixes = append(suffixes, entry.suffix)
			}
			return prefix + strings.Join(suffixes, "/")
		}
	}
	return strings.Join(keys, "/")
}

// LabelInput edits an entry label.
type LabelInput struct {
	input   *tui.Input
	entryID string

	OnSubmit func(entryID string, label *string)
	OnCancel func()

	focused bool
}

// NewLabelInput creates the label input.
func NewLabelInput(entryID string, currentLabel string, hasLabel bool) *LabelInput {
	component := &LabelInput{input: tui.NewInput(tui.InputOptions{}), entryID: entryID}
	if hasLabel {
		// D342: Input renders its value verbatim, so the session's label is
		// stripped of terminal controls before it reaches the editable field.
		component.input.SetValue(tui.SanitizeUntrustedText(currentLabel))
	}
	return component
}

// SetFocused focuses the input.
func (l *LabelInput) SetFocused(focused bool) {
	l.focused = focused
	l.input.SetFocused(focused)
}

// Focused reports the focus state.
func (l *LabelInput) Focused() bool { return l.focused }

// Invalidate is a no-op.
func (l *LabelInput) Invalidate() {}

// Render renders the label input.
func (l *LabelInput) Render(width int) []string {
	theme := ActiveTheme()
	const indent = "  "
	availableWidth := width - len(indent)
	var lines []string
	lines = append(lines, tui.TruncateToWidth(indent+theme.Fg("muted", "Label (empty to remove):"), width, "", false))
	for _, line := range l.input.Render(availableWidth) {
		lines = append(lines, tui.TruncateToWidth(indent+line, width, "", false))
	}
	lines = append(lines, tui.TruncateToWidth(
		indent+KeyHint("tui.select.confirm", "save")+"  "+KeyHint("tui.select.cancel", "cancel"), width, "", false))
	return lines
}

// HandleInput processes the label input.
func (l *LabelInput) HandleInput(keyData string) {
	kb := tui.GetKeybindings()
	switch {
	case kb.Matches(keyData, "tui.select.confirm"):
		value := ai.JSTrim(l.input.Value())
		if l.OnSubmit != nil {
			if value == "" {
				l.OnSubmit(l.entryID, nil)
			} else {
				l.OnSubmit(l.entryID, &value)
			}
		}
	case kb.Matches(keyData, "tui.select.cancel"):
		if l.OnCancel != nil {
			l.OnCancel()
		}
	default:
		l.input.HandleInput(keyData)
	}
}

// TreeSelectorComponent renders the session tree selector.
type TreeSelectorComponent struct {
	*tui.Container

	treeList            *TreeList
	searchLine          *SearchLine
	labelInput          *LabelInput
	labelInputContainer *tui.Container
	treeContainer       *tui.Container
	onLabelChange       func(entryID string, label *string)

	OnCopy func(text string, hasText bool)

	focused bool

	scheduleTimer func(ms int, fn func())
}

// TreeSelectorOptions configure the selector.
type TreeSelectorOptions struct {
	OnLabelChange func(entryID string, label *string)
	// InitialSelectedID preselects an entry.
	InitialSelectedID *string
	// InitialFilterMode starts with a filter applied.
	InitialFilterMode FilterMode
	// ScheduleTimer overrides the empty-tree auto-cancel timer (test seam).
	ScheduleTimer func(ms int, fn func())
	// Now overrides the clock (test seam).
	Now func() time.Time
}

// NewTreeSelectorComponent creates the selector.
func NewTreeSelectorComponent(tree []*coding.SessionTreeNode, currentLeafID *string, terminalHeight int, onSelect func(entryID string), onCancel func(), options TreeSelectorOptions) *TreeSelectorComponent {
	maxVisibleLines := max(5, terminalHeight/2)
	list := NewTreeList(tree, currentLeafID, maxVisibleLines, options.InitialSelectedID, options.InitialFilterMode)
	return NewTreeSelectorComponentWithList(list, len(tree) == 0, onSelect, onCancel, options)
}

// NewTreeSelectorComponentWithList builds the selector around a tree list the
// caller already built, so the decode-heavy part can run off the owner loop.
// empty reports that the session has no entries, which arms the auto-cancel.
func NewTreeSelectorComponentWithList(list *TreeList, empty bool, onSelect func(entryID string), onCancel func(), options TreeSelectorOptions) *TreeSelectorComponent {
	component := &TreeSelectorComponent{
		Container:     &tui.Container{},
		onLabelChange: options.OnLabelChange,
		scheduleTimer: func(ms int, fn func()) { time.AfterFunc(time.Duration(ms)*time.Millisecond, fn) },
	}
	if options.ScheduleTimer != nil {
		component.scheduleTimer = options.ScheduleTimer
	}

	component.treeList = list
	if options.Now != nil {
		component.treeList.SetNow(options.Now)
	}
	component.treeList.OnSelect = onSelect
	component.treeList.OnCancel = onCancel
	component.treeList.OnCopy = func(text string, hasText bool) {
		if component.OnCopy != nil {
			component.OnCopy(text, hasText)
		}
	}
	component.treeList.OnLabelEdit = func(entryID string, currentLabel string, hasLabel bool) {
		component.showLabelInput(entryID, currentLabel, hasLabel)
	}

	component.treeContainer = &tui.Container{}
	component.treeContainer.AddChild(component.treeList)
	component.labelInputContainer = &tui.Container{}

	theme := ActiveTheme()
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(NewDynamicBorder(nil))
	component.AddChild(tui.NewText(theme.Bold("  Session Tree"), 1, 0, nil))
	component.AddChild(&TreeHelp{})
	component.searchLine = NewSearchLine(component.treeList)
	component.AddChild(component.searchLine)
	component.AddChild(NewDynamicBorder(nil))
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(component.treeContainer)
	component.AddChild(component.labelInputContainer)
	component.AddChild(tui.NewSpacer(1))
	component.AddChild(NewDynamicBorder(nil))

	if empty {
		component.scheduleTimer(100, func() {
			if onCancel != nil {
				onCancel()
			}
		})
	}
	return component
}

func (c *TreeSelectorComponent) showLabelInput(entryID string, currentLabel string, hasLabel bool) {
	c.labelInput = NewLabelInput(entryID, currentLabel, hasLabel)
	c.labelInput.OnSubmit = func(id string, label *string) {
		c.treeList.UpdateNodeLabel(id, label, "")
		if c.onLabelChange != nil {
			c.onLabelChange(id, label)
		}
		c.hideLabelInput()
	}
	c.labelInput.OnCancel = func() { c.hideLabelInput() }
	c.labelInput.SetFocused(c.focused)
	if c.searchLine != nil {
		c.searchLine.SetFocused(false)
	}

	c.treeContainer.Clear()
	c.labelInputContainer.Clear()
	c.labelInputContainer.AddChild(c.labelInput)
}

func (c *TreeSelectorComponent) hideLabelInput() {
	c.labelInput = nil
	if c.searchLine != nil {
		c.searchLine.SetFocused(c.focused)
	}
	c.labelInputContainer.Clear()
	c.treeContainer.Clear()
	c.treeContainer.AddChild(c.treeList)
}

// CapturesViewportInput reports that an open tree owns page keys, so fullscreen
// PageUp/PageDown move its selection instead of scrolling the transcript
// (pi v1.5.0 tree-selector.ts). The label input takes the keys itself.
func (c *TreeSelectorComponent) CapturesViewportInput() bool { return c.labelInput == nil }

// HandleInput processes the selector input.
func (c *TreeSelectorComponent) HandleInput(keyData string) {
	if c.labelInput != nil {
		c.labelInput.HandleInput(keyData)
		return
	}
	c.treeList.HandleInput(keyData)
}

// SetFocused focuses the selector.
func (c *TreeSelectorComponent) SetFocused(focused bool) {
	c.focused = focused
	if c.searchLine != nil {
		c.searchLine.SetFocused(focused && c.labelInput == nil)
	}
	if c.labelInput != nil {
		c.labelInput.SetFocused(focused)
	}
}

// Focused reports the focus state.
func (c *TreeSelectorComponent) Focused() bool { return c.focused }

// GetTreeList returns the tree list.
func (c *TreeSelectorComponent) GetTreeList() *TreeList { return c.treeList }
