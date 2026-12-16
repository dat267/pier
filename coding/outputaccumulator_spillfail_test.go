package coding

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOutputAccumulatorDropsAFailedSpill pins: when the temp file that
// holds oversized output cannot be written, the result must not claim a
// full-output file. Publishing the path before the data is durable, and
// dropping the write error at every call site, told the model to read a partial
// file as the complete output.
//
// The failure is injected through the accumulator's write seam so it needs no
// full filesystem (ENOSPC on a tmpfs is the real case, D161).
func TestOutputAccumulatorDropsAFailedSpill(t *testing.T) {
	spillErr := errors.New("no space left on device")
	cases := []struct {
		name string
		// failAt is the 1-based spill write that fails: 1 is the buffered
		// backlog, 2 the next streamed chunk.
		failAt int
	}{
		{name: "buffered backlog", failAt: 1},
		{name: "streamed chunk", failAt: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tempDir := t.TempDir()
			t.Setenv("TMPDIR", tempDir)

			accumulator := NewOutputAccumulator(2, 16, "pi-output")
			writes := 0
			accumulator.spillWrite = func(file *os.File, data []byte) error {
				writes++
				if writes == tc.failAt {
					return spillErr
				}
				_, err := file.Write(data)
				return err
			}

			// The first chunk is buffered; the rest cross the limit and force
			// the spill, which is where the injected failure lands.
			var appendErr error
			for _, chunk := range []string{"line one\n", "line two\n", "line three\n", "line four\n"} {
				if err := accumulator.Append([]byte(chunk)); err != nil {
					appendErr = err
				}
			}
			accumulator.Finish()
			snapshot := accumulator.Snapshot(true)
			_ = accumulator.CloseTempFile()

			if appendErr != nil && !errors.Is(appendErr, spillErr) {
				t.Fatalf("Append error = %v, want nil or the spill error", appendErr)
			}
			if snapshot.FullOutputPath != "" {
				t.Errorf("the result advertises %q after a failed spill; the model would read a partial file as the full output",
					snapshot.FullOutputPath)
			}
			if !snapshot.Truncation.Truncated {
				t.Errorf("the output crossed the limits, so it must still report truncation: %+v", snapshot.Truncation)
			}
			entries, err := os.ReadDir(tempDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), ".log") {
					t.Errorf("a failed spill left %q behind; it is scratch nobody can read", entry.Name())
				}
			}
		})
	}
}

// TestBashExecutorDropsAFailedSpill covers the same root cause in the executor
// that streams a shell command's output: it already recorded a failed spill
// write in tempErr and then ignored it, so the result still named a partial
// file.
func TestBashExecutorDropsAFailedSpill(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)

	previousWrite := tempOutputWriteString
	tempOutputWriteString = func(file *os.File, text string) (int, error) {
		return 0, errors.New("no space left on device")
	}
	defer func() { tempOutputWriteString = previousWrite }()

	zero := 0
	result, err := ExecuteBashWithOperations(context.Background(), "cmd", "/tmp",
		&scriptedOps{chunks: []string{jsRepeatString("z", DefaultMaxBytes+64)}, exitCode: &zero},
		&BashExecutorOptions{})
	if err != nil {
		t.Fatalf("ExecuteBashWithOperations: %v", err)
	}
	if result.FullOutputPath != "" {
		t.Errorf("the result advertises %q after a failed spill; the model would read a partial file as the full output",
			result.FullOutputPath)
	}
	if !result.Truncated {
		t.Errorf("the output crossed the limit, so it must still report truncation")
	}
	// pi v1.7.0 bash-executor.ts reports why the file is missing.
	if result.FullOutputError != "no space left on device" {
		t.Errorf("FullOutputError = %q, want the write failure", result.FullOutputError)
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".log") {
			t.Errorf("a failed spill left %q behind; it is scratch nobody can read", entry.Name())
		}
	}
}

// TestBashExecutorReportsADiscardedRollingChunk covers `truncated` for output
// the rolling buffer dropped. The reference sets `discardedOutput` inside the
// rolling loop and returns `truncated: discardedOutput ||
// truncationResult.truncated`; the port reported only the tail truncation, so a
// run that dropped early chunks and kept a short suffix said it was complete.
// A custom BashOperations backend (the interface exists for remote execution)
// can emit chunks larger than the local 32 KiB read buffer.
func TestBashExecutorReportsADiscardedRollingChunk(t *testing.T) {
	big := make([]byte, 150*1024)
	for index := range big {
		big[index] = 'x'
	}
	zero := 0
	result, err := ExecuteBashWithOperations(context.Background(), "cmd", "/tmp",
		&scriptedOps{chunks: []string{string(big), "hi"}, exitCode: &zero},
		&BashExecutorOptions{})
	if err != nil {
		t.Fatalf("ExecuteBashWithOperations: %v", err)
	}
	if result.Output != "hi" {
		t.Fatalf("output = %q, want the survivor of the rolling buffer", result.Output)
	}
	if !result.Truncated {
		t.Error("150 KiB was discarded, so the result must report truncation")
	}
}

// TestBashExecutorReportsAFailedSpillCreate pins D773. The write-failure path
// above latches its error through `abandonTempFile`, but the *create* failure on
// the tail-truncation-only path did not: `finish` calls `_ = ensureTempFile()`
// for output truncated by line count whose raw bytes never crossed the spill
// threshold, so the returned error was discarded and `tempErr` stayed nil. The
// reference reports it (core/tools/bash.ts:378-382, `Could not save the full
// output: ${file.error}`), and every port consumer renders FullOutputError
// (tools_bash.go:861, converttollm.go:119, toolrenderer_bash.go:115).
func TestBashExecutorReportsAFailedSpillCreate(t *testing.T) {
	base := t.TempDir()
	// A TMPDIR that does not exist makes createActiveTempOutput fail with ENOENT,
	// the way an unwritable or missing temp directory does in practice.
	t.Setenv("TMPDIR", filepath.Join(base, "missing"))

	// 2001 short lines: truncated by DefaultMaxLines while the raw bytes (4 KB)
	// stay far below DefaultMaxBytes, so the spill is attempted only in finish.
	body := jsRepeatString("x\n", DefaultMaxLines+1)
	zero := 0
	result, err := ExecuteBashWithOperations(context.Background(), "cmd", base,
		&scriptedOps{chunks: []string{body}, exitCode: &zero},
		&BashExecutorOptions{})
	if err != nil {
		t.Fatalf("ExecuteBashWithOperations: %v", err)
	}
	if !result.Truncated {
		t.Fatal("the output crossed the line limit, so it must report truncation")
	}
	if result.FullOutputPath != "" {
		t.Errorf("the result advertises %q after a failed create", result.FullOutputPath)
	}
	if result.FullOutputError == "" {
		t.Error("FullOutputError is empty after the spill could not be created; " +
			"the model is told the output was saved when no file exists")
	}
}

// TestOutputAccumulatorLatchesAFailedSpillCreate pins the create-failure half for
// every caller of ensureTempFileLocked. D773 latched the *write* failure and the
// create failure reached from finish(); a create failure reached from Append or
// from Snapshot(persistIfTruncated) returned the error to a caller that discards
// it (`_ = o.ensureTempFileLocked()`), so spillErr stayed nil, FullOutputPath
// stayed empty and FullOutputError stayed empty: the model is told nothing went
// wrong while no full-output file exists (core/tools/bash.ts:378-382, D809).
func TestOutputAccumulatorLatchesAFailedSpillCreate(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))

	// Append crosses the byte limit, so it is the first caller to attempt the
	// spill; the reader goroutine discards its error.
	accumulator := NewOutputAccumulator(0, 16, "zz")
	_ = accumulator.Append([]byte("0123456789abcdef0123456789abcdef"))
	snapshot := accumulator.Snapshot(true)
	if snapshot.FullOutputPath != "" {
		t.Errorf("the snapshot advertises %q after a failed create", snapshot.FullOutputPath)
	}
	if snapshot.FullOutputError == "" {
		t.Error("FullOutputError is empty after Append failed to create the spill")
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/bash-executor.ts ensureTempFile and
// utils/output-files.ts createOutputFileStream. Once the spill stream fails,
// the reference keeps the failed stream object, so writes become no-ops and no
// later attempt opens a new file. Retrying here after the rolling buffer had
// already dropped early chunks published a new file missing that output as the
// full output, instead of reporting the failure.
func TestBashExecutorDoesNotRetryAFailedSpill(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)

	previousWrite := tempOutputWriteString
	failures := 0
	tempOutputWriteString = func(file *os.File, text string) (int, error) {
		if failures < 2 {
			failures++
			return 0, errors.New("no space left on device")
		}
		return file.WriteString(text)
	}
	defer func() { tempOutputWriteString = previousWrite }()

	chunk := jsRepeatString("x", 60*1024)
	zero := 0
	result, err := ExecuteBashWithOperations(context.Background(), "cmd", tempDir,
		&scriptedOps{chunks: []string{chunk, chunk, chunk}, exitCode: &zero},
		&BashExecutorOptions{})
	if err != nil {
		t.Fatalf("ExecuteBashWithOperations: %v", err)
	}
	if result.FullOutputPath != "" {
		t.Errorf("the result advertises %q after the spill failed earlier; the file is missing the dropped prefix",
			result.FullOutputPath)
	}
	if result.FullOutputError == "" {
		t.Error("FullOutputError is empty after the spill failed")
	}
}
