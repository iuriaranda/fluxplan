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
	ctx context.Context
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
	signals := make(chan os.Signal, 1)
	// Armed for the whole render run, so a signal at any phase stops the children.
	return startRun(signals, os.Exit, func() { signal.Notify(signals, os.Interrupt, syscall.SIGTERM) })
}

// startRenderRunWithSignals reads the given channel and leaves the delivery of
// signals to it to the caller.
func startRenderRunWithSignals(signals chan os.Signal, exit func(int)) (rendered, finish func()) {
	return startRun(signals, exit, func() {})
}

func startRun(signals chan os.Signal, exit func(int), arm func()) (rendered, finish func()) {
	// Signal handling and the temporary directory registry are process-wide.
	runMu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	previous := activeRun.Swap(&renderRun{ctx: ctx})
	arm()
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
	}, removeTrackedTempDirs, exit)
}

// staleTempAge is how long a fluxplan temporary directory must be untouched
// before a later run removes it. A run that lasts longer than this can lose its
// directories when the same user starts another run.
const staleTempAge = 24 * time.Hour

func sweepBaseCopies(root string) {
	sweepBaseCopiesForUID(root, os.Getuid())
}

func sweepBaseCopiesForUID(root string, uid int) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-staleTempAge)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), baseCopyPrefix) && !strings.HasPrefix(entry.Name(), placeholderPrefix) && !strings.HasPrefix(entry.Name(), schemaCachePrefix) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || !info.ModTime().Before(cutoff) {
			continue
		}
		if ownedBy(info, uid) {
			_ = os.RemoveAll(path)
		}
	}
}

// watchBaseCopy handles at most one signal and waits for the watcher to stop.
func watchBaseCopy(signals <-chan os.Signal, cleanup, forced func(), exit func(int)) func() {
	stopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case sig := <-signals:
			handleSignal(sig, signals, cleanup, forced, exit)
		case <-stopped:
			// Handle any signal already queued when rendering completed.
			select {
			case sig := <-signals:
				handleSignal(sig, signals, cleanup, forced, exit)
			default:
			}
		}
	}()
	return func() {
		close(stopped)
		<-done
	}
}

// handleSignal cleans up and exits with the signal's code. A second signal
// exits at once, without waiting for the cleanup, after one best-effort
// removal of the temporary directories, which can hold Secret values.
func handleSignal(sig os.Signal, signals <-chan os.Signal, cleanup, forced func(), exit func(int)) {
	if !stopSignal(sig) {
		return
	}
	cleaned := make(chan struct{})
	go func() {
		defer close(cleaned)
		cleanup()
	}()
	select {
	case <-cleaned:
		exit(signalExitCode(sig))
	case second := <-signals:
		forced()
		exit(signalExitCode(second))
	}
}

func stopSignal(sig os.Signal) bool {
	return sig == syscall.SIGINT || sig == syscall.SIGTERM
}

func signalExitCode(sig os.Signal) int {
	if number, ok := sig.(syscall.Signal); ok {
		return 128 + int(number)
	}
	return 1
}

func gitCommand(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = flateEnv(env)
	cmd.WaitDelay = commandWaitDelay
	return cmd
}
