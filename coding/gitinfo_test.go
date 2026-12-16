package coding

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// Round 117 tests: git metadata discovery, branch resolution, and deprecation
// warnings.

// footer-data-provider.ts reads HEAD as UTF-8 text before parsing the branch.
func TestFooterDataProviderReplacesMalformedUTF8InHEAD(t *testing.T) {
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), append([]byte("ref: refs/heads/feature-"), 0xff, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewFooterDataProvider(repo, FooterDataProviderOptions{DisableWatch: true})
	branch, ok := provider.GetGitBranch()
	if !ok || branch != "feature-\uFFFD" {
		t.Fatalf("branch = %q, %v; want replacement-decoded branch", branch, ok)
	}
}

// pi v1.4.0 packages/coding-agent/src/core/footer-data-provider.ts notifies
// when a previously resolved null branch changes to a branch name.
func TestFooterDataProviderNotifiesWhenBranchReturnsAfterHEADReadFailure(t *testing.T) {
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	head := filepath.Join(gitDir, "HEAD")
	if err := os.WriteFile(head, []byte("ref: refs/heads/one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	provider := NewFooterDataProvider(repo, FooterDataProviderOptions{DisableWatch: true})
	defer provider.Dispose()
	if branch, ok := provider.GetGitBranch(); !ok || branch != "one" {
		t.Fatalf("initial branch = %q, %v; want one", branch, ok)
	}

	changes := 0
	provider.OnBranchChange(func() { changes++ })
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	provider.Refresh()
	if err := os.WriteFile(head, []byte("ref: refs/heads/two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	provider.Refresh()
	if changes != 2 {
		t.Fatalf("branch change notifications = %d, want 2 (missing HEAD and recovery)", changes)
	}
}

// footer-data-provider.ts requests UTF-8 decoding for git's branch output.
func TestResolveGitBranchReplacesMalformedUTF8(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX git test stub")
	}
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "git")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf 'feature-\\377\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got := ResolveGitBranch(t.TempDir()); got != "feature-\uFFFD" {
		t.Fatalf("branch = %q; want replacement-decoded name", got)
	}
}

func TestResolveGitBranch(t *testing.T) {
	if _, err := execLookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := t.TempDir()
	run := func(args ...string) {
		command := exec.Command("git", args...)
		command.Dir = repo
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	run("init", "-q", "-b", "main", ".")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "init")

	if branch := ResolveGitBranch(repo); branch != "main" {
		t.Fatalf("branch = %q", branch)
	}

	// Detached HEAD resolves to empty.
	run("checkout", "-q", "--detach", "HEAD")
	if branch := ResolveGitBranch(repo); branch != "" {
		t.Fatalf("branch = %q", branch)
	}

	// A non-repository directory resolves to empty.
	if branch := ResolveGitBranch(t.TempDir()); branch != "" {
		t.Fatalf("branch = %q", branch)
	}
}

func TestWarnDeprecation(t *testing.T) {
	WarnDeprecation("old thing")
	WarnDeprecation("old thing") // deduplicated
	WarnDeprecation("other thing")
	if warnings := TakeDeprecationWarnings(); !slices.Equal(warnings, []string{"old thing", "other thing"}) {
		t.Fatalf("warnings = %v", warnings)
	}
	// After the take, the state is cleared and warnings emit again.
	WarnDeprecation("old thing")
	if warnings := TakeDeprecationWarnings(); len(warnings) != 1 || warnings[0] != "old thing" {
		t.Fatalf("warnings = %v", warnings)
	} else {
		TakeDeprecationWarnings()
	}
}

// execLookPath reports whether a command is on the PATH.
func execLookPath(name string) (string, error) { return exec.LookPath(name) }

// HEAD is trimmed with String.prototype.trim at footer-data-provider.ts:242,
// which strips U+FEFF and keeps U+0085; strings.TrimSpace disagrees on both, so
// a NEL-prefixed HEAD reported a branch where the reference reports detached and
// a BOM-suffixed one kept the BOM in the branch name (D724).
func TestFooterDataProviderTrimsHEALLikeStringTrim(t *testing.T) {
	cases := []struct{ name, head, want string }{
		// U+0085 is not JS whitespace: the "ref: refs/heads/" prefix fails and
		// resolveBranchWithGitSync's fallback reports a detached HEAD.
		{"nel prefix", "\u0085ref: refs/heads/main", "detached"},
		// A trailing NEL stays part of the branch name.
		{"nel suffix", "ref: refs/heads/main\u0085", "main\u0085"},
		// U+FEFF is JS whitespace: stripped at either end.
		{"bom prefix", "\uFEFFref: refs/heads/main", "main"},
		{"bom suffix", "ref: refs/heads/main\uFEFF", "main"},
		// Both are ordinary for a plain LF-terminated file.
		{"newline", "ref: refs/heads/main\n", "main"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := t.TempDir()
			gitDir := filepath.Join(repo, ".git")
			if err := os.MkdirAll(gitDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte(c.head), 0o600); err != nil {
				t.Fatal(err)
			}
			provider := NewFooterDataProvider(repo, FooterDataProviderOptions{DisableWatch: true})
			defer provider.Dispose()
			branch, ok := provider.GetGitBranch()
			if !ok || branch != c.want {
				t.Fatalf("branch = %q, %v; want %q", branch, ok, c.want)
			}
		})
	}
}

// ResolveGitBranch mirrors the reference's `result.stdout.trim()`
// (footer-data-provider.ts:57), so a trailing BOM is stripped and a NEL kept. A
// git stub writes both, since a real repository cannot name a branch either way.
func TestResolveGitBranchUsesStringTrim(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX git test stub")
	}
	for _, c := range []struct{ name, output, want string }{
		{"trailing BOM is JavaScript whitespace", "main\357\273\277\n", "main"},
		{"trailing NEL is not", "main\302\205\n", "main\u0085"},
		{"plain", "main\n", "main"},
	} {
		t.Run(c.name, func(t *testing.T) {
			stubDir := t.TempDir()
			stub := filepath.Join(stubDir, "git")
			if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '"+c.output+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
			if got := ResolveGitBranch(t.TempDir()); got != c.want {
				t.Fatalf("branch = %q, want %q", got, c.want)
			}
		})
	}
}
