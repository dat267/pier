package coding

import (
	"os"
	"slices"
	"testing"
)

// pi v1.7.0 cli/agent-dir-arg.ts: --agent-dir sets PI_CODING_AGENT_DIR, the last
// flag wins, and arguments after `--` are messages.
func TestApplyAgentDirArg(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	dir := t.TempDir()
	rest, err := ApplyAgentDirArg([]string{"-p", "--agent-dir", "/nowhere", "--agent-dir", dir, "hi", "--", "--agent-dir", "x"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"-p", "hi", "--", "--agent-dir", "x"}; !slices.Equal(rest, want) {
		t.Fatalf("rest = %v, want %v", rest, want)
	}
	if got := os.Getenv("PI_CODING_AGENT_DIR"); got != dir {
		t.Fatalf("PI_CODING_AGENT_DIR = %q, want %q", got, dir)
	}
	if UsesDefaultAgentDir() {
		t.Fatal("a temp dir is not the default agent dir")
	}
	if _, err := ApplyAgentDirArg([]string{"--agent-dir"}); err == nil {
		t.Fatal("a missing directory must be an error")
	}
}
