//go:build unix

package coding

import (
	"os"

	"golang.org/x/sys/unix"
)

// checkFileAccess mirrors upstream fs.access(path, R_OK | W_OK) in edit.ts.
func checkFileAccess(path string) error {
	if err := unix.Access(path, unix.R_OK|unix.W_OK); err != nil {
		return &os.PathError{Op: "access", Path: path, Err: err}
	}
	return nil
}

// checkReadAccess mirrors upstream fs.access(path, R_OK) in read.ts.
func checkReadAccess(path string) error {
	if err := unix.Access(path, unix.R_OK); err != nil {
		return &os.PathError{Op: "access", Path: path, Err: err}
	}
	return nil
}
