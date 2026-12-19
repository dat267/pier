package coding

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/dat267/pier/ai"
)

// Port of the context-file discovery in core/resource-loader.ts and the git
// path discovery it depends on from core/footer-data-provider.ts.

// GitPaths are the git metadata paths for a repository or linked worktree.
type GitPaths struct {
	RepoDir      string
	CommonGitDir string
	HeadPath     string
}

// FindGitPaths walks up from cwd looking for git metadata, handling both
// regular repositories (.git is a directory) and linked worktrees (.git is a
// file with a gitdir: pointer).
func FindGitPaths(cwd string) *GitPaths {
	dir := cwd
	for {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			if info.Mode().IsRegular() {
				content, err := os.ReadFile(gitPath)
				if err != nil {
					return nil
				}
				trimmed := ai.JSTrim(DecodeUTF8WithReplacement(content))
				if after, ok := strings.CutPrefix(trimmed, "gitdir: "); ok {
					gitDir := resolveFrom(dir, ai.JSTrim(after))
					headPath := filepath.Join(gitDir, "HEAD")
					if !PathExists(headPath) {
						return nil
					}
					commonGitDir := gitDir
					commonDirPath := filepath.Join(gitDir, "commondir")
					if _, err := os.Stat(commonDirPath); err == nil {
						content, err := os.ReadFile(commonDirPath)
						if err != nil {
							return nil
						}
						commonGitDir = resolveFrom(gitDir, ai.JSTrim(DecodeUTF8WithReplacement(content)))
					}
					return &GitPaths{RepoDir: dir, CommonGitDir: commonGitDir, HeadPath: headPath}
				}
			} else if info.IsDir() {
				headPath := filepath.Join(gitPath, "HEAD")
				if !PathExists(headPath) {
					return nil
				}
				return &GitPaths{RepoDir: dir, CommonGitDir: gitPath, HeadPath: headPath}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// resolveFrom resolves a possibly relative path against a base directory.
func resolveFrom(baseDir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(baseDir, path))
}

// contextFileCandidates are the context filenames in preference order.
var contextFileCandidates = []string{"AGENTS.override.md", "AGENTS.md", "AGENTS.MD", "CLAUDE.md", "CLAUDE.MD"}

// LoadContextFileFromDir returns the preferred context file in one directory,
// or nil (upstream loadContextFileFromDir). Directories that merely share a
// candidate name are skipped.
func LoadContextFileFromDir(dir string) *ContextFile {
	file, _ := loadContextFileFromDirWithDiagnostics(dir)
	return file
}

// loadContextFileFromDirWithDiagnostics is LoadContextFileFromDir reporting a
// read failure. The reference warns on stderr (`Warning: Could not read <path>`,
// resource-loader.ts:228); the port reports it as a diagnostic instead, so the
// caller can surface it without writing through a live TUI frame. A Stat
// failure stays silent: a missing candidate is the normal case, and the
// reference does not warn for one either (existsSync gates its warning).
// Like the reference's loop, an unreadable candidate does not end the search:
// the next candidate (CLAUDE.md after an unreadable AGENTS.md) still loads, and
// every failure is reported.
func loadContextFileFromDirWithDiagnostics(dir string) (*ContextFile, []ResourceDiagnostic) {
	var diagnostics []ResourceDiagnostic
	for _, filename := range contextFileCandidates {
		filePath := filepath.Join(dir, filename)
		info, err := os.Stat(filePath)
		if err != nil {
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		content, err := os.ReadFile(filePath)
		if err != nil {
			diagnostics = append(diagnostics, ResourceDiagnostic{Type: "warning", Message: err.Error(), Path: filePath})
			continue
		}
		return &ContextFile{Path: filePath, Content: StripBom(DecodeUTF8WithReplacement(content))}, diagnostics
	}
	return nil, diagnostics
}

// FindShadowedContextFile returns the main repository's context file that a
// nested linked worktree's own copy shadows, or nil.
//
// Both files occupy the same logical repository scope, so loading both would
// apply that context twice. The result is canonicalized because git writes the
// worktree's gitdir target in realpath form while cwd may still be a symlink
// (macOS /tmp -> /private/tmp).
func FindShadowedContextFile(cwd string) *string {
	gitPaths := FindGitPaths(cwd)
	if gitPaths == nil {
		return nil
	}
	commonGitDir := CanonicalizePath(gitPaths.CommonGitDir)
	worktreeRoot := CanonicalizePath(gitPaths.RepoDir)
	mainRepoRoot := filepath.Dir(commonGitDir)
	// False for an ordinary repository, where the two are the same directory,
	// and for a sibling worktree, whose main repo is not an ancestor.
	if !IsPathWithin(mainRepoRoot, worktreeRoot) || PathsEqual(worktreeRoot, mainRepoRoot) {
		return nil
	}
	// dirname of the common git dir is the main worktree root only when that
	// directory is itself checked out from the same repository. In a bare
	// layout it merely holds the bare git dir, and a submodule's gitdir has no
	// commondir, so it lands under .git/modules.
	if !PathsEqual(CanonicalizePath(filepath.Join(mainRepoRoot, ".git")), commonGitDir) {
		return nil
	}
	worktreeContextFile := LoadContextFileFromDir(worktreeRoot)
	if worktreeContextFile == nil {
		return nil
	}
	shadowed := filepath.Join(mainRepoRoot, filepath.Base(worktreeContextFile.Path))
	return &shadowed
}

// LoadProjectContextFiles collects the global agent context file followed by
// the ancestor context files from the outermost directory to cwd (upstream
// loadProjectContextFiles).
func LoadProjectContextFiles(cwd, agentDir string) []ContextFile {
	files, _ := LoadProjectContextFilesWithDiagnostics(cwd, agentDir)
	return files
}

// LoadProjectContextFilesWithDiagnostics is LoadProjectContextFiles reporting a
// context file that could not be read. The reference prints a stderr warning at
// that point (resource-loader.ts:228); the port collects it instead so a live
// TUI can show it in the resource-diagnostics section (see TODO.md).
func LoadProjectContextFilesWithDiagnostics(cwd, agentDir string) ([]ContextFile, []ResourceDiagnostic) {
	resolvedCwd := ResolvePath(cwd, ".", PathInputOptions{})
	resolvedAgentDir := ResolvePath(agentDir, ".", PathInputOptions{})

	var contextFiles []ContextFile
	var diagnostics []ResourceDiagnostic
	seenPaths := map[string]bool{}

	globalContext, globalDiagnostics := loadContextFileFromDirWithDiagnostics(resolvedAgentDir)
	diagnostics = append(diagnostics, globalDiagnostics...)
	if globalContext != nil {
		contextFiles = append(contextFiles, *globalContext)
		seenPaths[ResourcePathKey(globalContext.Path)] = true
	}

	var ancestorContextFiles []ContextFile
	shadowedContextFile := FindShadowedContextFile(resolvedCwd)
	currentDir := resolvedCwd

	for {
		contextFile, dirDiagnostics := loadContextFileFromDirWithDiagnostics(currentDir)
		diagnostics = append(diagnostics, dirDiagnostics...)
		// Compare the directory's real path, not the file's: a worktree
		// AGENTS.md that symlinks to the main repo's file resolves to the
		// shadowed path itself.
		isShadowed := shadowedContextFile != nil && contextFile != nil &&
			PathsEqual(filepath.Join(CanonicalizePath(currentDir), filepath.Base(contextFile.Path)), *shadowedContextFile)
		if contextFile != nil && !isShadowed {
			pathKey := ResourcePathKey(contextFile.Path)
			if !seenPaths[pathKey] {
				ancestorContextFiles = append([]ContextFile{*contextFile}, ancestorContextFiles...)
				seenPaths[pathKey] = true
			}
		}

		parentDir := filepath.Dir(currentDir)
		if parentDir == currentDir {
			break
		}
		currentDir = parentDir
	}

	return append(contextFiles, ancestorContextFiles...), diagnostics
}
