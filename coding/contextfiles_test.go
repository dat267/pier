package coding

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests ported from packages/coding-agent/test/resource-loader.test.ts:
// the context-file discovery cases and the nested-worktree dedup suite.

func contextContents(files []ContextFile) []string {
	out := make([]string, 0, len(files))
	for _, file := range files {
		out = append(out, file.Content)
	}
	return out
}

func TestLoadContextFileFromDirPreference(t *testing.T) {
	dir := t.TempDir()
	if file := LoadContextFileFromDir(dir); file != nil {
		t.Fatalf("empty dir = %+v", file)
	}
	// AGENTS.override.md wins over AGENTS.md, which wins over CLAUDE.md.
	writeFileMkdir(t, filepath.Join(dir, "CLAUDE.md"), "claude")
	if file := LoadContextFileFromDir(dir); file == nil || file.Content != "claude" {
		t.Fatalf("file = %+v", file)
	}
	writeFileMkdir(t, filepath.Join(dir, "AGENTS.md"), "agents")
	if file := LoadContextFileFromDir(dir); file == nil || file.Content != "agents" {
		t.Fatalf("file = %+v", file)
	}
	writeFileMkdir(t, filepath.Join(dir, "AGENTS.override.md"), "override")
	if file := LoadContextFileFromDir(dir); file == nil || file.Content != "override" {
		t.Fatalf("file = %+v", file)
	}
	// A leading BOM is stripped.
	writeFileMkdir(t, filepath.Join(dir, "AGENTS.override.md"), "\ufeffwith bom")
	if file := LoadContextFileFromDir(dir); file == nil || file.Content != "with bom" {
		t.Fatalf("file = %+v", file)
	}
}

// resource-loader.ts reads context files as UTF-8, replacing malformed byte sequences.
func TestLoadContextFileFromDirReplacesMalformedUTF8(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(path, []byte{0xff, ' ', 'x'}, 0o644); err != nil {
		t.Fatal(err)
	}
	file := LoadContextFileFromDir(dir)
	if file == nil || file.Content != "\uFFFD x" {
		t.Fatalf("context content = %+v; want replacement-decoded text", file)
	}
}

func TestLoadContextFileFromDirSkipsDirectories(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "AGENTS.override.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "AGENTS.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(dir, "CLAUDE.md"), "Fallback instructions")
	file := LoadContextFileFromDir(dir)
	if file == nil || file.Content != "Fallback instructions" {
		t.Fatalf("file = %+v", file)
	}
}

func TestLoadProjectContextFilesLayering(t *testing.T) {
	agentDir := t.TempDir()
	root := t.TempDir()
	cwd := filepath.Join(root, "project")
	nestedCwd := filepath.Join(cwd, "service")
	if err := os.MkdirAll(nestedCwd, 0o755); err != nil {
		t.Fatal(err)
	}

	// The global agent context file comes first, then ancestors outermost-first.
	writeFileMkdir(t, filepath.Join(agentDir, "AGENTS.md"), "global instructions")
	writeFileMkdir(t, filepath.Join(agentDir, "AGENTS.override.md"), "global override")
	writeFileMkdir(t, filepath.Join(cwd, "AGENTS.md"), "project instructions")
	writeFileMkdir(t, filepath.Join(nestedCwd, "AGENTS.md"), "service instructions")
	writeFileMkdir(t, filepath.Join(nestedCwd, "AGENTS.override.md"), "service override")

	files := LoadProjectContextFiles(nestedCwd, agentDir)
	got := contextContents(files)
	want := []string{"global override", "project instructions", "service override"}
	if len(got) != len(want) {
		t.Fatalf("contents = %#v", got)
	}
	for index, content := range want {
		if got[index] != content {
			t.Fatalf("contents = %#v, want %#v", got, want)
		}
	}
	if files[0].Path != filepath.Join(agentDir, "AGENTS.override.md") {
		t.Fatalf("global path = %s", files[0].Path)
	}
}

func TestLoadProjectContextFilesDedupesGlobal(t *testing.T) {
	// The agent dir nested under cwd must not duplicate its own context file.
	root := t.TempDir()
	agentDir := filepath.Join(root, "agent")
	cwd := filepath.Join(root, "project")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(root, "AGENTS.md"), "root instructions")
	writeFileMkdir(t, filepath.Join(agentDir, "AGENTS.md"), "global instructions")

	files := LoadProjectContextFiles(cwd, agentDir)
	got := contextContents(files)
	if len(got) != 2 || got[0] != "global instructions" || got[1] != "root instructions" {
		t.Fatalf("contents = %#v", got)
	}
}

// linkWorktree builds a linked-worktree skeleton without git: the main repo's
// .git/worktrees/<name>/ holds HEAD plus a commondir pointing back at the main
// .git, and the worktree carries a .git file whose gitdir: resolves to it.
func linkWorktree(t *testing.T, mainDir, worktreeDir, name string) {
	t.Helper()
	gitDir := filepath.Join(mainDir, ".git", "worktrees", name)
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(mainDir, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeFileMkdir(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/feat\n")
	writeFileMkdir(t, filepath.Join(gitDir, "commondir"), "../..")
	if err := os.MkdirAll(worktreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktreeDir, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setupNestedWorktree(t *testing.T) (main, worktree, worktreeSrc string) {
	t.Helper()
	outer := filepath.Join(t.TempDir(), "outer")
	main = filepath.Join(outer, "main")
	worktree = filepath.Join(main, "worktrees", "feat")
	worktreeSrc = filepath.Join(worktree, "src")
	if err := os.MkdirAll(worktreeSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	linkWorktree(t, main, worktree, "feat")
	return main, worktree, worktreeSrc
}

func TestNestedWorktreeSkipsDuplicateContext(t *testing.T) {
	agentDir := t.TempDir()

	// The worktree's own context shadows the main repo's file.
	main, worktree, worktreeSrc := setupNestedWorktree(t)
	writeFileMkdir(t, filepath.Join(main, "AGENTS.md"), "main repo instructions")
	writeFileMkdir(t, filepath.Join(worktree, "AGENTS.md"), "worktree instructions")
	files := LoadProjectContextFiles(worktreeSrc, agentDir)
	if got := contextContents(files); len(got) != 1 || got[0] != "worktree instructions" {
		t.Fatalf("contents = %#v", got)
	}

	// Without a worktree copy the main repo's context is inherited.
	main, _, worktreeSrc = setupNestedWorktree(t)
	writeFileMkdir(t, filepath.Join(main, "AGENTS.md"), "main repo instructions")
	files = LoadProjectContextFiles(worktreeSrc, agentDir)
	if got := contextContents(files); len(got) != 1 || got[0] != "main repo instructions" {
		t.Fatalf("contents = %#v", got)
	}

	// Only the same filename is skipped.
	main, worktree, worktreeSrc = setupNestedWorktree(t)
	writeFileMkdir(t, filepath.Join(main, "CLAUDE.md"), "main repo instructions")
	writeFileMkdir(t, filepath.Join(worktree, "AGENTS.md"), "worktree instructions")
	files = LoadProjectContextFiles(worktreeSrc, agentDir)
	if got := contextContents(files); len(got) != 2 || got[0] != "main repo instructions" || got[1] != "worktree instructions" {
		t.Fatalf("contents = %#v", got)
	}

	// Ancestors above the main repo stay, with the duplicate dropped.
	outer := filepath.Dir(main)
	writeFileMkdir(t, filepath.Join(outer, "AGENTS.md"), "outer instructions")
	writeFileMkdir(t, filepath.Join(main, "AGENTS.md"), "main repo instructions")
	writeFileMkdir(t, filepath.Join(worktree, "AGENTS.md"), "worktree instructions")
	files = LoadProjectContextFiles(worktreeSrc, agentDir)
	if got := contextContents(files); len(got) != 2 || got[0] != "outer instructions" || got[1] != "worktree instructions" {
		t.Fatalf("contents = %#v", got)
	}
}

// v1.2.0 #10681: a worktree AGENTS.md that symlinks to the main repo's file
// must still load. Comparing the file's canonical path resolved the symlink to
// the shadowed path itself, so both copies were skipped and no context loaded.
func TestNestedWorktreeSymlinkedContextLoads(t *testing.T) {
	agentDir := t.TempDir()
	main, worktree, worktreeSrc := setupNestedWorktree(t)
	writeFileMkdir(t, filepath.Join(main, "AGENTS.md"), "main repo instructions")
	if err := os.Symlink(filepath.Join(main, "AGENTS.md"), filepath.Join(worktree, "AGENTS.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	files := LoadProjectContextFiles(worktreeSrc, agentDir)
	if got := contextContents(files); len(got) != 1 || got[0] != "main repo instructions" {
		t.Fatalf("contents = %#v", got)
	}
}

func TestNestedWorktreeBareLayoutKeepsContainerContext(t *testing.T) {
	agentDir := t.TempDir()
	proj := filepath.Join(t.TempDir(), "proj")
	bare := filepath.Join(proj, ".bare")
	worktree := filepath.Join(proj, "main")
	worktreeGitDir := filepath.Join(bare, "worktrees", "main")
	if err := os.MkdirAll(worktreeGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(bare, "HEAD"), "ref: refs/heads/main\n")
	writeFileMkdir(t, filepath.Join(worktreeGitDir, "HEAD"), "ref: refs/heads/main\n")
	writeFileMkdir(t, filepath.Join(worktreeGitDir, "commondir"), "../..")
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+worktreeGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(proj, "AGENTS.md"), "container instructions")
	writeFileMkdir(t, filepath.Join(worktree, "AGENTS.md"), "worktree instructions")

	files := LoadProjectContextFiles(worktree, agentDir)
	got := contextContents(files)
	if len(got) != 2 || got[0] != "container instructions" || got[1] != "worktree instructions" {
		t.Fatalf("contents = %#v", got)
	}
}

func TestSiblingWorktreeAndSubmoduleKeepAncestors(t *testing.T) {
	agentDir := t.TempDir()

	// A sibling worktree: the main repo is not an ancestor, so nothing is skipped.
	outer := filepath.Join(t.TempDir(), "outer")
	main := filepath.Join(outer, "main")
	sibling := filepath.Join(outer, "sib-feat")
	siblingSrc := filepath.Join(sibling, "src")
	if err := os.MkdirAll(main, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(siblingSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(outer, "AGENTS.md"), "outer instructions")
	writeFileMkdir(t, filepath.Join(sibling, "AGENTS.md"), "sibling worktree instructions")
	linkWorktree(t, main, sibling, "sib")
	files := LoadProjectContextFiles(siblingSrc, agentDir)
	if got := contextContents(files); len(got) != 2 || got[0] != "outer instructions" || got[1] != "sibling worktree instructions" {
		t.Fatalf("contents = %#v", got)
	}

	// A submodule's gitdir has no commondir, so the superproject's context stays.
	super := filepath.Join(t.TempDir(), "super")
	submodule := filepath.Join(super, "vendor", "lib")
	submoduleSrc := filepath.Join(submodule, "src")
	if err := os.MkdirAll(submoduleSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(super, "AGENTS.md"), "superproject instructions")
	writeFileMkdir(t, filepath.Join(submodule, "AGENTS.md"), "submodule instructions")
	subGitDir := filepath.Join(super, ".git", "modules", "vendor", "lib")
	if err := os.MkdirAll(subGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(subGitDir, "HEAD"), "ref: refs/heads/main\n")
	if err := os.WriteFile(filepath.Join(submodule, ".git"), []byte("gitdir: "+subGitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	files = LoadProjectContextFiles(submoduleSrc, agentDir)
	if got := contextContents(files); len(got) != 2 || got[0] != "superproject instructions" || got[1] != "submodule instructions" {
		t.Fatalf("contents = %#v", got)
	}
}

func TestOrdinaryRepoAndMissingGitdirClimbNormally(t *testing.T) {
	agentDir := t.TempDir()

	// An ordinary repository root does not stop the climb.
	outer := filepath.Join(t.TempDir(), "outer")
	repo := filepath.Join(outer, "repo")
	leaf := filepath.Join(repo, "src")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeFileMkdir(t, filepath.Join(outer, "AGENTS.md"), "outer instructions")
	writeFileMkdir(t, filepath.Join(repo, "AGENTS.md"), "repo instructions")
	writeFileMkdir(t, filepath.Join(leaf, "AGENTS.md"), "leaf instructions")
	files := LoadProjectContextFiles(leaf, agentDir)
	got := contextContents(files)
	if len(got) != 3 || got[0] != "outer instructions" || got[1] != "repo instructions" || got[2] != "leaf instructions" {
		t.Fatalf("contents = %#v", got)
	}

	// A dangling gitdir: target is ignored and the climb continues.
	corrupt := filepath.Join(t.TempDir(), "corrupt")
	src := filepath.Join(corrupt, "src")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corrupt, ".git"), []byte("gitdir: /nonexistent/path/worktrees/feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(corrupt, "AGENTS.md"), "repo instructions")
	writeFileMkdir(t, filepath.Join(src, "AGENTS.md"), "src instructions")
	files = LoadProjectContextFiles(src, agentDir)
	got = contextContents(files)
	if len(got) != 2 || got[0] != "repo instructions" || got[1] != "src instructions" {
		t.Fatalf("contents = %#v", got)
	}
}

func TestFindGitPathsRejectsUnreadableCommonDir(t *testing.T) {
	// Reference: pi v1.4.0 (4a080252), footer-data-provider.ts catches a
	// commondir read error and returns null for the whole git-path lookup.
	main := filepath.Join(t.TempDir(), "main")
	worktree := filepath.Join(main, "worktree")
	gitDir := filepath.Join(main, ".git", "worktrees", "feat")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(main, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeFileMkdir(t, filepath.Join(gitDir, "HEAD"), "ref: refs/heads/feat\n")
	if err := os.Mkdir(filepath.Join(gitDir, "commondir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if paths := FindGitPaths(worktree); paths != nil {
		t.Fatalf("malformed commondir returned git paths: %+v", paths)
	}
}

func TestFindGitPaths(t *testing.T) {
	// An ordinary repository: .git is a directory with HEAD.
	repo := filepath.Join(t.TempDir(), "repo")
	leaf := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	// HEAD is required: a .git directory without it is not a repository.
	writeFileMkdir(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	paths := FindGitPaths(leaf)
	if paths == nil {
		t.Fatal("expected git paths")
	}
	if paths.RepoDir != repo || paths.CommonGitDir != filepath.Join(repo, ".git") ||
		paths.HeadPath != filepath.Join(repo, ".git", "HEAD") {
		t.Fatalf("paths = %+v", paths)
	}
	if FindGitPaths(t.TempDir()) != nil {
		t.Fatal("a directory without git metadata must return nil")
	}

	// A worktree: the .git file's gitdir resolves through commondir.
	main, worktree, worktreeSrc := setupNestedWorktree(t)
	paths = FindGitPaths(worktreeSrc)
	if paths == nil || paths.RepoDir != worktree {
		t.Fatalf("paths = %+v", paths)
	}
	if paths.CommonGitDir != filepath.Join(main, ".git") {
		t.Fatalf("commonGitDir = %s", paths.CommonGitDir)
	}
	// Without a worktree context file nothing is shadowed.
	if got := FindShadowedContextFile(worktreeSrc); got != nil {
		t.Fatalf("shadowed = %v", got)
	}
	// The worktree's own context file shadows the main repo's same-named file.
	writeFileMkdir(t, filepath.Join(worktree, "AGENTS.md"), "worktree")
	shadowed := FindShadowedContextFile(worktreeSrc)
	if shadowed == nil || *shadowed != filepath.Join(main, "AGENTS.md") {
		t.Fatalf("shadowed = %v", shadowed)
	}
	// A sibling worktree has no shadowed file: the main repo is not an ancestor.
	sibling := filepath.Join(filepath.Dir(main), "sibling")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileMkdir(t, filepath.Join(sibling, "AGENTS.md"), "sibling")
	linkWorktree(t, main, sibling, "sib")
	if got := FindShadowedContextFile(sibling); got != nil {
		t.Fatalf("sibling shadowed = %v", got)
	}
}

// Reference: pi v1.10.0 (23b38e60d) footer-data-provider.ts findGitPaths reads
// the .git pointer and commondir with String.prototype.trim. JavaScript trim
// strips U+FEFF (BOM), which Go's strings.TrimSpace leaves in place.
func TestFindGitPathsTrimsLikeJavaScript(t *testing.T) {
	main, worktree, worktreeSrc := setupNestedWorktree(t)
	gitDir := filepath.Join(main, ".git", "worktrees", "feat")

	// A BOM before the gitdir prefix is whitespace to JS trim.
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("\uFEFFgitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := FindGitPaths(worktreeSrc)
	if paths == nil || paths.RepoDir != worktree || paths.CommonGitDir != filepath.Join(main, ".git") {
		t.Fatalf("BOM-prefixed .git paths = %+v", paths)
	}

	// A BOM after the prefix is trimmed from the gitdir path too.
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: \uFEFF"+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths = FindGitPaths(worktreeSrc)
	if paths == nil || paths.HeadPath != filepath.Join(gitDir, "HEAD") {
		t.Fatalf("BOM gitdir target paths = %+v", paths)
	}

	// commondir is trimmed with JS trim as well.
	if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("\uFEFF../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+gitDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths = FindGitPaths(worktreeSrc)
	if paths == nil || paths.CommonGitDir != filepath.Join(main, ".git") {
		t.Fatalf("BOM-prefixed commondir paths = %+v", paths)
	}
}

// TestBuildSystemPromptIncludesContextFiles pins the wiring the CLI boot
// uses: the global agent-dir context file and the workspace ancestor files
// land in the rendered system prompt (upstream agent-session._buildRuntime
// feeds resource-loader agentsFiles into the prompt options).
func TestBuildSystemPromptIncludesContextFiles(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	if err := os.MkdirAll(filepath.Join(agentDir, "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "AGENTS.md"), []byte("GLOBAL-CONTEXT-MARKER"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("WORKSPACE-CONTEXT-MARKER"), 0o644); err != nil {
		t.Fatal(err)
	}

	contextFiles := LoadProjectContextFiles(dir, agentDir)
	if len(contextFiles) != 2 {
		t.Fatalf("context files = %d, want 2", len(contextFiles))
	}
	prompt, err := BuildSystemPrompt(BuildSystemPromptOptions{
		Cwd: dir, ContextFiles: contextFiles, SelectedTools: []string{"read", "bash"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "GLOBAL-CONTEXT-MARKER") || !strings.Contains(prompt, "WORKSPACE-CONTEXT-MARKER") {
		t.Fatal("context file contents missing from the system prompt")
	}
}

// A context file that stats but cannot be read becomes a diagnostic instead of
// vanishing: the reference warns on stderr (resource-loader.ts:228), which a live
// TUI cannot take. A MISSING candidate stays silent, matching existsSync gating
// the reference's warning.
func TestLoadProjectContextFilesWithDiagnosticsReportsAnUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "agent")
	cwd := filepath.Join(dir, "repo")
	for _, d := range []string{agentDir, cwd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	unreadable := filepath.Join(cwd, "AGENTS.md")
	if err := os.WriteFile(unreadable, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Remove the read bit: Stat still succeeds, ReadFile fails.
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o644) })
	if _, err := os.ReadFile(unreadable); err == nil {
		t.Skip("running with privileges that ignore file permissions")
	}

	files, diagnostics := LoadProjectContextFilesWithDiagnostics(cwd, agentDir)
	if len(files) != 0 {
		t.Fatalf("files = %v, want none", files)
	}
	if len(diagnostics) != 1 {
		t.Fatalf("diagnostics = %v, want one", diagnostics)
	}
	if diagnostics[0].Type != "warning" || diagnostics[0].Path != unreadable {
		t.Fatalf("diagnostic = %+v, want a warning naming %s", diagnostics[0], unreadable)
	}
	if diagnostics[0].Message == "" {
		t.Fatal("diagnostic carries no message")
	}

	// The reference's loop (resource-loader.ts:215-232) warns and moves on, so an
	// unreadable AGENTS.md does not hide a readable CLAUDE.md beside it.
	if err := os.WriteFile(filepath.Join(cwd, "CLAUDE.md"), []byte("fallback"), 0o644); err != nil {
		t.Fatal(err)
	}
	files, diagnostics = LoadProjectContextFilesWithDiagnostics(cwd, agentDir)
	if len(files) != 1 || files[0].Content != "fallback" {
		t.Fatalf("files = %v, want the CLAUDE.md fallback", files)
	}
	if len(diagnostics) != 1 || diagnostics[0].Path != unreadable {
		t.Fatalf("diagnostics = %v, want the AGENTS.md warning", diagnostics)
	}
	if err := os.Remove(filepath.Join(cwd, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}

	// A directory with no context file at all reports nothing.
	empty := filepath.Join(dir, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, got := LoadProjectContextFilesWithDiagnostics(empty, agentDir); len(got) != 0 {
		t.Fatalf("diagnostics for a clean tree = %v, want none", got)
	}
}

// pi v1.10.0 ef78485a9 (core/resource-loader.ts loadProjectContextFiles):
// context files dedupe by the resource path key, so the same file reached
// through a symlink is injected once and the first spelling is still the one
// displayed.
func TestLoadProjectContextFilesDedupesTheSameFileThroughDifferentPaths(t *testing.T) {
	t.Run("agent dir symlink to an ancestor", func(t *testing.T) {
		tempDir := t.TempDir()
		sharedDir := filepath.Join(tempDir, "shared")
		projectDir := filepath.Join(sharedDir, "project")
		linkedAgentDir := filepath.Join(tempDir, "linked-agent")
		if err := os.MkdirAll(projectDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFileMkdir(t, filepath.Join(sharedDir, "AGENTS.md"), "shared instructions")
		if err := os.Symlink(sharedDir, linkedAgentDir); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		files := LoadProjectContextFiles(projectDir, linkedAgentDir)
		if got := contextContents(files); len(got) != 1 || got[0] != "shared instructions" {
			t.Fatalf("contents = %#v", got)
		}
		if want := filepath.Join(linkedAgentDir, "AGENTS.md"); files[0].Path != want {
			t.Fatalf("path = %s, want %s", files[0].Path, want)
		}
	})

	t.Run("ancestor symlink to the global file", func(t *testing.T) {
		tempDir := t.TempDir()
		agentDir := filepath.Join(tempDir, "agent")
		cwd := filepath.Join(tempDir, "project")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFileMkdir(t, filepath.Join(agentDir, "AGENTS.md"), "global instructions")
		if err := os.Symlink(filepath.Join(agentDir, "AGENTS.md"), filepath.Join(cwd, "AGENTS.md")); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		files := LoadProjectContextFiles(cwd, agentDir)
		if got := contextContents(files); len(got) != 1 || got[0] != "global instructions" {
			t.Fatalf("contents = %#v", got)
		}
		if want := filepath.Join(agentDir, "AGENTS.md"); files[0].Path != want {
			t.Fatalf("path = %s, want %s", files[0].Path, want)
		}
	})

	t.Run("distinct files with the same content", func(t *testing.T) {
		tempDir := t.TempDir()
		agentDir := filepath.Join(tempDir, "agent")
		cwd := filepath.Join(tempDir, "project")
		if err := os.MkdirAll(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFileMkdir(t, filepath.Join(agentDir, "AGENTS.md"), "same instructions")
		writeFileMkdir(t, filepath.Join(cwd, "AGENTS.md"), "same instructions")
		files := LoadProjectContextFiles(cwd, agentDir)
		want := []string{filepath.Join(agentDir, "AGENTS.md"), filepath.Join(cwd, "AGENTS.md")}
		if len(files) != len(want) {
			t.Fatalf("files = %#v", files)
		}
		for index, path := range want {
			if files[index].Path != path {
				t.Fatalf("files = %#v, want paths %#v", files, want)
			}
		}
	})
}
