// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

package config

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.uber.org/fx"

	gconfig "github.com/golusoris/golusoris/core/config"
)

// CoreOptionsOverride allows callers to override golusoris core/config Options via fx.Supply.
type CoreOptionsOverride struct {
	Files        []string
	DisableEnv   bool
	DisableWatch bool
	StatTimeout  time.Duration
	StatFunc     func(string) (os.FileInfo, error)
	ReadFunc     func(string) ([]byte, os.FileInfo, error)
}

type (
	statFunc = func(string) (os.FileInfo, error)
	readFunc = func(string) ([]byte, os.FileInfo, error)
)

// maxOutstandingFileCalls bounds stalled stat/read calls across decoration and reloads.
const maxOutstandingFileCalls = 1

// fileSeams bundles the stat and read functions and the deadline every config file read runs under.
type fileSeams struct {
	timeout time.Duration
	statFn  statFunc
	readFn  readFunc
	slots   chan struct{}
}

// CoreDecorateParams bundles inputs for fx.Decorate of golusoris core/config Options.
type CoreDecorateParams struct {
	fx.In

	Options  gconfig.Options
	Override *CoreOptionsOverride `optional:"true"`
}

// DecorateCoreOptionsFX adapts DecorateCoreOptions for fx, applying any supplied CoreOptionsOverride.
func DecorateCoreOptionsFX(p CoreDecorateParams) (gconfig.Options, error) {
	o, seams := applyCoreOverride(p.Options, p.Override)
	ctx, cancel := context.WithTimeout(context.Background(), seams.timeout)
	defer cancel()
	return decorateCoreOptions(ctx, o, seams)
}

// applyCoreOverride merges any non-nil CoreOptionsOverride fields into o and returns the file seams.
func applyCoreOverride(o gconfig.Options, ov *CoreOptionsOverride) (gconfig.Options, fileSeams) {
	seams := fileSeams{timeout: DefaultConfigStatTimeout, statFn: defaultStatFile, readFn: defaultReadFile}
	if ov == nil {
		return o, seams
	}
	o.Files = ov.Files
	o.DisableEnv = ov.DisableEnv
	if ov.DisableWatch {
		o.Watch = false
	}
	if ov.StatTimeout > 0 {
		seams.timeout = ov.StatTimeout
	}
	if ov.StatFunc != nil {
		seams.statFn = ov.StatFunc
	}
	if ov.ReadFunc != nil {
		seams.readFn = ov.ReadFunc
	}
	return o, seams
}

// DecorateCoreOptions wires CompoundKeys and YAML file loading into golusoris core/config.
func DecorateCoreOptions(o gconfig.Options) (gconfig.Options, error) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultConfigStatTimeout)
	defer cancel()
	return DecorateCoreOptionsContext(ctx, o)
}

// DecorateCoreOptionsContext wires CompoundKeys and YAML file loading using a bounded context.
func DecorateCoreOptionsContext(ctx context.Context, o gconfig.Options) (gconfig.Options, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultConfigStatTimeout)
		defer cancel()
	}
	return decorateCoreOptions(ctx, o, fileSeams{
		timeout: DefaultConfigStatTimeout, statFn: defaultStatFile, readFn: defaultReadFile,
	})
}

// decorateCoreOptions appends CompoundKeys, sets default Files, and hands ConfigFileEnv to the loader.
func decorateCoreOptions(ctx context.Context, o gconfig.Options, seams fileSeams) (gconfig.Options, error) {
	o.CompoundKeys = append(o.CompoundKeys, CompoundKeys()...)
	if len(o.Files) == 0 {
		o.Files = []string{DefaultConfigFile}
	}
	if o.DisableEnv {
		return o, nil
	}
	envFile := strings.TrimSpace(os.Getenv(ConfigFileEnv))
	if envFile == "" {
		return o, nil
	}
	return handOverExplicitFile(ctx, o, envFile, seams)
}

// handOverExplicitFile checks and reads envFile once under ctx, then makes it a required Files entry whose
// first load gets exactly those bytes: golusoris core/config never opens the path for that load, so a file
// swapped, removed or replaced by a named pipe after the check cannot reach the loader.
func handOverExplicitFile(
	ctx context.Context,
	o gconfig.Options,
	envFile string,
	seams fileSeams,
) (gconfig.Options, error) {
	seams.slots = make(chan struct{}, maxOutstandingFileCalls)
	data, info, err := readCheckedFile(ctx, seams, envFile, ConfigFileEnv)
	if err != nil {
		return gconfig.Options{}, err
	}
	// Drop aliases too: reading the same file again could merge values added after the check.
	o.Files, err = withoutPath(ctx, seams, o.Files, envFile, info)
	if err != nil {
		return gconfig.Options{}, err
	}
	o.RequiredFiles, err = withoutPath(ctx, seams, o.RequiredFiles, envFile, info)
	if err != nil {
		return gconfig.Options{}, err
	}
	o.Files = append(o.Files, envFile)
	o.RequiredFiles = append(o.RequiredFiles, envFile)
	o.ReadFile = (&checkedReader{explicit: pathKey(envFile), first: data, seams: seams}).read
	return o, nil
}

// pathKey returns a cleaned absolute path for comparison. If Abs fails (for example,
// when the working directory is unavailable), it falls back to cleaning the original path.
func pathKey(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return abs
}

// withoutPath excludes equal paths and file aliases, retaining entries whose stat fails for the loader.
func withoutPath(ctx context.Context, seams fileSeams, paths []string, path string, info os.FileInfo) ([]string, error) {
	want := pathKey(path)
	kept := make([]string, 0, len(paths))
	for _, p := range paths {
		if pathKey(p) == want {
			continue
		}
		other, err := runWithDeadline(ctx, seams.slots, "stat", "config file", p, seams.statFn)
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		if err != nil || !os.SameFile(info, other) {
			kept = append(kept, p)
		}
	}
	return kept, nil
}

// checkedReader is the golusoris core/config ReadFile hook. The first load of the explicit file gets the
// bytes checked at decorate time; every other load (other Files entries, and the file watch or SIGHUP
// reloads, which may run on the watcher goroutine) reads the path again under the same checks and deadline.
type checkedReader struct {
	mu       sync.Mutex
	explicit string
	first    []byte
	served   bool
	seams    fileSeams
}

// read returns the bytes for path: the checked explicit bytes once, otherwise a fresh checked read.
func (r *checkedReader) read(path string) ([]byte, error) {
	key := pathKey(path)
	if data, ok := r.takeFirst(key); ok {
		return data, nil
	}
	subject := "config file"
	if key == r.explicit {
		subject = ConfigFileEnv
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.seams.timeout)
	defer cancel()
	data, _, err := readCheckedFile(ctx, r.seams, path, subject)
	return data, err
}

// takeFirst hands out the checked explicit bytes on the first request for the explicit path only.
func (r *checkedReader) takeFirst(key string) ([]byte, bool) {
	if key != r.explicit {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.served {
		return nil, false
	}
	r.served = true
	data := r.first
	r.first = nil
	return data, true
}

// readCheckedFile stats path, requires a regular file, and reads at most MaxConfigFileBytes, each step under
// ctx. Errors name subject and path and keep their cause, so a missing file still matches os.ErrNotExist.
func readCheckedFile(ctx context.Context, seams fileSeams, path, subject string) ([]byte, os.FileInfo, error) {
	info, err := runWithDeadline(ctx, seams.slots, "stat", subject, path, seams.statFn)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("config: stat %s %q: %w", subject, path, ErrConfigFileNotRegular)
	}
	result, err := runWithDeadline(ctx, seams.slots, "read", subject, path, func(p string) (fileReadResult, error) {
		data, info, readErr := seams.readFn(p)
		return fileReadResult{data: data, info: info}, readErr
	})
	if err != nil {
		return nil, nil, err
	}
	if len(result.data) > MaxConfigFileBytes {
		return nil, nil, fmt.Errorf("config: read %s %q: file exceeds %d bytes", subject, path, MaxConfigFileBytes)
	}
	return result.data, result.info, nil
}

// defaultStatFile stats path through os.Stat, following symlinks.
func defaultStatFile(path string) (os.FileInfo, error) {
	// #nosec G703 -- operator-supplied config path from APP_METADATA_PROXY_CONFIG_FILE
	return os.Stat(path)
}

// defaultReadFile opens path and reads it through readOpenFile.
// A close failure after a successful read fails the read, so no partly read file reaches the loader.
func defaultReadFile(path string) (data []byte, info os.FileInfo, err error) {
	// #nosec G304 G703 -- operator-supplied config path from APP_METADATA_PROXY_CONFIG_FILE
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, fmt.Errorf("open: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			data, info, err = nil, nil, fmt.Errorf("close: %w", cerr)
		}
	}()
	return readOpenFile(f)
}

// readOpenFile verifies regular mode on the open descriptor and reads up to cap+1. The returned
// FileInfo describes the opened file, whatever its path names by now. The caller closes f.
func readOpenFile(f *os.File) ([]byte, os.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("stat open file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, ErrConfigFileNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxConfigFileBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read: %w", err)
	}
	if len(data) > MaxConfigFileBytes {
		return nil, nil, fmt.Errorf("file exceeds %d bytes", MaxConfigFileBytes)
	}
	return data, info, nil
}

type boundedCallResult[T any] struct {
	val T
	err error
}

type fileReadResult struct {
	data []byte
	info os.FileInfo
}

// runWithDeadline bounds admission and completion by ctx. Only completion releases the shared slot;
// a timed-out caller leaves at most maxOutstandingFileCalls operations running. Errors name op, subject and path.
func runWithDeadline[T any](
	ctx context.Context, slots chan struct{}, op, subject, path string, fn func(string) (T, error),
) (T, error) {
	var zero T
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return zero, fmt.Errorf("config: %s %s %q: %w", op, subject, path, ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		<-slots
		return zero, fmt.Errorf("config: %s %s %q: %w", op, subject, path, err)
	}
	resCh := make(chan boundedCallResult[T], 1)
	go func() {
		val, err := fn(path)
		<-slots
		resCh <- boundedCallResult[T]{val: val, err: err}
	}()
	select {
	case res := <-resCh:
		if err := ctx.Err(); err != nil {
			return zero, fmt.Errorf("config: %s %s %q: %w", op, subject, path, err)
		}
		if res.err != nil {
			return zero, fmt.Errorf("config: %s %s %q: %w", op, subject, path, res.err)
		}
		return res.val, nil
	case <-ctx.Done():
		return zero, fmt.Errorf("config: %s %s %q: %w", op, subject, path, ctx.Err())
	}
}
