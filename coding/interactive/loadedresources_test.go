package interactive

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dat267/pier/coding"
)

// TestLoadedPromptConflictsFollowsQuietStartup follows v1.2.0
// interactive-mode.ts showLoadedResources: diagnostics remain visible when
// startup listings are quiet, and prompt collisions include both paths.
func TestLoadedPromptConflictsFollowsQuietStartup(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(dir, "greet.md"), []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	app.options.Settings.SetPromptTemplatePaths([]string{first, second})
	app.session.Reload()
	app.showLoadedResources(false)
	output := coding.StripAnsi(strings.Join(app.loadedResourcesContainer.Render(160), "\n"))
	for _, want := range []string{"[Prompt conflicts]", `"greet" collision:`, "✓ path (temp) " + filepath.Join(first, "greet.md"), second} {
		if !strings.Contains(output, want) {
			t.Errorf("loaded diagnostics = %q, missing %q", output, want)
		}
	}
	if strings.Contains(output, "[Prompts]") {
		t.Fatal("quiet startup showed a prompt listing")
	}
}

// Reference: pi v1.5.2 interactive-mode.ts getShortPath: a package source with
// a baseDir is shown relative to that directory before the node_modules regex
// fallback, and a skill's baseDir is the skill's own directory.
func TestShortPathUsesPackageBaseDir(t *testing.T) {
	skillDir := "/repo/node_modules/@scope/pkg/skills/tdd"
	skillInfo := coding.SourceInfo{Source: "npm:@scope/pkg", Scope: coding.SourceScopeUser, BaseDir: skillDir}
	cases := []struct {
		label string
		path  string
		info  coding.SourceInfo
		want  string
	}{
		{"skill file", skillDir + "/SKILL.md", skillInfo, "SKILL.md"},
		{"skill reference", skillDir + "/references/a.md", skillInfo, "references/a.md"},
		{"package root", "/repo/node_modules/pkg/dist/x.js",
			coding.SourceInfo{Source: "npm:pkg", BaseDir: "/repo/node_modules/pkg"}, "dist/x.js"},
		// Outside the base dir the relative guard skips, so the reference's
		// node_modules regex fallback strips through the first two segments.
		{"outside the base dir", "/other/node_modules/pkg/lib/y.js",
			coding.SourceInfo{Source: "npm:pkg", BaseDir: "/repo/node_modules/pkg"}, "y.js"},
	}
	for _, testCase := range cases {
		t.Run(testCase.label, func(t *testing.T) {
			if got := getShortPath(testCase.path, testCase.info); got != testCase.want {
				t.Fatalf("getShortPath = %q, want %q", got, testCase.want)
			}
		})
	}
}

// Reference: pi v1.5.2 getDisplaySourceInfo defaults an absent scope to
// project for a non-local source, so the label carries " (project)".
func TestPathWithSourceDefaultsMissingScopeToProject(t *testing.T) {
	path := "/repo/node_modules/pkg/skills/tdd/SKILL.md"
	infos := map[string]coding.SourceInfo{
		path: {Source: "npm:pkg", BaseDir: "/repo/node_modules/pkg/skills/tdd"},
	}
	if got, want := formatPathWithSource(path, infos), "npm:pkg (project) SKILL.md"; got != want {
		t.Fatalf("formatPathWithSource = %q, want %q", got, want)
	}
}

// Reference: pi v1.5.2 showLoadedResources renders the expanded Context body
// with formatDisplayPath while the collapsed list keeps formatContextPath.
func TestLoadedContextExpandedUsesDisplayPath(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	path := filepath.Join(app.options.Cwd, "AGENTS.md")
	if err := os.WriteFile(path, []byte("# instructions\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app.session.Reload()
	app.options.Verbose = true
	app.showLoadedResources(false)
	output := coding.StripAnsi(strings.Join(app.loadedResourcesContainer.Render(200), "\n"))
	if !strings.Contains(output, formatDisplayPath(path)) {
		t.Fatalf("expanded Context body = %q, want the display path %q", output, formatDisplayPath(path))
	}
}

// TestLoadedSkillDiagnosticsUseWarningsHeading follows pi v1.5.0 (f9a26365)
// interactive-mode.ts showLoadedResources, from f14813e96 (#11566): skill
// diagnostics are mostly validation warnings for skills that still load, so
// the heading is [Skill warnings], not [Skill conflicts].
func TestLoadedSkillDiagnosticsUseWarningsHeading(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	dir := filepath.Join(t.TempDir(), "long-skill")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	skill := "---\nname: long-skill\ndescription: " + strings.Repeat("x", 1025) + "\n---\nbody\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(skill), 0o600); err != nil {
		t.Fatal(err)
	}
	app.options.Settings.SetSkillPaths([]string{dir})
	app.session.Reload()
	app.showLoadedResources(false)
	output := coding.StripAnsi(strings.Join(app.loadedResourcesContainer.Render(160), "\n"))
	if !strings.Contains(output, "[Skill warnings]") || !strings.Contains(output, "description exceeds 1024 characters (1025)") {
		t.Fatalf("loaded diagnostics = %q", output)
	}
	if strings.Contains(output, "[Skill conflicts]") {
		t.Fatalf("old heading shown: %q", output)
	}
}

// TestLoadedResourcesHasNoThemesSection follows v1.2.0 showLoadedResources:
// themes contribute diagnostic metadata, not a separate startup listing.
func TestLoadedResourcesHasNoThemesSection(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	app.showLoadedResources(true)
	output := coding.StripAnsi(strings.Join(app.loadedResourcesContainer.Render(160), "\n"))
	if strings.Contains(output, "[Themes]") {
		t.Fatalf("unexpected upstream-absent Themes section: %q", output)
	}
}

// TestLoadedThemeWarnings follows resource-loader.ts theme path warnings and
// interactive-mode.ts diagnostics, including quiet startup.
func TestLoadedThemeWarnings(t *testing.T) {
	for _, name := range []string{"invalid.json", "missing.json", "notes.txt"} {
		t.Run(name, func(t *testing.T) {
			app, cleanup := newTestApp(t)
			defer cleanup()
			path := filepath.Join(t.TempDir(), name)
			if name != "missing.json" {
				if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			SetCustomThemeSources(CustomThemeSources{Paths: []string{path}, NoDiscovery: true})
			app.showLoadedResources(false)
			output := coding.StripAnsi(strings.Join(app.loadedResourcesContainer.Render(160), "\n"))
			if !strings.Contains(output, "[Theme conflicts]") || !strings.Contains(output, path) {
				t.Fatalf("theme warnings = %q, want conflict section with %s", output, path)
			}
			SetCustomThemeSources(CustomThemeSources{NoDiscovery: true})
			app.showLoadedResources(false)
			if output := strings.Join(app.loadedResourcesContainer.Render(160), "\n"); strings.Contains(output, "[Theme conflicts]") {
				t.Fatalf("old source warnings survived replacement: %q", output)
			}
		})
	}
}

// Reference: pi v1.5.0 (f9a26365), theme.ts getCustomThemeInfos visits
// readdirSync entries, which libuv returns sorted by file name; the first
// same-name theme wins.
func TestDiscoveredThemeCollisionUsesFileNameOrder(t *testing.T) {
	dir := t.TempDir()
	for _, filename := range []string{"zeta.json", "alpha.json", "mu.json"} {
		writeThemeFile(t, dir, filename, "shared-name-order", "#123456")
	}
	wantPath := filepath.Join(dir, "alpha.json")
	SetCustomThemeSources(CustomThemeSources{Dir: dir})
	t.Cleanup(func() { SetCustomThemeSources(CustomThemeSources{NoDiscovery: true}) })

	for _, info := range AvailableThemesWithPaths() {
		if info.Name == "shared-name-order" {
			if info.Path != wantPath {
				t.Fatalf("theme path = %q, want the first file name %q", info.Path, wantPath)
			}
			return
		}
	}
	t.Fatal("shared-name-order theme was not discovered")
}

// TestThemeCollisionsKeepFirstSource follows resource-loader.ts loadThemes and
// dedupeThemes: defaults precede explicit paths, and duplicates are diagnosed.
func TestThemeCollisionsKeepFirstSource(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeThemeFile(t, first, "shared.json", "shared", "#ff0000")
	writeThemeFile(t, second, "shared.json", "shared", "#00ff00")
	SetCustomThemeSources(CustomThemeSources{Dir: first, Paths: []string{second}})
	var found []ThemeInfo
	for _, info := range AvailableThemesWithPaths() {
		if info.Name == "shared" {
			found = append(found, info)
		}
	}
	winner, loser := filepath.Join(first, "shared.json"), filepath.Join(second, "shared.json")
	if len(found) != 1 || found[0].Path != winner {
		t.Errorf("theme lookup = %#v, want %s", found, winner)
	}
	diagnostics := ThemeDiagnostics()
	if len(diagnostics) != 1 || diagnostics[0].Type != "collision" {
		t.Fatalf("theme diagnostics = %#v", diagnostics)
	}
	collision := diagnostics[0].Collision
	if collision == nil || collision.ResourceType != "theme" || collision.WinnerPath != winner || collision.LoserPath != loser {
		t.Fatalf("theme collision = %#v", collision)
	}
}

// TestDiscoveredThemeScopes follows resource-loader.ts synthetic SourceInfo.
func TestDiscoveredThemeScopes(t *testing.T) {
	agentDir, project, explicit := t.TempDir(), t.TempDir(), t.TempDir()
	userThemes := filepath.Join(agentDir, "themes")
	projectThemes := filepath.Join(project, coding.ConfigDirName, "themes")
	for _, dir := range []string{userThemes, projectThemes} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeThemeFile(t, userThemes, "user.json", "user-theme", "#ff0000")
	writeThemeFile(t, projectThemes, "project.json", "project-theme", "#00ff00")
	writeThemeFile(t, explicit, "path.json", "path-theme", "#0000ff")
	boot := NewThemeBoot()
	boot.EnableCapabilities()
	boot.ApplySources(ThemeSources{AgentDir: agentDir, Cwd: project, Trusted: true, ThemePaths: []string{explicit}})
	byName := map[string]ThemeInfo{}
	for _, info := range themeResourceInfos() {
		byName[info.Name] = info
	}
	for name, want := range map[string]string{
		"user-theme": "user ", "project-theme": "project ", "path-theme": "path (temp) ",
	} {
		info, ok := byName[name]
		if !ok {
			t.Fatalf("theme %q missing from %#v", name, byName)
		}
		label := coding.StripAnsi(formatPathWithSource(info.Path, map[string]coding.SourceInfo{info.Path: info.SourceInfo}))
		if !strings.HasPrefix(label, want) {
			t.Errorf("theme %q label = %q, want prefix %q", name, label, want)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) modes/interactive/interactive-mode.ts
// showLoadedResources builds section bodies on demand and renders diagnostics
// with ThemedText, so a theme change recolors the loaded-resources area.
func TestLoadedResourcesFollowsThemeChanges(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	if err := os.WriteFile(filepath.Join(app.options.Cwd, "AGENTS.md"), []byte("# instructions\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(dir, "greet.md"), []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	app.options.Settings.SetPromptTemplatePaths([]string{first, second})
	app.session.Reload()
	app.showLoadedResources(true)

	contextLabel := formatContextPath(filepath.Join(app.options.Cwd, "AGENTS.md"), app.options.Cwd)
	dark := ActiveTheme()
	before := strings.Join(app.loadedResourcesContainer.Render(200), "\n")
	for _, want := range []string{dark.Fg("dim", "  "+contextLabel), dark.Fg("warning", "  \"greet\" collision:")} {
		if !strings.Contains(before, want) {
			t.Fatalf("dark loaded resources missing %q: %q", want, before)
		}
	}

	InitTheme("light", false)
	light := ActiveTheme()
	app.loadedResourcesContainer.Invalidate()
	after := strings.Join(app.loadedResourcesContainer.Render(200), "\n")
	for _, want := range []string{light.Fg("dim", "  "+contextLabel), light.Fg("warning", "  \"greet\" collision:")} {
		if !strings.Contains(after, want) {
			t.Fatalf("light loaded resources missing %q: %q", want, after)
		}
	}
}

// A collision name, a diagnostic message, and the paths they carry come from
// resource files on disk (a theme's declared name is only checked for a
// slash), so none of them may reach the terminal raw (D342).
func TestLoadedResourceDiagnosticsSanitizeUntrustedText(t *testing.T) {
	InitTheme("dark", false)
	diagnostics := []coding.ResourceDiagnostic{
		{Type: "collision", Collision: &coding.ResourceCollision{
			ResourceType: "theme", Name: "evil\x1b[31mRED",
			WinnerPath: "/themes/a\x1b[32m.json", LoserPath: "/themes/b.json",
		}},
		{Type: "warning", Path: "/themes/c.json", Message: "bad\x1b[34mBLUE"},
	}
	rendered := formatResourceDiagnostics(diagnostics, nil)
	for _, payload := range []string{"\x1b[31mRED", "\x1b[32m", "\x1b[34mBLUE"} {
		if strings.Contains(rendered, payload) {
			t.Errorf("diagnostics carry raw escape %q: %q", payload, rendered)
		}
	}
	if !strings.Contains(rendered, "evilRED") {
		t.Errorf("diagnostics = %q, want the sanitized collision name", rendered)
	}
}
