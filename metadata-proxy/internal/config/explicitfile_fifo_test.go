// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

//go:build unix

package config

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"
)

// fifoTestWait bounds every call that would block forever if the open waited for a writer.
const fifoTestWait = 5 * time.Second

func TestDefaultReadFileRejectsNamedPipeWithoutWriter(t *testing.T) {
	t.Parallel()
	fifo := newWriterlessFIFO(t)
	done := make(chan struct{})
	var readErr error
	go func() {
		defer close(done)
		_, _, readErr = defaultReadFile(fifo)
	}()
	// Registered after the pipe's cleanup, so it runs first: release a stuck open, then join the goroutine.
	t.Cleanup(func() {
		releaseFIFOReader(t, fifo)
		<-done
	})
	timer := time.NewTimer(fifoTestWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("defaultReadFile(%s) still blocked after %s", fifo, fifoTestWait)
	}
	if !errors.Is(readErr, ErrConfigFileNotRegular) {
		t.Fatalf("defaultReadFile: err = %v, want errors.Is(_, %v)", readErr, ErrConfigFileNotRegular)
	}
}

func TestReadCheckedFileReleasesSlotAfterPipeSwappedIn(t *testing.T) {
	t.Parallel()
	fifo := newWriterlessFIFO(t)
	regular := filepath.Join(t.TempDir(), "regular.yaml")
	want := []byte("metadata_proxy: {}\n")
	if err := os.WriteFile(regular, want, 0o600); err != nil {
		t.Fatalf("write %s: %v", regular, err)
	}
	regularInfo, err := os.Stat(regular)
	if err != nil {
		t.Fatalf("stat %s: %v", regular, err)
	}
	// The stat reports a regular file for both paths, as if the pipe replaced one right after it.
	seams := fileSeams{
		statFn: func(string) (os.FileInfo, error) { return regularInfo, nil },
		readFn: defaultReadFile,
		slots:  make(chan struct{}, maxOutstandingFileCalls),
	}
	t.Cleanup(func() { releaseFIFOReader(t, fifo) })

	ctx, cancel := context.WithTimeout(t.Context(), fifoTestWait)
	defer cancel()
	if _, _, err = readCheckedFile(ctx, seams, fifo, ConfigFileEnv); !errors.Is(err, ErrConfigFileNotRegular) {
		t.Fatalf("readCheckedFile(pipe): err = %v, want errors.Is(_, %v)", err, ErrConfigFileNotRegular)
	}
	nextCtx, cancelNext := context.WithTimeout(t.Context(), fifoTestWait)
	defer cancelNext()
	data, _, err := readCheckedFile(nextCtx, seams, regular, ConfigFileEnv)
	if err != nil {
		t.Fatalf("readCheckedFile(regular) after pipe: %v", err)
	}
	if !slices.Equal(data, want) {
		t.Fatalf("data = %q, want %q", data, want)
	}
}

// newWriterlessFIFO creates a named pipe that nothing has open.
func newWriterlessFIFO(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pipe.yaml")
	ctx, cancel := context.WithTimeout(t.Context(), fifoTestWait)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "mkfifo", path).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo %s: %v (%s)", path, err, out)
	}
	return path
}

// releaseFIFOReader opens and closes the write end so that a reader stuck in open returns.
// ENXIO means no reader is waiting, which is the expected case.
func releaseFIFOReader(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ENXIO) {
		return
	}
	if err != nil {
		t.Errorf("open write end of %s: %v", path, err)
		return
	}
	if err := f.Close(); err != nil {
		t.Errorf("close write end of %s: %v", path, err)
	}
}
