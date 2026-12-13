package markdown

import (
	"slices"
	"strings"
)

// Document is an incrementally-updated markdown source. Update reuses the
// tokens of every block that appending cannot affect and re-lexes only the
// trailing run, which is what keeps a streaming transcript linear instead of
// re-lexing the whole message on every partial.
type Document struct {
	src    string
	blocks []*Block
	defs   []Definition
	// pending is one more than the index of the earliest block a pending
	// display-math rule can still absorb (pendingLatexOpen), or 0 for none. It
	// is kept so an update does not rescan every block for it; see FirstUnstable.
	pending int
}

// NewDocument creates an empty document.
func NewDocument() *Document { return &Document{} }

// Source returns the current source.
func (d *Document) Source() string { return d.src }

// Blocks returns the current top-level blocks, with inline content resolved.
func (d *Document) Blocks() []*Block { return d.blocks }

// Update advances the document to src, which must extend the current source (a
// non-extending source falls back to a full lex). It returns the current blocks.
func (d *Document) Update(src string) []*Block {
	if !strings.HasPrefix(src, d.src) || d.blocks == nil {
		d.src = src
		d.blocks, d.defs = LexDefinitions(src, 0, nil)
		d.pending = earliestPending(d.blocks, 0, src)
		return d.blocks
	}
	if src == d.src {
		return d.blocks
	}
	if len(d.blocks) == 0 {
		// The previous source lexed to nothing (it was empty or only blank
		// space), so there is no block to reuse or offset from. FirstUnstable
		// clamps to 0, which would index an empty slice.
		d.src = src
		d.blocks, d.defs = LexDefinitions(src, 0, nil)
		d.pending = earliestPending(d.blocks, 0, src)
		return d.blocks
	}
	start := firstUnstable(d.blocks, d.src, d.pending-1)
	offset := d.blocks[start].Start
	reused := append([]*Block(nil), d.blocks[:start]...)
	tail, defs := LexDefinitions(src, offset, DefinitionsBefore(d.defs, offset))
	if !SameDefinitions(defs, d.defs) {
		// The reused blocks resolved their reference links without the new
		// definitions.
		d.src = ""
		d.blocks = nil
		return d.Update(src)
	}
	d.src = src
	d.blocks = append(reused, tail...)
	// start is at or before the old earliest pending block, so the reused
	// prefix holds none and only the re-lexed tail can.
	d.pending = earliestPending(d.blocks, start, src)
	return d.blocks
}

// earliestPending returns one more than the index of the first block at or
// after from that pendingLatexOpen accepts, or 0 when there is none.
func earliestPending(blocks []*Block, from int, src string) int {
	for i := from; i < len(blocks); i++ {
		if pendingLatexOpen(blocks[i], src) {
			return i + 1
		}
	}
	return 0
}

// FirstUnstable returns the index of the first block an append to src can still
// change. Blocks before it are stable: as long as the source only grows they
// keep their kind, content and byte offsets, and the block just before them has
// a stable successor. src is the source the blocks were lexed from.
//
// It is the incremental contract shared by Document.Update and callers that
// re-lex only a tail (see LexFrom).
func FirstUnstable(blocks []*Block, src string) int {
	return firstUnstable(blocks, src, earliestPending(blocks, 0, src)-1)
}

// firstUnstable is FirstUnstable given the index of the earliest block a
// pending display-math rule can absorb, or -1 for none. That rule reaches the
// end of the source, so such a block can absorb or release everything after it
// however many stable blocks (a heading, html, code) separate it from the tail;
// Document tracks the index instead of rescanning every block per update.
func firstUnstable(blocks []*Block, src string, pendingAt int) int {
	start := len(blocks) - 1
	for start > 0 && (blockExtendable(blocks[start-1], src) || blockMidLine(blocks[start], src)) {
		start--
	}
	if pendingAt >= 0 && pendingAt < start {
		return pendingAt
	}
	return max(start, 0)
}

// LexFrom lexes src from byte offset from to its end, reporting absolute block
// offsets, and resolves the new tail's inline content. Blocks wholly before
// from are assumed unchanged, so a caller that knows from is stable (see
// FirstUnstable) can re-lex only the tail and keep the earlier blocks' keys and
// rendered lines. from at or below zero is a full Lex.
func LexFrom(src string, from int) []*Block {
	blocks, _ := LexDefinitions(src, from, nil)
	return blocks
}

// LexDefinitions is LexFrom for a source with link reference definitions:
// prior holds the definitions the blocks before from keep (a previous call's
// result whose Offset is below from), and the result holds them followed by
// the tail's. Marked resolves reference links once every block is lexed, so the
// tail's inline content sees every definition, and a definition in the tail can
// change how a block before from renders: a caller reusing those blocks'
// lines must compare the results (SameDefinitions).
func LexDefinitions(src string, from int, prior []Definition) ([]*Block, []Definition) {
	from = max(from, 0)
	blocks := (&blockLexer{src: src}).lexBlocks(from, len(src))
	defs := prior
	if mayHoldDefinition(src[from:]) {
		blocks, defs = collectDefinitions(blocks, slices.Clip(prior))
	}
	parseInlines(blocks, &inlineState{links: linksFor(defs)})
	return blocks, defs
}

// DefinitionsBefore returns the definitions held by blocks starting before
// offset.
func DefinitionsBefore(defs []Definition, offset int) []Definition {
	n := 0
	for n < len(defs) && defs[n].Offset < offset {
		n++
	}
	return defs[:n:n]
}

// SameDefinitions reports whether two definition lists resolve every label
// the same way.
func SameDefinitions(a, b []Definition) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Label != b[i].Label || a[i].Href != b[i].Href || a[i].Title != b[i].Title {
			return false
		}
	}
	return true
}

// blockMidLine reports a block whose raw ends without a newline: the next
// append can turn its last (whitespace-only) line into content.
func blockMidLine(b *Block, src string) bool {
	return b.End > 0 && b.End <= len(src) && src[b.End-1] != '\n'
}

// TrimPartialClosingFences mirrors markdown.ts's trimPartialClosingFences: it
// removes a streamed, still-incomplete closing fence line from the last code
// block so a partial message does not render a marker the user has not finished
// typing.
func TrimPartialClosingFences(blocks []*Block) {
	if len(blocks) == 0 {
		return
	}
	b := blocks[len(blocks)-1]
	switch b.Kind {
	case BlockList:
		if len(b.Blocks) > 0 {
			TrimPartialClosingFences(b.Blocks[len(b.Blocks)-1].Blocks)
		}
		return
	case BlockQuote:
		TrimPartialClosingFences(b.Blocks)
		return
	case BlockCode:
	default:
		return
	}

	marker, ok := fenceMarkerOf(b.Raw)
	if !ok {
		return
	}
	lines := strings.Split(b.Raw, "\n")
	lastLine := lines[len(lines)-1]
	if lastLine == "" || len(lastLine) >= len(marker) || lastLine != strings.Repeat(string(marker[0]), len(lastLine)) {
		return
	}
	// The reference slices with `text.slice(0, -lastLine.length)`, which clamps
	// to "" when the body is shorter; an unclamped slice panicked there.
	cut := max(len(b.Body)-len(lastLine), 0)
	b.Body = strings.TrimSuffix(b.Body[:cut], "\n")
}

// fenceMarkerOf returns the opening fence marker of a block's raw source. The
// reference reads it from the start of token.raw with /^(`{3,}|~{3,})/, so only
// the first line decides: the raw's later lines, including a streamed partial
// closing fence, are not the opening line's info string.
func fenceMarkerOf(raw string) (string, bool) {
	first, _, _ := strings.Cut(raw, "\n")
	// The reference matches at the start of the raw text, and marked's raw keeps
	// the opening line's indentation: an opening fence indented by up to three
	// spaces has no marker, so its partial closing line is left in the body.
	if first == "" || (first[0] != '`' && first[0] != '~') {
		return "", false
	}
	marker, _, ok := fenceStart(first)
	return marker, ok
}

// blockExtendable reports whether appending text after b can change b or merge
// it with the appended block.
func blockExtendable(b *Block, src string) bool {
	// The block ends mid-line, so the next append can extend that line.
	if blockMidLine(b, src) {
		return true
	}
	switch b.Kind {
	case BlockSpace, BlockList, BlockQuote, BlockLinkDef:
		return true
	case BlockCode:
		return codeBlockOpen(b.Raw)
	case BlockParagraph:
		return pendingLatexOpen(b, src) || paragraphLheadingOpen(b, src) || paragraphHasPendingLatexLine(b, src)
	}
	// A pending display-math opener reaches the end of the source
	// (markdown.ts tokenizeBlockLatex), so text appended after blank lines can
	// still turn this block into one.
	return pendingLatexOpen(b, src)
}

// paragraphLheadingOpen reports a paragraph an appended setext underline could
// still turn into a heading together with the lines after it. The reference
// tries lheading before its paragraph rule and accepts lines past an
// interrupting one (block_rest.go lheadingPast), so a paragraph an interrupting
// block already ended stays unstable while every line after it passes that
// lookahead: appending `=` or `-` then merges them into one heading
// (`a\n<!--\n=`, `x\n$$y$$\n-`). A blank line, a fence, a heading or any
// other line the lookahead rejects makes it stable again.
func paragraphLheadingOpen(b *Block, src string) bool {
	if b.Kind != BlockParagraph || b.End >= len(src) {
		return false
	}
	for at := b.End; at < len(src); {
		ln := nextLine(src, at)
		if !lheadingLookahead(ln.text) {
			return false
		}
		if _, ok := setextLevel(ln.text); ok {
			return false
		}
		at = ln.next
	}
	return true
}

// pendingLatexOpen reports a block the reference's pending display-math rule can
// still absorb: a paragraph or an already-pending latex block whose source
// starts with an unclosed `$$` or `\[` opener. That rule matches to the end of
// the source and then accepts the rest when it looks like math, so the block is
// never stable while the document can still grow.
func pendingLatexOpen(b *Block, src string) bool {
	if b.Kind != BlockParagraph && b.Kind != BlockLatex {
		return false
	}
	if b.Kind == BlockLatex && !b.Pending {
		return false
	}
	// A block that starts with an opener was not a closed block when it was
	// lexed (`$$$$` has an empty body, `$$x$$ y` closes mid-line), but a later
	// line can still supply a valid closer, so a closer inside the block does
	// not make it stable.
	opener, _ := latexOpenerAt(src, b.Start, min(b.End, len(src)))
	return opener != ""
}

// paragraphHasPendingLatexLine reports a paragraph with a line that opens a
// pending display-math block, or one directly after it. That block interrupts
// the paragraph only while the rule still accepts the source to its end, so an
// append can start or stop it looking like math and move the opener line out of
// the paragraph, or back into it.
func paragraphHasPendingLatexLine(b *Block, src string) bool {
	if b.Kind != BlockParagraph {
		return false
	}
	end := min(b.End, len(src))
	for at := b.Start; at <= end && at < len(src); {
		if pendingLatexOpener(src, at, len(src)) {
			return true
		}
		at = nextLine(src, at).next
	}
	return false
}

// pendingLatexOpener reports an unclosed `$$` or `\[` opener at the start of
// src[start:end], after at most three spaces.
func pendingLatexOpener(src string, start, end int) bool {
	opener, after := latexOpenerAt(src, start, end)
	return opener != "" && !strings.Contains(src[after:end], opener)
}

// latexOpenerAt returns the `$$` or `\[` opener at the start of src[start:end],
// after at most three spaces, and the offset just past it; the opener is ""
// when there is none.
func latexOpenerAt(src string, start, end int) (opener string, after int) {
	offset := start
	for spaces := 0; spaces < 3 && offset < end && src[offset] == ' '; spaces++ {
		offset++
	}
	if offset+1 >= end {
		return "", 0
	}
	switch {
	case src[offset] == '$' && src[offset+1] == '$':
		return "$$", offset + 2
	case src[offset] == '\\' && src[offset+1] == '[':
		return "\\[", offset + 2
	}
	return "", 0
}

// codeBlockOpen reports an indented or unclosed fenced code block (one a later
// append can still extend).
func codeBlockOpen(raw string) bool {
	marker, ok := fenceMarkerOf(raw)
	if !ok {
		return true // indented code
	}
	trimmed := strings.TrimRight(raw, "\n")
	last := trimmed
	if _, after, ok := strings.CutLast(trimmed, "\n"); ok {
		last = after
	}
	return !isFenceEnd(last, marker)
}
