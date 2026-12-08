package cli

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const baseCopyPrefix = "fluxplan-base-"
const placeholderPrefix = "fluxplan-placeholder-"
const schemaCachePrefix = "fluxplan-schemas-"

var tempDirs = struct {
	sync.Mutex
	paths map[string]struct{}
}{paths: make(map[string]struct{})}

func makeTrackedTempDir(root, pattern string) (string, error) {
	tempDirs.Lock()
	defer tempDirs.Unlock()
	dir, err := os.MkdirTemp(root, pattern)
	if err == nil {
		tempDirs.paths[dir] = struct{}{}
		if run := activeRun.Load(); run != nil {
			run.enableSignals()
		}
	}
	return dir, err
}

func removeTrackedTempDir(dir string) {
	tempDirs.Lock()
	defer tempDirs.Unlock()
	// Once interrupted, the watcher owns cleanup after rendering has stopped.
	if runContext().Err() == nil && os.RemoveAll(dir) == nil {
		delete(tempDirs.paths, dir)
	}
}

func removeTrackedTempDirs() {
	tempDirs.Lock()
	defer tempDirs.Unlock()
	for dir := range tempDirs.paths {
		if os.RemoveAll(dir) == nil {
			delete(tempDirs.paths, dir)
		}
	}
}

type renderRun struct {
	ctx           context.Context
	enableSignals func()
}

var (
	runMu     sync.Mutex
	activeRun atomic.Pointer[renderRun]
)

func runContext() context.Context {
	if run := activeRun.Load(); run != nil {
		return run.ctx
	}
	return context.Background()
}

func startRenderRun() (rendered, finish func()) {
	return startRenderRunWithSignals(make(chan os.Signal, 1), os.Exit)
}

func startRenderRunWithSignals(signals chan os.Signal, exit func(int)) (rendered, finish func()) {
	// Signal handling and the temporary directory registry are process-wide.
	runMu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	previous := activeRun.Swap(&renderRun{
		ctx: ctx,
		enableSignals: sync.OnceFunc(func() {
			signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		}),
	})
	done := make(chan struct{})
	stop := watchRenderRun(signals, cancel, done, exit)
	rendered = sync.OnceFunc(func() {
		close(done)
		stop()
		signal.Stop(signals)
	})
	return rendered, func() {
		rendered()
		activeRun.Store(previous)
		cancel()
		runMu.Unlock()
	}
}

func watchRenderRun(signals <-chan os.Signal, cancel context.CancelFunc, rendered <-chan struct{}, exit func(int)) func() {
	return watchBaseCopy(signals, func() {
		cancel()
		// Let command waits and archive writes finish before deleting their directories.
		<-rendered
		removeTrackedTempDirs()
	}, exit)
}

func sweepBaseCopies(root string) {
	sweepBaseCopiesForUID(root, os.Getuid())
}

func sweepBaseCopiesForUID(root string, uid int) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), baseCopyPrefix) && !strings.HasPrefix(entry.Name(), placeholderPrefix) && !strings.HasPrefix(entry.Name(), schemaCachePrefix) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || !info.ModTime().Before(cutoff) {
			continue
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if ok && int(stat.Uid) == uid {
			_ = os.RemoveAll(path)
		}
	}
}

// watchBaseCopy handles at most one signal and waits for the watcher to stop.
func watchBaseCopy(signals <-chan os.Signal, cleanup func(), exit func(int)) func() {
	stopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case sig := <-signals:
			handleSignal(sig, cleanup, exit)
		case <-stopped:
			// Handle any signal already queued when rendering completed.
			select {
			case sig := <-signals:
				handleSignal(sig, cleanup, exit)
			default:
			}
		}
	}()
	return func() {
		close(stopped)
		<-done
	}
}

func handleSignal(sig os.Signal, cleanup func(), exit func(int)) {
	switch sig {
	case syscall.SIGINT, syscall.SIGTERM:
		cleanup()
		exit(128 + int(sig.(syscall.Signal)))
	}
}

func gitCommand(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = flateEnv(env)
	return cmd
}
