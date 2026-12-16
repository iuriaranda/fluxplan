package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSecondSignalExitsWithoutWaitingForCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		signals := make(chan os.Signal, 2)
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseCleanup := func() { releaseOnce.Do(func() { close(release) }) }
		var codes []int
		stop := watchBaseCopy(signals, func() { <-release }, func() {}, func(code int) { codes = append(codes, code) })
		defer stop()
		defer releaseCleanup()

		signals <- os.Interrupt
		synctest.Wait()
		require.Empty(t, codes, "the first signal waits for cleanup")

		signals <- syscall.SIGTERM
		synctest.Wait()
		require.Equal(t, []int{143}, codes, "the second signal exits at once")
		releaseCleanup()
		synctest.Wait()
		require.Equal(t, []int{143}, codes, "finishing cleanup does not exit again")
	})
}

func TestFirstSignalExitsAfterCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		signals := make(chan os.Signal, 1)
		var events []string
		stop := watchBaseCopy(signals, func() { events = append(events, "cleanup") }, func() {}, func(code int) {
			events = append(events, "exit "+strconv.Itoa(code))
		})
		defer stop()
		signals <- os.Interrupt
		synctest.Wait()
		require.Equal(t, []string{"cleanup", "exit 130"}, events)
	})
}

// fakeHoldingPipe starts a child that outlives its parent while holding the
// inherited output pipe, the way a stuck grandchild would.
func fakeHoldingPipe(t *testing.T, name string) {
	t.Helper()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	script := "#!/bin/sh\nsleep 60 &\necho $! > " + pidFile + "\nwait\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
}

func requireReturnsAfterCancel(t *testing.T, run func(ctx context.Context) error) {
	t.Helper()
	previous := commandWaitDelay
	commandWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { commandWaitDelay = previous })
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(300*time.Millisecond, cancel)
	done := make(chan struct{})
	go func() {
		_ = run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the command kept waiting for a child that holds its output pipe")
	}
}

func TestFlateCommandStopsWaitingForPipeHolders(t *testing.T) {
	fakeHoldingPipe(t, "flate")
	requireReturnsAfterCancel(t, func(ctx context.Context) error {
		previous := activeRun.Swap(&renderRun{ctx: ctx})
		defer activeRun.Store(previous)
		_, err := flateCommand("flate", nil, false, nil, "test").Output()
		return err
	})
}

func TestGitCommandStopsWaitingForPipeHolders(t *testing.T) {
	fakeHoldingPipe(t, "git")
	requireReturnsAfterCancel(t, func(ctx context.Context) error {
		_, err := gitCommand(ctx, t.TempDir(), nil, "status").Output()
		return err
	})
}

func TestSweepKeepsDirectoriesOfLongRuns(t *testing.T) {
	root := t.TempDir()
	running := filepath.Join(root, baseCopyPrefix+"running")
	stale := filepath.Join(root, baseCopyPrefix+"stale")
	for dir, age := range map[string]time.Duration{running: 12 * time.Hour, stale: 25 * time.Hour} {
		require.NoError(t, os.Mkdir(dir, 0o700))
		old := time.Now().Add(-age)
		require.NoError(t, os.Chtimes(dir, old, old))
	}
	sweepBaseCopies(root)
	require.DirExists(t, running)
	require.NoDirExists(t, stale)
}

func TestRemoveTrackedTempDirLeavesDirectoriesToTheWatcherAfterCancel(t *testing.T) {
	dir, err := makeTrackedTempDir(t.TempDir(), "fluxplan-guard-")
	require.NoError(t, err)
	t.Cleanup(removeTrackedTempDirs)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	previous := activeRun.Swap(&renderRun{ctx: ctx})
	t.Cleanup(func() { activeRun.Store(previous) })

	removeTrackedTempDir(dir)
	require.DirExists(t, dir, "the signal watcher removes it once rendering stops")
	removeTrackedTempDirs()
	require.NoDirExists(t, dir)
}

func TestSecretBaseDirectoryIsOwnerOnly(t *testing.T) {
	repo, env := baseTestRepo(t)
	t.Setenv("TMPDIR", t.TempDir())
	// The directory must stay owner-only even when the umask allows everything.
	previous := syscall.Umask(0)
	defer syscall.Umask(previous)

	dir, cleanup, err := extractSecretBase(repo, "HEAD", env)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

func TestPackageBuildsForWindows(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-compiles the module")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain")
	}
	cmd := exec.CommandContext(t.Context(), goBin, "build", "-o", os.DevNull, "github.com/iuriaranda/fluxplan/cmd/fluxplan")
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0")
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

func TestSecondSignalRemovesTrackedDirectoriesBeforeExiting(t *testing.T) {
	repo, _ := baseTestRepo(t)
	t.Setenv("TMPDIR", t.TempDir())
	base, err := privateTempDir(repo, baseCopyPrefix)
	require.NoError(t, err)
	t.Cleanup(removeTrackedTempDirs)

	synctest.Test(t, func(t *testing.T) {
		_, cancel := context.WithCancel(t.Context())
		defer cancel()
		signals := make(chan os.Signal, 2)
		rendered := make(chan struct{}) // never closed: rendering is stuck
		var exitCodes []int
		var baseErr error
		stop := watchRenderRun(signals, cancel, rendered, func(code int) {
			exitCodes = append(exitCodes, code)
			_, baseErr = os.Lstat(base)
		})
		defer stop()
		defer close(rendered)

		signals <- syscall.SIGTERM
		synctest.Wait()
		require.DirExists(t, base, "the first signal waits for rendering to stop")
		require.Empty(t, exitCodes)

		signals <- syscall.SIGINT
		synctest.Wait()
		require.Equal(t, []int{130}, exitCodes)
		require.ErrorIs(t, baseErr, os.ErrNotExist, "the base copy may hold Secret values")
	})
}
