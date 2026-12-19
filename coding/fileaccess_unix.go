//go:build unix

package coding

import "golang.org/x/sys/unix"

// checkFileAccess mirrors upstream fs.access(path, R_OK | W_OK) in edit.ts.
func checkFileAccess(path string) error {
	return unix.Access(path, unix.R_OK|unix.W_OK)
}
