package coding

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dat267/pier/ai"
)

// Port of core/prompt-templates.ts and core/source-info.ts.

// SourceScope names where a resource came from.
type SourceScope = string

const (
	SourceScopeUser      SourceScope = "user"
	SourceScopeProject   SourceScope = "project"
	SourceScopeTemporary SourceScope = "temporary"
)

// SourceOrigin names how a resource was discovered.
type SourceOrigin = string

const (
	SourceOriginPackage  SourceOrigin = "package"
	SourceOriginTopLevel SourceOrigin = "top-level"
)

// SourceInfo describes one resource's origin (upstream SourceInfo).
type SourceInfo struct {
	Path    string
	Source  string
	Scope   SourceScope
	Origin  SourceOrigin
	BaseDir string
}

// CreateSyntheticSourceInfo builds a source info for a directly discovered
// resource (upstream createSyntheticSourceInfo).
func CreateSyntheticSourceInfo(path string, source string, scope SourceScope, origin SourceOrigin, baseDir string) SourceInfo {
	if scope == "" {
		scope = SourceScopeTemporary
	}
	if origin == "" {
		origin = SourceOriginTopLevel
	}
	return SourceInfo{Path: path, Source: source, Scope: scope, Origin: origin, BaseDir: baseDir}
}

// PromptTemplate is one prompt template loaded from a markdown file.
type PromptTemplate struct {
	Name            string
	Description     string
	ArgumentHint    string
	HasArgumentHint bool
	Content         string
	SourceInfo      SourceInfo
	FilePath        string
}

// ParseCommandArgs splits a command argument string honoring bash-style quotes.
func ParseCommandArgs(argsString string) []string {
	var args []string
	current := strings.Builder{}
	var inQuote rune
	hasQuote := false
	// Tracks whether a token has started, so quoted empty strings ("" or '')
	// are kept as arguments (#10867).
	hasToken := false
	// Where the open quote started, so an unclosed quote can be re-read as
	// literal text.
	quoteStart := 0

	// pi v1.5.2 (b4afdddf) parseCommandArgs: quotes only open at the start of an
	// argument, so an apostrophe inside a word stays literal; a backslash before
	// the open quote's character keeps it as text; an unclosed quote is literal.
	runes := []rune(argsString)
	for i := 0; i < len(runes); i++ {
		char := runes[i]
		switch {
		case hasQuote:
			if char == '\\' && i+1 < len(runes) && runes[i+1] == inQuote {
				current.WriteRune(inQuote)
				i++
			} else if char == inQuote {
				hasQuote = false
			} else {
				current.WriteRune(char)
			}
		case (char == '"' || char == '\'') && !hasToken:
			inQuote = char
			hasQuote = true
			quoteStart = i
			hasToken = true
		case isJSWhitespace(char):
			if hasToken {
				args = append(args, current.String())
				current.Reset()
				hasToken = false
			}
		default:
			current.WriteRune(char)
			hasToken = true
		}

		if hasQuote && i == len(runes)-1 {
			// Unclosed quote: keep the quote character as text and parse the rest
			// normally. The current token is empty when the quote opened, because
			// quotes only open a new argument.
			hasQuote = false
			current.Reset()
			current.WriteRune(runes[quoteStart])
			i = quoteStart
		}
	}
	if hasToken {
		args = append(args, current.String())
	}
	return args
}

// isJSWhitespace matches the `\s` class for the ASCII/unicode spaces pi's
// templates use.
func isJSWhitespace(char rune) bool {
	switch char {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x00a0, 0x2028, 0x2029, 0xfeff:
		return true
	}
	if char >= 0x2000 && char <= 0x200a {
		return true
	}
	return char == 0x202f || char == 0x205f || char == 0x3000 || char == 0x1680
}

var argPlaceholderPattern = regexp.MustCompile(
	`\$\{(\d+|ARGUMENTS|@):-([^}]*)\}|\$\{@:(\d+)(?::(\d+))?\}|\$(ARGUMENTS|@|\d+)`)

// SubstituteArgs substitutes argument placeholders in template content.
//
// Supported: $1, $2, ... positional args; $@ and $ARGUMENTS for all args;
// ${N:-default} positional with default; ${@:-default} and ${ARGUMENTS:-default}
// for all args with a default; ${@:N} bash-style slicing; ${@:N:L} slice with
// length.
//
// Replacement happens on the template string only: argument and default values
// containing patterns like $1, $@, or $ARGUMENTS are not recursively
// substituted.
func SubstituteArgs(content string, args []string) string {
	allArgs := strings.Join(args, " ")
	matches := argPlaceholderPattern.FindAllStringSubmatchIndex(content, -1)
	if len(matches) == 0 {
		return content
	}
	var builder strings.Builder
	last := 0
	for _, match := range matches {
		builder.WriteString(content[last:match[0]])
		last = match[1]
		group := func(index int) (string, bool) {
			start, end := match[2*index], match[2*index+1]
			if start < 0 {
				return "", false
			}
			return content[start:end], true
		}
		if defaultTarget, ok := group(1); ok {
			defaultValue, _ := group(2)
			value := ""
			if defaultTarget == "@" || defaultTarget == "ARGUMENTS" {
				value = allArgs
			} else if index, err := strconv.Atoi(defaultTarget); err == nil && index-1 >= 0 && index-1 < len(args) {
				value = args[index-1]
			}
			if value != "" {
				builder.WriteString(value)
			} else {
				builder.WriteString(defaultValue)
			}
			continue
		}
		if sliceStart, ok := group(3); ok {
			start, _ := strconv.Atoi(sliceStart)
			start-- // User-provided indices are 1-based.
			start = max(start, 0)
			start = min(start, len(args))
			if sliceLength, hasLength := group(4); hasLength {
				length, _ := strconv.Atoi(sliceLength)
				end := start + min(length, len(args)-start)
				builder.WriteString(strings.Join(args[start:end], " "))
			} else {
				builder.WriteString(strings.Join(args[start:], " "))
			}
			continue
		}
		simple, _ := group(5)
		if simple == "ARGUMENTS" || simple == "@" {
			builder.WriteString(allArgs)
			continue
		}
		index, err := strconv.Atoi(simple)
		if err == nil && index-1 >= 0 && index-1 < len(args) {
			builder.WriteString(args[index-1])
		}
	}
	builder.WriteString(content[last:])
	return builder.String()
}

// LoadTemplateFromFile loads one template, or nil on read/parse failure.
func LoadTemplateFromFile(filePath string, sourceInfo SourceInfo) *PromptTemplate {
	template, _ := loadTemplateWithDiagnostics(filePath, sourceInfo)
	return template
}

func loadTemplateWithDiagnostics(filePath string, sourceInfo SourceInfo) (*PromptTemplate, *ResourceDiagnostic) {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return nil, &ResourceDiagnostic{Type: "warning", Message: err.Error(), Path: filePath}
	}
	parsed := ParseFrontmatter(DecodeUTF8WithReplacement(raw))
	if parsed.Err != "" {
		// Upstream catches the yaml throw and drops the template with a warning
		// (core/prompt-templates.ts) (D712).
		return nil, &ResourceDiagnostic{Type: "warning", Message: parsed.Err, Path: filePath}
	}

	name := strings.TrimSuffix(filepath.Base(filePath), ".md")

	description := parsed.Frontmatter["description"]
	if parsed.NonStrings["description"] {
		description = ""
	}
	if description == "" {
		for line := range strings.SplitSeq(parsed.Body, "\n") {
			if ai.JSTrim(line) == "" {
				continue
			}
			// Upstream slices by UTF-16 code units (String.slice).
			description = ai.JSSlice(line, 0, 60)
			if ai.JSLength(line) > 60 {
				description += "..."
			}
			break
		}
	}

	template := &PromptTemplate{
		Name:        name,
		Description: description,
		Content:     parsed.Body,
		SourceInfo:  sourceInfo,
		FilePath:    filePath,
	}
	if hint, ok := parsed.Frontmatter["argument-hint"]; ok && hint != "" && !parsed.NonStrings["argument-hint"] {
		template.ArgumentHint = hint
		template.HasArgumentHint = true
	}
	return template, nil
}

// LoadTemplatesFromDir scans one directory (non-recursive) for .md templates.
func LoadTemplatesFromDir(dir string, getSourceInfo func(filePath string) SourceInfo) []PromptTemplate {
	return loadTemplatesWithDiagnostics(dir, getSourceInfo).Templates
}

func loadTemplatesWithDiagnostics(dir string, getSourceInfo func(filePath string) SourceInfo) LoadPromptTemplatesResult {
	result := LoadPromptTemplatesResult{}
	directory, err := os.Open(dir)
	if err != nil {
		return result
	}
	entries, err := directory.ReadDir(-1)
	_ = directory.Close()
	if err != nil {
		return result
	}
	// The reference lists readdirSync entries; libuv's scandir returns them
	// sorted by name, unlike File.ReadDir's native order.
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := DecodeUTF8WithReplacement([]byte(entry.Name()))
		fullPath := filepath.Join(dir, name)
		isFile := entry.Type().IsRegular()
		if entry.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(fullPath)
			if err != nil {
				continue // Broken symlink.
			}
			isFile = info.Mode().IsRegular()
		}
		if !isFile || !strings.HasSuffix(name, ".md") {
			continue
		}
		template, diagnostic := loadTemplateWithDiagnostics(fullPath, getSourceInfo(fullPath))
		if template != nil {
			result.Templates = append(result.Templates, *template)
		}
		if diagnostic != nil {
			result.Diagnostics = append(result.Diagnostics, *diagnostic)
		}
	}
	return result
}

// LoadPromptTemplatesOptions configure LoadPromptTemplates.
type LoadPromptTemplatesOptions struct {
	Cwd      string
	AgentDir string
	// PromptPaths are the explicitly enabled template paths; they always load.
	PromptPaths     []string
	IncludeDefaults bool
	// ProjectTrusted gates the project's own prompts directory.: upstream
	// resolves project resources inside `if (projectTrusted)`, and prompts are
	// one of them (pi v1.5.0 f9a26365 core/package-manager.ts).
	ProjectTrusted bool
}

// LoadPromptTemplatesResult carries loaded templates and resource diagnostics.
type LoadPromptTemplatesResult struct {
	Templates   []PromptTemplate
	Diagnostics []ResourceDiagnostic
}

// LoadPromptTemplates loads global, project, and explicit prompt templates.
func LoadPromptTemplates(options LoadPromptTemplatesOptions) []PromptTemplate {
	return LoadPromptTemplatesWithDiagnostics(options).Templates
}

// LoadPromptTemplatesWithDiagnostics retains read warnings like upstream's loader.
func LoadPromptTemplatesWithDiagnostics(options LoadPromptTemplatesOptions) LoadPromptTemplatesResult {
	resolvedCwd := ResolvePath(options.Cwd, ".", PathInputOptions{})
	resolvedAgentDir := ResolvePath(options.AgentDir, ".", PathInputOptions{})

	result := LoadPromptTemplatesResult{}
	addResult := func(loaded LoadPromptTemplatesResult) {
		result.Templates = append(result.Templates, loaded.Templates...)
		result.Diagnostics = append(result.Diagnostics, loaded.Diagnostics...)
	}
	globalPromptsDir := filepath.Join(resolvedAgentDir, "prompts")
	projectPromptsDir := filepath.Join(resolvedCwd, ConfigDirName, "prompts")

	isUnderPath := func(target, root string) bool {
		return IsPathWithin(root, target)
	}

	getSourceInfo := func(resolvedPath string) SourceInfo {
		if isUnderPath(resolvedPath, globalPromptsDir) {
			return CreateSyntheticSourceInfo(resolvedPath, "local", SourceScopeUser, "", globalPromptsDir)
		}
		if isUnderPath(resolvedPath, projectPromptsDir) {
			return CreateSyntheticSourceInfo(resolvedPath, "local", SourceScopeProject, "", projectPromptsDir)
		}
		info, err := os.Stat(resolvedPath)
		baseDir := filepath.Dir(resolvedPath)
		if err == nil && info.IsDir() {
			baseDir = resolvedPath
		}
		return CreateSyntheticSourceInfo(resolvedPath, "local", "", "", baseDir)
	}

	if options.IncludeDefaults {
		addResult(loadTemplatesWithDiagnostics(globalPromptsDir, getSourceInfo))
		// the project's own prompts need trust, as skills and themes do
		// (pi v1.5.0 f9a26365 core/package-manager.ts gates every project
		// resource on projectTrusted).
		if options.ProjectTrusted {
			addResult(loadTemplatesWithDiagnostics(projectPromptsDir, getSourceInfo))
		}
	}

	for _, rawPath := range options.PromptPaths {
		resolvedPath := ResolvePath(rawPath, resolvedCwd, PathInputOptions{Trim: true})
		info, err := os.Stat(resolvedPath)
		if err != nil {
			if !os.IsNotExist(err) {
				result.Diagnostics = append(result.Diagnostics, ResourceDiagnostic{Type: "warning", Message: err.Error(), Path: resolvedPath})
			}
			continue
		}
		switch {
		case info.IsDir():
			addResult(loadTemplatesWithDiagnostics(resolvedPath, getSourceInfo))
		case info.Mode().IsRegular() && strings.HasSuffix(resolvedPath, ".md"):
			template, diagnostic := loadTemplateWithDiagnostics(resolvedPath, getSourceInfo(resolvedPath))
			if template != nil {
				result.Templates = append(result.Templates, *template)
			}
			if diagnostic != nil {
				result.Diagnostics = append(result.Diagnostics, *diagnostic)
			}
		}
	}
	return result
}

// jsWhitespaceClass is the JS `\s` class for RE2 (Go's `\s` is ASCII-only).
const jsWhitespaceClass = ai.JSWhitespaceClass

var promptCommandPattern = regexp.MustCompile(
	`^/([^` + jsWhitespaceClass + `]+)(?:[` + jsWhitespaceClass + `]+([\s\S]*))?$`)

// ExpandPromptTemplate expands a "/name args" command when it matches a
// template, returning the original text otherwise (upstream
// expandPromptTemplate).
func ExpandPromptTemplate(text string, templates []PromptTemplate) string {
	if !strings.HasPrefix(text, "/") {
		return text
	}
	match := promptCommandPattern.FindStringSubmatch(text)
	if match == nil {
		return text
	}
	templateName := match[1]
	argsString := match[2]
	for _, template := range templates {
		if template.Name != templateName {
			continue
		}
		return SubstituteArgs(template.Content, ParseCommandArgs(argsString))
	}
	return text
}
