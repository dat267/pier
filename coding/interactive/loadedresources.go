package interactive

import (
	"cmp"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of the startup "loaded resources" area of interactive-mode.ts
// (showLoadedResources and the source-scope display helpers).
//
// Context, Skills, Prompts and resource diagnostics are ported. Themes supply
// diagnostic metadata, not a listing. Extensions remain out of scope (D41/D140).

var npmPackagePathPattern = regexp.MustCompile(`node_modules/(@?[^/]+(?:/[^/]+)?)/(.*)`)

var gitPackagePathPattern = regexp.MustCompile(`git/[^/]+/[^/]+/(.*)`)

// npmPackageRootPattern matches a package root: <root>/node_modules/<name> or
// <root>/node_modules/@scope/<name>.
var npmPackageRootPattern = regexp.MustCompile(`^(.*/node_modules)/(@?[^/]+(?:/[^/]+)?)$`)

// formatDisplayPath replaces the home directory with "~" (upstream
// formatDisplayPath).
func formatDisplayPath(p string) string {
	return ShortenPath(p)
}

// isPackageSource reports whether the resource came from an npm/git package.
func isPackageSource(sourceInfo coding.SourceInfo) bool {
	return strings.HasPrefix(sourceInfo.Source, "npm:") || strings.HasPrefix(sourceInfo.Source, "git:")
}

// getScopeGroup maps a source info to its display group (upstream
// getScopeGroup).
func getScopeGroup(sourceInfo coding.SourceInfo) string {
	source := cmp.Or(sourceInfo.Source, "local")
	scope := cmp.Or(sourceInfo.Scope, coding.SourceScopeProject)
	if source == "cli" || scope == coding.SourceScopeTemporary {
		return "path"
	}
	if scope == coding.SourceScopeUser {
		return "user"
	}
	if scope == coding.SourceScopeProject {
		return "project"
	}
	return "path"
}

// getShortPath strips the package root for package resources (upstream
// getShortPath). A package source carrying a baseDir is shown relative to that
// directory first: a skill's baseDir is the skill's own directory, so its entry
// is "SKILL.md" rather than the path below the package root.
func getShortPath(fullPath string, sourceInfo coding.SourceInfo) string {
	normalized := strings.ReplaceAll(fullPath, "\\", "/")
	source := sourceInfo.Source
	if sourceInfo.BaseDir != "" && isPackageSource(sourceInfo) {
		baseDir := strings.ReplaceAll(sourceInfo.BaseDir, "\\", "/")
		if match := npmPackageRootPattern.FindStringSubmatch(baseDir); match != nil &&
			strings.HasPrefix(normalized, match[1]+"/") {
			return posixRelative(match[0], normalized)
		}
		if relative, ok := relativeUnderBaseDir(sourceInfo.BaseDir, fullPath); ok {
			return relative
		}
	}
	if match := npmPackagePathPattern.FindStringSubmatch(normalized); match != nil && strings.HasPrefix(source, "npm:") {
		return match[2]
	}
	if match := gitPackagePathPattern.FindStringSubmatch(normalized); match != nil && strings.HasPrefix(source, "git:") {
		return match[1]
	}
	return formatDisplayPath(fullPath)
}

// posixRelative returns path.posix.relative for two slash-separated paths.
func posixRelative(from, to string) string {
	fromParts := strings.Split(strings.Trim(from, "/"), "/")
	toParts := strings.Split(strings.Trim(to, "/"), "/")
	common := 0
	for common < len(fromParts) && common < len(toParts) && fromParts[common] == toParts[common] {
		common++
	}
	parts := make([]string, 0, len(fromParts)-common+len(toParts)-common)
	for range fromParts[common:] {
		parts = append(parts, "..")
	}
	parts = append(parts, toParts[common:]...)
	return strings.Join(parts, "/")
}

// relativeUnderBaseDir returns the path relative to baseDir when the result
// stays inside it, like the reference's path.relative guard.
func relativeUnderBaseDir(baseDir, fullPath string) (string, bool) {
	relative, err := filepath.Rel(baseDir, fullPath)
	if err != nil {
		return "", false
	}
	relative = strings.ReplaceAll(relative, "\\", "/")
	if relative == "" || relative == "." || strings.HasPrefix(relative, "..") || filepath.IsAbs(relative) {
		return "", false
	}
	return relative, true
}

// scopeGroupItem is one path with its source info.
type scopeGroupItem struct {
	path       string
	sourceInfo coding.SourceInfo
}

// scopeGroup is a display group of non-package paths plus package paths keyed
// by source.
type scopeGroup struct {
	scope    string
	paths    []scopeGroupItem
	packages map[string][]scopeGroupItem
}

// buildScopeGroups buckets items into project/user/path groups (upstream
// buildScopeGroups).
func buildScopeGroups(items []scopeGroupItem) []scopeGroup {
	groups := map[string]*scopeGroup{
		"user":    {scope: "user", packages: map[string][]scopeGroupItem{}},
		"project": {scope: "project", packages: map[string][]scopeGroupItem{}},
		"path":    {scope: "path", packages: map[string][]scopeGroupItem{}},
	}
	for _, item := range items {
		group := groups[getScopeGroup(item.sourceInfo)]
		source := cmp.Or(item.sourceInfo.Source, "local")
		if isPackageSource(item.sourceInfo) {
			group.packages[source] = append(group.packages[source], item)
		} else {
			group.paths = append(group.paths, item)
		}
	}
	result := make([]scopeGroup, 0, 3)
	for _, key := range []string{"project", "user", "path"} {
		group := groups[key]
		if len(group.paths) > 0 || len(group.packages) > 0 {
			result = append(result, *group)
		}
	}
	return result
}

// formatScopeGroups renders the expanded scope listing (upstream
// formatScopeGroups).
func formatScopeGroups(groups []scopeGroup, formatPath func(scopeGroupItem) string, formatPackagePath func(scopeGroupItem, string) string) string {
	theme := ActiveTheme()
	var lines []string
	for _, group := range groups {
		lines = append(lines, "  "+theme.Fg("accent", group.scope))

		// D257/D434: the reference sorts with localeCompare, so use
		// locale-neutral collation rather than byte order.
		byPath := func(a, b string) bool { return coding.CompareRootCollation(a, b) < 0 }
		sortedPaths := append([]scopeGroupItem{}, group.paths...)
		sort.SliceStable(sortedPaths, func(i, j int) bool {
			return byPath(sortedPaths[i].path, sortedPaths[j].path)
		})
		for _, item := range sortedPaths {
			lines = append(lines, theme.Fg("dim", "    "+formatPath(item)))
		}

		sources := make([]string, 0, len(group.packages))
		for source := range group.packages {
			sources = append(sources, source)
		}
		sort.SliceStable(sources, func(i, j int) bool { return byPath(sources[i], sources[j]) })
		for _, source := range sources {
			lines = append(lines, "    "+theme.Fg("mdLink", source))
			items := append([]scopeGroupItem{}, group.packages[source]...)
			sort.SliceStable(items, func(i, j int) bool { return byPath(items[i].path, items[j].path) })
			for _, item := range items {
				lines = append(lines, theme.Fg("dim", "      "+formatPackagePath(item, source)))
			}
		}
	}
	return strings.Join(lines, "\n")
}

// formatCompactList renders the collapsed list of labels (upstream
// formatCompactList): dim, two-space indent, sorted, comma separated.
func formatCompactList(labels []string) string {
	return formatCompactListSorted(labels, true)
}

// formatCompactListSorted renders the collapsed list with the sort optional;
// context files keep their discovery order (upstream {sort:false}).
func formatCompactListSorted(labels []string, sorted bool) string {
	trimmed := make([]string, 0, len(labels))
	for _, label := range labels {
		if value := ai.JSTrim(label); value != "" {
			trimmed = append(trimmed, value)
		}
	}
	if sorted {
		// D257/D434: the reference sorts labels with localeCompare.
		sort.SliceStable(trimmed, func(i, j int) bool {
			return coding.CompareRootCollation(trimmed[i], trimmed[j]) < 0
		})
	}
	return ActiveTheme().Fg("dim", "  "+strings.Join(trimmed, ", "))
}

// formatContextPath renders a context file path relative to cwd when it is
// inside cwd, else as a display path (upstream formatContextPath).
func formatContextPath(p string, cwd string) string {
	absolute := coding.ResolvePath(p, cwd, coding.PathInputOptions{})
	if relative, ok := coding.GetCwdRelativePath(absolute, cwd); ok {
		return relative
	}
	return formatDisplayPath(absolute)
}

// displaySourceLabel mirrors the reference's getDisplaySourceInfo: a local
// source shows its scope, any other source shows its own name with the scope
// appended, and an absent scope counts as project.
func displaySourceLabel(info coding.SourceInfo) (label string, scopeLabel string) {
	source := cmp.Or(info.Source, "local")
	scope := cmp.Or(info.Scope, coding.SourceScopeProject)
	if source == "local" {
		switch scope {
		case coding.SourceScopeUser:
			return "user", ""
		case coding.SourceScopeProject:
			return "project", ""
		case coding.SourceScopeTemporary:
			return "path", "temp"
		}
		return "path", ""
	}
	if source == "cli" {
		if scope == coding.SourceScopeTemporary {
			return "path", "temp"
		}
		return "path", ""
	}
	switch scope {
	case coding.SourceScopeUser:
		scopeLabel = "user"
	case coding.SourceScopeProject:
		scopeLabel = "project"
	case coding.SourceScopeTemporary:
		scopeLabel = "temp"
	}
	return source, scopeLabel
}

func formatPathWithSource(path string, sourceInfos map[string]coding.SourceInfo) string {
	// The path and the source label come from files on disk; render them as
	// data (D342).
	for current := path; current != ""; current = filepath.Dir(current) {
		if info, ok := sourceInfos[current]; ok {
			label, scopeLabel := displaySourceLabel(info)
			if scopeLabel != "" {
				label += " (" + scopeLabel + ")"
			}
			return tui.SanitizeUntrustedText(label + " " + getShortPath(path, info))
		}
		if parent := filepath.Dir(current); parent == current || parent == "." {
			break
		}
	}
	return tui.SanitizeUntrustedText(formatDisplayPath(path))
}

func formatResourceDiagnostics(diagnostics []coding.ResourceDiagnostic, sourceInfos map[string]coding.SourceInfo) string {
	theme := ActiveTheme()
	var lines []string

	type collisionGroup struct {
		name      string
		winner    string
		losers    []string
		hasWinner bool
	}
	groups := map[string]*collisionGroup{}
	var order []string
	var others []coding.ResourceDiagnostic
	for _, diagnostic := range diagnostics {
		if diagnostic.Type == "collision" && diagnostic.Collision != nil {
			name := diagnostic.Collision.Name
			group, ok := groups[name]
			if !ok {
				group = &collisionGroup{name: name, winner: diagnostic.Collision.WinnerPath, hasWinner: true}
				groups[name] = group
				order = append(order, name)
			}
			group.losers = append(group.losers, diagnostic.Collision.LoserPath)
			continue
		}
		others = append(others, diagnostic)
	}

	for _, name := range order {
		group := groups[name]
		lines = append(lines, theme.Fg("warning", "  \""+tui.SanitizeUntrustedText(name)+"\" collision:"))
		if group.hasWinner {
			lines = append(lines, theme.Fg("dim", "    "+theme.Fg("success", "✓")+" "+formatPathWithSource(group.winner, sourceInfos)))
		}
		for _, loser := range group.losers {
			lines = append(lines, theme.Fg("dim", "    "+theme.Fg("warning", "✗")+" "+formatPathWithSource(loser, sourceInfos)+" (skipped)"))
		}
	}
	for _, diagnostic := range others {
		color := "warning"
		if diagnostic.Type == "error" {
			color = "error"
		}
		if diagnostic.Path != "" {
			lines = append(lines, theme.Fg(color, "  "+formatPathWithSource(diagnostic.Path, sourceInfos)))
			lines = append(lines, theme.Fg(color, "    "+tui.SanitizeUntrustedText(diagnostic.Message)))
			continue
		}
		lines = append(lines, theme.Fg(color, "  "+tui.SanitizeUntrustedText(diagnostic.Message)))
	}
	return strings.Join(lines, "\n")
}

// showLoadedResources renders the loaded-resource sections into the container
// (upstream showLoadedResources). force bypasses the quiet-startup gate.
func (a *App) showLoadedResources(force bool) {
	if a == nil || a.loadedResourcesContainer == nil {
		return
	}
	a.loadedResourcesContainer.Clear()

	showListing := force || a.options.Verbose || (!a.options.QuietStartup.Enabled && !a.options.QuietStartup.Header)
	sectionHeader := func(name string) string { return ActiveTheme().Fg("mdHeading", "["+name+"]") }
	expanded := a.options.Verbose || a.display.ToolOutputExpanded
	addLoadedSection := func(name string, collapsed func() string, expandedBody func() string) {
		a.loadedResourcesContainer.AddChild(NewExpandableText(
			func() string { return sectionHeader(name) + "\n" + collapsed() },
			func() string { return sectionHeader(name) + "\n" + expandedBody() },
			expanded, 0, 0,
		))
		a.loadedResourcesContainer.AddChild(tui.NewSpacer(1))
	}

	if showListing {
		// The Context section lists the loaded prompt files first, then the
		// context files (upstream spreads getSystemPromptSource and
		// getAppendSystemPromptSources ahead of the agents files).
		contextFiles := a.session.ContextFiles()
		promptSources := a.session.PromptSourcePaths()
		if len(contextFiles) > 0 || len(promptSources) > 0 {
			cwd := a.options.Cwd
			paths := make([]string, 0, len(promptSources)+len(contextFiles))
			for _, source := range promptSources {
				paths = append(paths, formatContextPath(source, cwd))
			}
			for _, file := range contextFiles {
				paths = append(paths, formatContextPath(file.Path, cwd))
			}
			// The expanded body keeps upstream's formatDisplayPath (home-relative)
			// while the collapsed list stays cwd-relative.
			displayPaths := make([]string, 0, len(promptSources)+len(contextFiles))
			for _, source := range promptSources {
				displayPaths = append(displayPaths, formatDisplayPath(source))
			}
			for _, file := range contextFiles {
				displayPaths = append(displayPaths, formatDisplayPath(file.Path))
			}
			// Context is the first section and keeps discovery order (upstream
			// {sort:false} and its leading spacer).
			a.loadedResourcesContainer.AddChild(tui.NewSpacer(1))
			addLoadedSection("Context",
				func() string { return formatCompactListSorted(paths, false) },
				func() string {
					theme := ActiveTheme()
					lines := make([]string, 0, len(displayPaths))
					for _, path := range displayPaths {
						lines = append(lines, theme.Fg("dim", "  "+path))
					}
					return strings.Join(lines, "\n")
				})
		}

		skills := a.session.Skills()
		if len(skills) > 0 {
			items := make([]scopeGroupItem, 0, len(skills))
			names := make([]string, 0, len(skills))
			for _, skill := range skills {
				items = append(items, scopeGroupItem{path: skill.FilePath, sourceInfo: skill.SourceInfo})
				names = append(names, skill.Name)
			}
			groups := buildScopeGroups(items)
			addLoadedSection("Skills",
				func() string { return formatCompactList(names) },
				func() string {
					return formatScopeGroups(groups,
						func(item scopeGroupItem) string { return formatDisplayPath(item.path) },
						func(item scopeGroupItem, source string) string { return getShortPath(item.path, item.sourceInfo) })
				})
		}

		templates := a.session.PromptTemplates()
		if len(templates) > 0 {
			byPath := map[string]coding.PromptTemplate{}
			items := make([]scopeGroupItem, 0, len(templates))
			labels := make([]string, 0, len(templates))
			for _, template := range templates {
				byPath[template.FilePath] = template
				items = append(items, scopeGroupItem{path: template.FilePath, sourceInfo: template.SourceInfo})
				labels = append(labels, "/"+template.Name)
			}
			formatTemplate := func(item scopeGroupItem) string {
				if template, ok := byPath[item.path]; ok {
					return "/" + template.Name
				}
				return formatDisplayPath(item.path)
			}
			groups := buildScopeGroups(items)
			addLoadedSection("Prompts",
				func() string { return formatCompactList(labels) },
				func() string {
					return formatScopeGroups(groups,
						func(item scopeGroupItem) string { return formatTemplate(item) },
						func(item scopeGroupItem, source string) string { return formatTemplate(item) })
				})
		}

	}
	sourceInfos := map[string]coding.SourceInfo{}
	for _, skill := range a.session.Skills() {
		sourceInfos[skill.FilePath] = skill.SourceInfo
	}
	for _, prompt := range a.session.PromptTemplates() {
		sourceInfos[prompt.FilePath] = prompt.SourceInfo
	}
	for _, info := range themeResourceInfos() {
		sourceInfos[info.Path] = info.SourceInfo
	}
	// v1.2.0 shows resource diagnostics even when the startup listing is quiet.
	for _, section := range []struct {
		label       string
		diagnostics []coding.ResourceDiagnostic
	}{
		{"Context file warnings", a.session.ContextDiagnostics()},
		{"Skill warnings", a.session.SkillDiagnostics()},
		{"Prompt conflicts", a.session.PromptDiagnostics()},
		{"Theme conflicts", ThemeDiagnostics()},
	} {
		label := section.label
		diagnostics := section.diagnostics
		if len(diagnostics) > 0 {
			a.loadedResourcesContainer.AddChild(NewThemedText(func() string {
				theme := ActiveTheme()
				return theme.Fg("warning", "["+label+"]") + "\n" + formatResourceDiagnostics(diagnostics, sourceInfos)
			}, 0, 0))
			a.loadedResourcesContainer.AddChild(tui.NewSpacer(1))
		}
	}
}
