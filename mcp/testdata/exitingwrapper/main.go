// exitingwrapper is the Go port of packages/mcp/test/fixtures/
// exiting-wrapper-server.mjs (pi v1.10.0): it starts a helper with pipes of
// its own (none of the server's), reports the helper's pid on stderr, and
// exits while the helper keeps running.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "helper" {
		// Outlives the server; the transport's group SIGTERM must reach it.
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
	// None of the server's stdio (upstream stdio: "ignore"): the server's
	// pipes close with the server, so its close does not wait on the helper.
	helper.Stdin, helper.Stdout, helper.Stderr = nil, nil, nil
	if err := helper.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "helper %d\n", helper.Process.Pid)
	// Exit on its own, before any transport close (upstream helper.unref() and
	// setTimeout(() => process.exit(0), 50)).
	time.Sleep(50 * time.Millisecond)
	os.Exit(0)
}
