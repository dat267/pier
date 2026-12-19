package highlight

import "unicode/utf8"

func init() { RegisterLanguage("php", PHP()) }

func phpVariableStartRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r >= 0x7f && r <= 0xff
}

func phpVariableContRune(r rune) bool {
	return phpVariableStartRune(r) || r >= '0' && r <= '9'
}

func phpVariableLookaheadOK(b byte) bool {
	return b != '$' && !(b >= 'A' && b <= 'Z') && !(b >= 'a' && b <= 'z') && !(b >= '0' && b <= '9')
}

// phpVariableBegin matches `\$+[a-zA-Z_\x7f-\xff][\w\x7f-\xff]*(?![A-Za-z0-9])(?![$])`,
// including the greedy run's backtracking before the negative lookaheads.
func phpVariableBegin(s string, pos int) (int, bool) {
	if pos >= len(s) || s[pos] != '$' {
		return 0, false
	}
	i := pos
	for i < len(s) && s[i] == '$' {
		i++
	}
	if i >= len(s) {
		return 0, false
	}
	r, width := utf8.DecodeRuneInString(s[i:])
	if !phpVariableStartRune(r) {
		return 0, false
	}
	i += width
	lastTrimEnd := -1
	for i < len(s) {
		r, width = utf8.DecodeRuneInString(s[i:])
		if !phpVariableContRune(r) {
			break
		}
		if r == '_' || r >= 0x7f && r <= 0xff {
			lastTrimEnd = i
		}
		i += width
	}
	if i >= len(s) || phpVariableLookaheadOK(s[i]) {
		return i, true
	}
	if lastTrimEnd >= 0 {
		return lastTrimEnd, true
	}
	return 0, false
}

// PHP returns the PHP language definition (a port of languages/php.js).
func PHP() *Language {
	// The reference's `\$+[a-zA-Z_\x7f-\xff][\w\x7f-\xff]*(?![A-Za-z0-9])(?![$])`
	// lookaheads require the greedy run to backtrack; a post-hoc guard
	// cannot express that, so scan the two branches by hand.
	variable := &Mode{ClassName: "variable", ManualBegin: phpVariableBegin, ManualFirst: "$"}

	preprocessor := &Mode{
		ClassName: "meta",
		Variants: []*Mode{
			{ClassName: "meta", Begin: `<\?php`, HasRelevance: true, Relevance: 10},
			{ClassName: "meta", Begin: `<\?[=]?`},
			{ClassName: "meta", Begin: `\?>`},
		},
	}
	subst := &Mode{
		ClassName: "subst",
		Variants: []*Mode{
			{ClassName: "subst", Begin: `\$\w+`},
			{ClassName: "subst", Begin: `\{\$`, End: `\}`},
		},
	}
	singleQuoted := Variant(AposStringMode, func(m *Mode) { m.Illegal = "" })
	doubleQuoted := Variant(QuoteStringMode, func(m *Mode) {
		m.Illegal = ""
		m.Contains = []*Mode{BackslashEscape, subst}
	})
	heredoc := EndSameAsBegin(&Mode{
		ClassName: "string",
		Begin:     `<<<[ \t]*(\w+)\n`,
		End:       `[ \t]*(\w+)\b`,
		Contains:  []*Mode{BackslashEscape, subst},
	})
	stringMode := &Mode{
		ClassName: "string",
		Contains:  []*Mode{BackslashEscape, preprocessor},
		Variants: []*Mode{
			Variant(singleQuoted, func(m *Mode) { m.Begin = `b'`; m.End = `'` }),
			Variant(doubleQuoted, func(m *Mode) { m.Begin = `b"`; m.End = `"` }),
			Variant(doubleQuoted, func(*Mode) {}),
			Variant(singleQuoted, func(*Mode) {}),
			heredoc,
		},
	}
	number := Zero(Mode{
		ClassName: "number",
		Variants: []*Mode{
			{ClassName: "number", Begin: `\b0b[01]+(?:_[01]+)*\b`},
			{ClassName: "number", Begin: `\b0o[0-7]+(?:_[0-7]+)*\b`},
			{ClassName: "number", Begin: `\b0x[\da-f]+(?:_[\da-f]+)*\b`},
			{ClassName: "number", Begin: `(?:\b\d+(?:_\d+)*(\.(?:\d+(?:_\d+)*))?|\B\.\d+)(?:e[+-]?\d+)?`},
		},
	})

	keywords := Keywords{
		"keyword": "__CLASS__ __DIR__ __FILE__ __FUNCTION__ __LINE__ __METHOD__ __NAMESPACE__ __TRAIT__ " +
			"die echo exit include include_once print require require_once " +
			"array abstract and as binary bool boolean break callable case catch class clone const continue declare " +
			"default do double else elseif empty enddeclare endfor endforeach endif endswitch endwhile enum eval extends " +
			"final finally float for foreach from global goto if implements instanceof insteadof int integer interface " +
			"isset iterable list match|0 mixed new object or private protected public real return string switch throw trait " +
			"try unset use var void while xor yield",
		"literal": "false null true",
		"built_in": "Error|0 " +
			"AppendIterator ArgumentCountError ArithmeticError ArrayIterator ArrayObject AssertionError BadFunctionCallException BadMethodCallException CachingIterator CallbackFilterIterator CompileError Countable DirectoryIterator DivisionByZeroError DomainException EmptyIterator ErrorException Exception FilesystemIterator FilterIterator GlobIterator InfiniteIterator InvalidArgumentException IteratorIterator LengthException LimitIterator LogicException MultipleIterator NoRewindIterator OutOfBoundsException OutOfRangeException OuterIterator OverflowException ParentIterator ParseError RangeException RecursiveArrayIterator RecursiveCachingIterator RecursiveCallbackFilterIterator RecursiveDirectoryIterator RecursiveFilterIterator RecursiveIterator RecursiveIteratorIterator RecursiveRegexIterator RecursiveTreeIterator RegexIterator RuntimeException SeekableIterator SplDoublyLinkedList SplFileInfo SplFileObject SplFixedArray SplHeap SplMaxHeap SplMinHeap SplObjectStorage SplObserver SplObserver SplPriorityQueue SplQueue SplStack SplSubject SplSubject SplTempFileObject TypeError UnderflowException UnexpectedValueException UnhandledMatchError " +
			"ArrayAccess Closure Generator Iterator IteratorAggregate Serializable Stringable Throwable Traversable WeakReference WeakMap " +
			"Directory __PHP_Incomplete_Class parent php_user_filter self static stdClass",
	}

	lineComment := commentMode(`//`, `$`)
	lineComment.Contains = []*Mode{preprocessor, PhrasalWordsMode, Zero(Mode{ClassName: "doctag", Begin: `(?:TODO|FIXME|NOTE|BUG|OPTIMIZE|HACK|XXX):`})}

	blockComment := commentMode(`/\*`, `\*/`)
	blockComment.Contains = append([]*Mode{{ClassName: "doctag", Begin: `@[A-Za-z]+`}}, PhrasalWordsMode, Zero(Mode{ClassName: "doctag", Begin: `(?:TODO|FIXME|NOTE|BUG|OPTIMIZE|HACK|XXX):`}))

	haltComment := &Mode{
		ClassName:      "comment",
		Begin:          `__halt_compiler.+?;`,
		EndsWithParent: true,
		Keywords:       Keywords{"keyword": "__halt_compiler"},
		Contains: []*Mode{
			PhrasalWordsMode,
			Zero(Mode{ClassName: "doctag", Begin: `(?:TODO|FIXME|NOTE|BUG|OPTIMIZE|HACK|XXX):`}),
		},
	}

	functionMode := Zero(Mode{
		ClassName:     "function",
		BeginKeywords: "fn function",
		End:           `[;{]`,
		ExcludeEnd:    true,
		// The reference writes `illegal: '[$%\\[]'`, a JS STRING: one level of
		// escaping is consumed, so the class is `$`, `%`, `[` and a backslash is
		// legal (php namespaces in a signature). The doubled backslash of the
		// literal became a class member and dropped the highlighting of every
		// PHP block with a namespace separator in a function signature.
		Illegal: `[$%\[]`,
		Contains: []*Mode{
			{BeginKeywords: "use"},
			UnderscoreTitleMode,
			{Begin: `=>`, EndsParent: true},
			{
				ClassName:    "params",
				Begin:        `\(`,
				End:          `\)`,
				ExcludeBegin: true,
				ExcludeEnd:   true,
				Keywords:     keywords,
				Contains: []*Mode{
					Self,
					variable,
					CBlockCommentMode,
					stringMode,
					number,
				},
			},
		},
	})
	classBase := Zero(Mode{
		ClassName:  "class",
		End:        `\{`,
		ExcludeEnd: true,
		Contains: []*Mode{
			{BeginKeywords: "extends implements"},
			UnderscoreTitleMode,
		},
	})
	// The reference puts className/end/contains on the outer mode and only
	// beginKeywords/illegal on each variant, so the variants must inherit the
	// outer fields (Variant clones the base rather than reusing it).
	classBase.Variants = []*Mode{
		Variant(classBase, func(m *Mode) { m.BeginKeywords = "enum"; m.Illegal = `[($"]` }),
		Variant(classBase, func(m *Mode) {
			m.BeginKeywords = "class interface trait"
			m.Illegal = `[:($"]`
		}),
	}
	classMode := classBase
	namespaceMode := Zero(Mode{
		BeginKeywords: "namespace",
		End:           `;`,
		Illegal:       `[.']`,
		Contains:      []*Mode{UnderscoreTitleMode},
	})
	useMode := Zero(Mode{
		BeginKeywords: "use",
		End:           `;`,
		Contains:      []*Mode{UnderscoreTitleMode},
	})

	return &Language{
		Name:            "PHP",
		Aliases:         []string{"php3", "php4", "php5", "php6", "php7", "php8"},
		CaseInsensitive: true,
		Keywords:        keywords,
		Contains: []*Mode{
			HashCommentMode,
			lineComment,
			blockComment,
			haltComment,
			preprocessor,
			{ClassName: "keyword", Begin: `\$this\b`},
			variable,
			{Begin: `(::|->)+[a-zA-Z_\x7f-\xff][a-zA-Z0-9_\x7f-\xff]*`},
			functionMode,
			classMode,
			namespaceMode,
			useMode,
			stringMode,
			number,
		},
	}
}
