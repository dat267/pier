package coding

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// ensurePrivateDirectory creates or hardens a directory for global agent data.
func ensurePrivateDirectory(path string) error {
	clean := filepath.Clean(path)
	if clean == "." || clean == ".." || (filepath.IsAbs(clean) && filepath.Dir(clean) == clean) {
		return fmt.Errorf("refusing to restrict permissions on %q", path)
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to restrict symlink %q", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to restrict non-directory %q", path)
	}
	return os.Chmod(path, 0o700)
}

// writePrivateFile creates or replaces private user data with owner-only mode.
func writePrivateFile(path string, data []byte) error {
	return replaceFileAtomically(path, data, 0o600)
}

// WritePrivateFile creates or replaces private user data with owner-only mode.
// It is exported for the interactive package's export writer, which had its own
// copy of the same logic.
func WritePrivateFile(path string, data []byte) error { return writePrivateFile(path, data) }

// ReplaceFileAtomically publishes data at path by renaming a fully written temp
// file into place, so a failed write leaves the previous content readable. mode
// has os.WriteFile's meaning (D454).
func ReplaceFileAtomically(path string, data []byte, mode os.FileMode) error {
	return replaceFileAtomically(path, data, mode)
}

// replaceFileAtomically writes data to a new file beside path, flushes it, and
// renames it over the target, so a failed or interrupted write leaves the
// previous content readable. Upstream truncates the target in place
// (`writeFileSync`), which is why a full disk during a session rewrite loses the
// transcript; see D454.
//
// mode has os.WriteFile's meaning: it applies when the new file is created, so
// the umask still decides the result. A directory that forbids creating the temp
// file fails the write rather than falling back to a destructive in-place
// overwrite: the caller can retry once there is room, but the previous content
// cannot be recovered.
func replaceFileAtomically(path string, data []byte, mode os.FileMode) error {
	return replaceFileAtomicallyWith(path, mode, func(w io.Writer) error {
		written, err := w.Write(data)
		if err == nil && written != len(data) {
			err = io.ErrShortWrite
		}
		return err
	})
}

// WritePrivateFileStream creates or replaces private user data with
// owner-only mode, streaming the content instead of taking it as one slice. A
// large export must not hold its document in memory just to rename it into place
// (D489).
func WritePrivateFileStream(path string, write func(io.Writer) error) error {
	return replaceFileAtomicallyWith(path, 0o600, write)
}

// replaceFileAtomicallyWith is replaceFileAtomically for content produced by a
// callback, so the bytes go from the producer to the temp file.
func replaceFileAtomicallyWith(path string, mode os.FileMode, write func(io.Writer) error) error {
	path = resolveWriteTarget(path)
	dir := filepath.Dir(path)
	var temp *os.File
	var err error
	for attempt := 0; ; attempt++ {
		var suffix [8]byte
		if _, err = rand.Read(suffix[:]); err != nil {
			return err
		}
		tempPath := filepath.Join(dir, ".pi-replace-"+hex.EncodeToString(suffix[:])+".tmp")
		temp, err = os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || attempt == 4 {
			return err
		}
	}
	tempPath := temp.Name()
	writeErr := write(temp)
	if writeErr == nil {
		// Sync the data before the rename publishes it, so a crash cannot leave the
		// target naming a file whose bytes are still only in the page cache. This is
		// not full power-loss durability: the rename itself is made durable by
		// fsync-ing the parent directory afterwards, which this path does not do
		// (neither does upstream's writeFileSync, which syncs nothing).
		writeErr = temp.Sync()
	}
	if closeErr := temp.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		_ = os.Remove(tempPath)
		return writeErr
	}
	if err := os.Rename(tempPath, path); err != nil {
		_ = os.Remove(tempPath)
		return err
	}
	return nil
}

// resolveWriteTarget follows a symlink at path so the rename replaces the file
// it points to rather than the link itself. Upstream's writeFileSync writes
// through a link and leaves it in place, which dotfile managers rely on for
// settings.json and mcp.json. A dangling link resolves one hop, so the write
// creates the missing target; any other failure keeps the path as given.
func resolveWriteTarget(path string) string {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	link, err := os.Readlink(path)
	if err != nil {
		return path
	}
	if !filepath.IsAbs(link) {
		link = filepath.Join(filepath.Dir(path), link)
	}
	return link
}
