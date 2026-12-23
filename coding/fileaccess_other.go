//go:build !unix

package coding

import "os"

// checkFileAccess mirrors upstream fs.access(path, R_OK | W_OK) in edit.ts.
func checkFileAccess(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return nil
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return file.Close()
}

// checkReadAccess mirrors upstream fs.access(path, R_OK) in read.ts.
func checkReadAccess(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return file.Close()
}
