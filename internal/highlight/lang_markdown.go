package highlight

func init() { RegisterLanguage("markdown", Markdown()) }

// markdownFenceEnd ports the whole-fence variant
// `(D{3,})[^D](.|\n)*?\1D*[ ]*` from languages/markdown.js: the closing
// run must be at least as long as the opening run. RE2 has no backreference,
// so the complete match is scanned by hand.
func markdownFenceEnd(d byte) func(string, int) (int, bool) {
	return func(s string, pos int) (int, bool) {
		if pos+3 > len(s) || s[pos] != d || s[pos+1] != d || s[pos+2] != d {
			return 0, false
		}
		n := 3
		for pos+n < len(s) && s[pos+n] == d {
			n++
		}
		if pos+n >= len(s) || s[pos+n] == d {
			return 0, false
		}
		for i := pos + n + 1; i < len(s); {
			if s[i] != d {
				i++
				continue
			}
			j := i
			for j < len(s) && s[j] == d {
				j++
			}
			if j-i >= n {
				for j < len(s) && s[j] == ' ' {
					j++
				}
				return j, true
			}
			i = j
		}
		return 0, false
	}
}

// Markdown returns the Markdown language definition (a port of
// languages/markdown.js).
func Markdown() *Language {
	const bt = "`"

	inlineHTML := Zero(Mode{Begin: `</?[A-Za-z_]`, End: `>`, SubLanguage: []string{"xml"}})
	horizontalRule := &Mode{Begin: `^[-\*]{3,}`, End: `$`}
	code := &Mode{
		ClassName: "code",
		Variants: []*Mode{
			{ClassName: "code", ManualFirst: bt, ManualBegin: markdownFenceEnd('`')},
			{ClassName: "code", ManualFirst: "~", ManualBegin: markdownFenceEnd('~')},
			{ClassName: "code", Begin: bt + bt + bt, End: bt + bt + bt + `+[ ]*$`},
			{ClassName: "code", Begin: `~~~`, End: `~~~+[ ]*$`},
			{ClassName: "code", Begin: bt + `.+?` + bt},
			{
				ClassName:    "code",
				Begin:        `^( {4}|\t)`,
				ReturnBegin:  true,
				HasRelevance: true,
				Relevance:    0,
				Contains:     []*Mode{{Begin: `^( {4}|\t)`, End: `(\n)$`}},
			},
		},
	}
	list := &Mode{
		ClassName:  "bullet",
		Begin:      `^[ \t]*([*+-]|(\d+\.))`,
		End:        `\s+`,
		ExcludeEnd: true,
	}
	list.beforeBegin = func(m *match, resp *Response) {
		next := m.index + len(m.lexeme)
		if next >= len(m.input) || !isJSWhitespaceAt(m.input, next) {
			resp.IgnoreMatch()
		}
	}
	linkReference := &Mode{
		Begin:       `^\[[^\n]+\]:`,
		ReturnBegin: true,
		Contains: []*Mode{
			{ClassName: "symbol", Begin: `\[`, End: `\]`, ExcludeBegin: true, ExcludeEnd: true},
			{ClassName: "link", Begin: `:\s*`, End: `$`, ExcludeBegin: true},
		},
	}
	const urlScheme = `[A-Za-z][A-Za-z0-9+.-]*`
	// The reference puts returnBegin/contains on the outer mode and only begin
	// on each variant; Variant clones the base so the variants inherit them.
	linkBase := &Mode{
		ReturnBegin: true,
		Contains: []*Mode{
			// The reference zeroes these three: a bare bracket pair must not
			// score the language as a link on its own.
			Zero(Mode{ClassName: "string", Begin: `\[`, End: `\]`, ExcludeBegin: true, ReturnEnd: true}),
			Zero(Mode{ClassName: "link", Begin: `\]\(`, End: `\)`, ExcludeBegin: true, ExcludeEnd: true}),
			Zero(Mode{ClassName: "symbol", Begin: `\]\[`, End: `\]`, ExcludeBegin: true, ExcludeEnd: true}),
		},
	}
	linkBase.Variants = []*Mode{
		Variant(linkBase, func(m *Mode) { m.Begin = `\[.+?\]\[.*?\]`; m.HasRelevance = true; m.Relevance = 0 }),
		Variant(linkBase, func(m *Mode) {
			m.Begin = `\[.+?\]\(((data|javascript|mailto):|(?:http|ftp)s?:\/\/).*?\)`
			m.HasRelevance = true
			m.Relevance = 2
		}),
		Variant(linkBase, func(m *Mode) {
			m.Begin = `\[.+?\]\(` + urlScheme + `:\/\/.*?\)`
			m.HasRelevance = true
			m.Relevance = 2
		}),
		Variant(linkBase, func(m *Mode) {
			m.Begin = `\[.+?\]\([./?&#].*?\)`
			m.HasRelevance = true
			m.Relevance = 1
		}),
		Variant(linkBase, func(m *Mode) { m.Begin = `\[.+?\]\(.*?\)`; m.HasRelevance = true; m.Relevance = 0 }),
	}
	link := linkBase
	bold := &Mode{
		ClassName: "strong",
		Variants: []*Mode{
			{ClassName: "strong", Begin: `_{2}`, End: `_{2}`},
			{ClassName: "strong", Begin: `\*{2}`, End: `\*{2}`},
		},
	}
	italic := &Mode{
		ClassName: "emphasis",
		Variants: []*Mode{
			{ClassName: "emphasis", Begin: `\*`, End: `\*`},
			{ClassName: "emphasis", Begin: `_`, End: `_`, HasRelevance: true, Relevance: 0},
		},
	}
	italicVariantGuard := func(m *match, resp *Response) {
		next := m.index + len(m.lexeme)
		if next < len(m.input) && m.input[next] == m.lexeme[0] {
			resp.IgnoreMatch()
		}
	}
	for _, v := range italic.Variants {
		v.beforeBegin = italicVariantGuard
	}
	containable := []*Mode{inlineHTML, link}
	bold.Contains = append([]*Mode{italic}, containable...)
	italic.Contains = append([]*Mode{bold}, containable...)
	containable = append(containable, bold, italic)

	// The reference's setext variant begins with the zero-width lookahead
	// `(?=^.+?\n[=-]{2,}$)`; RE2 has none, so match `^` and guard on the two
	// lines. A consuming begin with returnBegin instead would close the section
	// before the underline.
	setextGuard := mustCompileJS(`(?m)\A.+?\n[=-]{2,}$`)
	setext := &Mode{
		ClassName: "section",
		Begin:     `^`,
		Contains: []*Mode{
			{Begin: `^[=-]+$`},
			// `[^\n]` with returnBegin rather than the reference's zero-width `^`:
			// at end of input a sliced search makes a bare `^` match at the slice
			// boundary, and that zero-width rule then beats the section's own end
			// and the section never closes. Returning the begin leaves the line to
			// the inline rules, as the zero-width begin does.
			{Begin: `[^\n]`, ReturnBegin: true, End: `\n`, Contains: containable},
		},
	}
	setext.beforeBegin = func(m *match, resp *Response) {
		if !setextGuard.MatchStringWS(m.input[m.index:], m.jsLines) {
			resp.IgnoreMatch()
		}
	}
	header := &Mode{
		ClassName: "section",
		Variants: []*Mode{
			{ClassName: "section", Begin: `^#{1,6}`, End: `$`, Contains: containable},
			setext,
		},
	}
	blockquote := &Mode{ClassName: "quote", Begin: `^>\s+`, Contains: containable, End: `$`}

	return &Language{
		Name:    "Markdown",
		Aliases: []string{"md", "mkdown", "mkd"},
		Contains: []*Mode{
			header,
			inlineHTML,
			list,
			bold,
			italic,
			blockquote,
			code,
			horizontalRule,
			link,
			linkReference,
		},
	}
}
