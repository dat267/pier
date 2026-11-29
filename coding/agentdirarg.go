package coding

import (
	"errors"
	"os"
	"path/filepath"
)

// ApplyAgentDirArg takes `--agent-dir <dir>` out of the arguments and sets
// PI_CODING_AGENT_DIR to it as an absolute path, so the resume command pi
// reports does not depend on the directory it runs in. The last flag wins and
// arguments after `--` are messages (cli/agent-dir-arg.ts, pi v1.7.0).
func ApplyAgentDirArg(args []string) ([]string, error) {
	rest := make([]string, 0, len(args))
	agentDir := ""
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--" {
			rest = append(rest, args[index:]...)
			break
		}
		if arg != "--agent-dir" {
			rest = append(rest, arg)
			continue
		}
		index++
		if index >= len(args) || args[index] == "" {
			return nil, errors.New("--agent-dir requires a directory")
		}
		agentDir = args[index]
	}
	if agentDir != "" {
		absolute, err := filepath.Abs(NormalizePath(agentDir, PathInputOptions{}))
		if err != nil {
			return nil, err
		}
		_ = os.Setenv("PI_CODING_AGENT_DIR", absolute)
	}
	return rest, nil
}

// UsesDefaultAgentDir is true unless `--agent-dir` or PI_CODING_AGENT_DIR moved
// the agent config directory away from ~/.pi/agent (config.ts, pi v1.7.0).
func UsesDefaultAgentDir() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return os.Getenv("PI_CODING_AGENT_DIR") == ""
	}
	return filepath.Clean(GetAgentDir()) == filepath.Join(home, ConfigDirName, "agent")
}
