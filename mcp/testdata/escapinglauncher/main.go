// escapinglauncher is the Go port of packages/mcp/test/fixtures/
// escaping-launcher-server.mjs (pi v1.10.0): a launcher that hands its stdout
// and stderr to a helper outside its process group, then exits when stdin
// closes. No kill reaches the helper, so it keeps the transport's pipes open.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "helper" {
		for {
			time.Sleep(time.Hour)
		}
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	helper := exec.Command(self, "helper")
	// The helper owns the server's stdout and stderr (upstream
	// stdio: ["ignore", "inherit", "inherit"]).
	helper.Stdout = os.Stdout
	helper.Stderr = os.Stderr
	detachHelper(helper)
	if err := helper.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "helper %d\n", helper.Process.Pid)
	// Exit when the transport closes stdin (upstream process.stdin "end").
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}
