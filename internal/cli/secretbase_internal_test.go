package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestArchiveCommand(t *testing.T) {
	repo, env := baseTestRepo(t)
	t.Setenv("TMPDIR", t.TempDir())
	log := fakeBaseGit(t, nil)
	_, cleanup, err := extractSecretBase(repo, "HEAD", env)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	argv, err := os.ReadFile(log)
	require.NoError(t, err)
	require.Contains(t, string(argv), "-C\n"+repo+"\narchive\n--format=tar\n--end-of-options\nHEAD\n")
}

func TestGitCommandUsesAllowlistedEnvironment(t *testing.T) {
	env := []string{"PATH=/bin", "GIT_CONFIG_COUNT=1", "GITHUB_TOKEN=canary", "LC_ALL=C"}
	for _, operation := range []string{"rev-parse", "archive", "init"} {
		cmd := gitCommand(t.Context(), "/repo", env, operation)
		require.Equal(t, []string{"PATH=/bin", "LC_ALL=C"}, cmd.Env)
	}
}

func baseTestRepo(t *testing.T) (string, []string) {
	t.Helper()
	repo, home := t.TempDir(), t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}
	require.NoError(t, os.WriteFile(filepath.Join(repo, "marker"), []byte("archive-value"), 0o600))
	for _, args := range [][]string{{"init", "-q", "--template="}, {"add", "."}, {"commit", "-qm", "base"}} {
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir, cmd.Env = home, env
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
	}
	return repo, env
}

func fakeBaseGit(t *testing.T, archive []byte) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	require.NoError(t, err)
	realGit, err = filepath.Abs(realGit)
	require.NoError(t, err)
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + quote(log) + "\n"
	if archive != nil {
		tarPath := filepath.Join(dir, "archive.tar")
		require.NoError(t, os.WriteFile(tarPath, archive, 0o600))
		script += "if [ \"$3\" = archive ]; then\n  exec /bin/cat " + quote(tarPath) + "\nfi\n"
	}
	script += "exec " + quote(realGit) + " \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o700))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestExtractSecretBaseHonorsRunCancellation(t *testing.T) {
	repo, env := baseTestRepo(t)
	t.Setenv("TMPDIR", t.TempDir())
	log := fakeBaseGit(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	previous := activeRun.Swap(&renderRun{ctx: ctx, enableSignals: func() {}})
	t.Cleanup(func() { activeRun.Store(previous) })

	_, cleanup, err := extractSecretBase(repo, "HEAD", env)
	if cleanup != nil {
		t.Cleanup(func() {
			activeRun.Store(previous)
			cleanup()
		})
	}
	require.EqualError(t, err, "could not read the base revision")
	require.NoFileExists(t, log)
}

func TestExtractSecretBaseRejectsOption(t *testing.T) {
	repo, env := baseTestRepo(t)
	log := fakeBaseGit(t, nil)
	output := filepath.Join(t.TempDir(), "x")
	_, _, err := extractSecretBase(repo, "--output="+output, env)
	require.EqualError(t, err, "could not read the base revision")
	argv, err := os.ReadFile(log)
	if !os.IsNotExist(err) {
		require.NoError(t, err)
		require.NotContains(t, strings.Split(string(argv), "\n"), "archive")
	}
	_, err = os.Lstat(output)
	require.ErrorIs(t, err, os.ErrNotExist)
}

type baseTarEntry struct {
	header tar.Header
	body   string
}

func baseTar(t *testing.T, entries ...baseTarEntry) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := tar.NewWriter(&data)
	for _, entry := range entries {
		entry.header.Size = int64(len(entry.body))
		require.NoError(t, writer.WriteHeader(&entry.header))
		_, err := writer.Write([]byte(entry.body))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return data.Bytes()
}

func TestExtractSecretArchiveEntryTypes(t *testing.T) {
	t.Setenv("GODEBUG", "tarinsecurepath=1") // Exercise fluxplan's own path check.
	for _, tc := range []struct {
		name, path string
		kind       byte
		rejected   bool
	}{
		{"parent path", "../x", tar.TypeReg, true},
		{"absolute path", "/abs", tar.TypeReg, true},
		{"hardlink", "link", tar.TypeLink, false},
		{"symlink", "link", tar.TypeSymlink, false},
		{"character device", "device", tar.TypeChar, false},
		{"block device", "device", tar.TypeBlock, false},
		{"fifo", "fifo", tar.TypeFifo, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "copy")
			data := baseTar(t,
				baseTarEntry{header: tar.Header{Name: "sub/", Typeflag: tar.TypeDir}},
				baseTarEntry{tar.Header{Name: "regular", Typeflag: tar.TypeReg}, "contents"},
				baseTarEntry{header: tar.Header{Name: tc.path, Typeflag: tc.kind, Linkname: "regular"}},
			)
			err := extractSecretArchive(tar.NewReader(bytes.NewReader(data)), dir)
			if tc.rejected {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			_, err = os.Lstat(filepath.Join(dir, tc.path))
			require.ErrorIs(t, err, os.ErrNotExist)
			require.DirExists(t, filepath.Join(dir, "sub"))
			contents, err := os.ReadFile(filepath.Join(dir, "regular"))
			require.NoError(t, err)
			require.Equal(t, "contents", string(contents))
		})
	}
}

func TestExtractSecretArchiveByteCap(t *testing.T) {
	previous := maxBaseBytes
	t.Cleanup(func() { maxBaseBytes = previous })
	maxBaseBytes = 3
	dir := t.TempDir()
	data := baseTar(t,
		baseTarEntry{tar.Header{Name: "first"}, "abc"},
		baseTarEntry{tar.Header{Name: "too-large"}, "d"},
	)
	require.ErrorIs(t, extractSecretArchive(tar.NewReader(bytes.NewReader(data)), dir), errBaseTooLarge)
	require.FileExists(t, filepath.Join(dir, "first"))
	require.NoFileExists(t, filepath.Join(dir, "too-large"))
}

func TestExtractSecretArchiveEntryCap(t *testing.T) {
	previous := maxBaseFiles
	t.Cleanup(func() { maxBaseFiles = previous })
	maxBaseFiles = 2
	entries := []baseTarEntry{
		{header: tar.Header{Name: "sub/", Typeflag: tar.TypeDir}},
		{tar.Header{Name: "regular"}, "abc"},
		{header: tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "regular"}},
	}
	atLimit := baseTar(t, entries[:2]...)
	require.NoError(t, extractSecretArchive(tar.NewReader(bytes.NewReader(atLimit)), t.TempDir()))
	overLimit := baseTar(t, entries...)
	require.ErrorIs(t, extractSecretArchive(tar.NewReader(bytes.NewReader(overLimit)), t.TempDir()), errBaseTooLarge)
}

func TestExtractSecretBaseCapReason(t *testing.T) {
	repo, env := baseTestRepo(t)
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	previous := maxBaseBytes
	t.Cleanup(func() { maxBaseBytes = previous })
	maxBaseBytes = 1
	_, _, err := extractSecretBase(repo, "HEAD", env)
	var failure *secretListError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, "the base revision is too large to copy", failure.Reason)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestExtractSecretBasePrivateDirectory(t *testing.T) {
	repo, env := baseTestRepo(t)
	t.Setenv("TMPDIR", t.TempDir())
	path, cleanup, err := extractSecretBase(repo, "HEAD", env)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	stat, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.ModeDir|0o700, stat.Mode())
}

func TestExtractSecretBaseOutsideCheckout(t *testing.T) {
	repo, env := baseTestRepo(t)
	root := filepath.Join(repo, "tmp")
	require.NoError(t, os.Mkdir(root, 0o700))
	t.Setenv("TMPDIR", root)
	path, cleanup, err := extractSecretBase(repo, "HEAD", env)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	relative, err := filepath.Rel(repo, path)
	require.NoError(t, err)
	require.False(t, filepath.IsLocal(relative), "base copy is inside the checkout")
}

func TestExtractSecretBaseCleansUpBadTar(t *testing.T) {
	repo, env := baseTestRepo(t)
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	fakeBaseGit(t, baseTar(t, baseTarEntry{tar.Header{Name: "../x"}, "archive-value"}))
	_, _, err := extractSecretBase(repo, "HEAD", env)
	require.EqualError(t, err, "could not read the base revision")
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)
	_, err = os.Lstat(filepath.Join(root, "x"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestExtractSecretBaseSweepsStaleDirectories(t *testing.T) {
	repo, env := baseTestRepo(t)
	root, target := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", root)
	stale := filepath.Join(root, "fluxplan-base-old")
	stalePlaceholder := filepath.Join(root, "fluxplan-placeholder-old")
	freshPlaceholder := filepath.Join(root, "fluxplan-placeholder-fresh")
	fresh := filepath.Join(root, "fluxplan-base-fresh")
	unrelated := filepath.Join(root, "unrelated")
	file := filepath.Join(root, "fluxplan-base-file")
	link := filepath.Join(root, "fluxplan-base-link")
	for _, dir := range []string{stale, fresh, unrelated, stalePlaceholder, freshPlaceholder} {
		require.NoError(t, os.Mkdir(dir, 0o700))
	}
	marker := filepath.Join(target, "marker")
	require.NoError(t, os.WriteFile(marker, []byte("keep"), 0o600))
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	require.NoError(t, os.Symlink(target, link))
	require.NoError(t, os.WriteFile(filepath.Join(stale, "marker"), nil, 0o600))
	now := time.Now()
	young := now.Add(-30 * time.Minute)
	require.NoError(t, os.Chtimes(fresh, young, young))
	require.NoError(t, os.Chtimes(freshPlaceholder, young, young))
	old := now.Add(-2 * time.Hour)
	for _, path := range []string{stale, unrelated, target, file, stalePlaceholder} {
		require.NoError(t, os.Chtimes(path, old, old))
	}

	_, cleanup, err := extractSecretBase(repo, "HEAD", env)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	_, err = os.Lstat(stale)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Lstat(stalePlaceholder)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.DirExists(t, freshPlaceholder)
	require.DirExists(t, fresh)
	require.DirExists(t, unrelated)
	require.FileExists(t, file)
	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.Equal(t, os.ModeSymlink, info.Mode().Type())
	require.FileExists(t, marker)
}

func TestSweepKeepsDirectoriesOwnedByAnotherUser(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, baseCopyPrefix+"foreign")
	require.NoError(t, os.Mkdir(path, 0o700))
	old := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(path, old, old))
	info, err := os.Lstat(path)
	require.NoError(t, err)
	owner := int(info.Sys().(*syscall.Stat_t).Uid)

	sweepBaseCopiesForUID(root, owner^1)
	require.DirExists(t, path)
	sweepBaseCopiesForUID(root, owner)
	require.NoDirExists(t, path)
}

func TestPlaceholderTempDirSweepsStaleBase(t *testing.T) {
	repo, _ := baseTestRepo(t)
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	path := filepath.Join(root, baseCopyPrefix+"old")
	require.NoError(t, os.Mkdir(path, 0o700))
	old := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(path, old, old))

	dir, err := placeholderTempDir(repo)
	require.NoError(t, err)
	t.Cleanup(func() { removeTrackedTempDir(dir) })
	require.NoDirExists(t, path)
}

func TestWatchBaseCopy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		signal os.Signal
		code   int
	}{
		{"SIGINT", os.Interrupt, 130},
		{"SIGTERM", syscall.SIGTERM, 143},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				signals := make(chan os.Signal, 2)
				var events []string
				var exitCode int
				stop := watchBaseCopy(signals, func() { events = append(events, "cleanup") }, func(code int) {
					exitCode = code
					events = append(events, "exit")
				})
				defer stop()
				signals <- tc.signal
				signals <- tc.signal
				synctest.Wait()
				require.Equal(t, []string{"cleanup", "exit"}, events)
				require.Equal(t, tc.code, exitCode)
			})
		})
	}
}

func TestWatchBaseCopyStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		signals := make(chan os.Signal, 1)
		called := false
		stop := watchBaseCopy(signals, func() { called = true }, func(int) { called = true })
		stop()
		signals <- os.Interrupt
		synctest.Wait()
		require.False(t, called)
	})
}

func TestWatchBaseCopyStopWaitsForExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		signals := make(chan os.Signal, 1)
		release := make(chan struct{})
		exitStarted := make(chan struct{})
		stop := watchBaseCopy(signals, func() {}, func(int) {
			close(exitStarted)
			<-release
		})
		signals <- syscall.SIGTERM
		<-exitStarted
		stopped := make(chan struct{})
		go func() {
			stop()
			close(stopped)
		}()
		synctest.Wait()
		select {
		case <-stopped:
			t.Error("stop returned while the exit callback was running")
		default:
		}
		close(release)
		<-stopped
	})
}

func TestWatchRenderRunCancelsBeforeRemovingDirectoriesAndExiting(t *testing.T) {
	repo, _ := baseTestRepo(t)
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	base, err := privateTempDir(repo, baseCopyPrefix)
	require.NoError(t, err)
	supply, err := placeholderTempDir(repo)
	require.NoError(t, err)
	t.Cleanup(removeTrackedTempDirs)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		signals := make(chan os.Signal, 1)
		rendered := make(chan struct{})
		var exitCode int
		var baseErr, supplyErr error
		stop := watchRenderRun(signals, cancel, rendered, func(code int) {
			exitCode = code
			_, baseErr = os.Lstat(base)
			_, supplyErr = os.Lstat(supply)
		})
		defer stop()
		var renderedOnce sync.Once
		finishRender := func() { renderedOnce.Do(func() { close(rendered) }) }
		defer finishRender()

		signals <- syscall.SIGTERM
		synctest.Wait()
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		require.DirExists(t, base)
		require.DirExists(t, supply)
		require.Zero(t, exitCode)

		finishRender()
		synctest.Wait()
		require.Equal(t, 143, exitCode)
		require.ErrorIs(t, baseErr, os.ErrNotExist)
		require.ErrorIs(t, supplyErr, os.ErrNotExist)
	})
}

func TestTempDirCleanupUnregistersBaseAndPlaceholder(t *testing.T) {
	repo, env := baseTestRepo(t)
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	base, cleanup, err := extractSecretBase(repo, "HEAD", env)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	dir, err := placeholderTempDir(repo)
	require.NoError(t, err)
	supply := placeholderSupply{files: []string{filepath.Join(dir, "supply.yaml")}}
	t.Cleanup(supply.cleanup)

	cleanup()
	supply.cleanup()
	require.NoDirExists(t, base)
	require.NoDirExists(t, dir)
	tempDirs.Lock()
	defer tempDirs.Unlock()
	require.NotContains(t, tempDirs.paths, base)
	require.NotContains(t, tempDirs.paths, dir)
}

func TestRenderRunWaitsForSignalCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		signals := make(chan os.Signal, 1)
		exiting := make(chan struct{})
		release := make(chan struct{})
		previous := runContext()
		rendered, finish := startRenderRunWithSignals(signals, func(int) {
			close(exiting)
			<-release
		})
		ctx := runContext()
		signals <- syscall.SIGTERM
		<-ctx.Done()
		returned := make(chan struct{})
		go func() {
			rendered()
			close(returned)
		}()
		<-exiting
		synctest.Wait()
		select {
		case <-returned:
			t.Error("rendering returned before the signal watcher finished")
		default:
		}
		close(release)
		<-returned
		finish()
		require.Equal(t, previous, runContext())
	})
}

func TestSignalCleanupRemovesSchemaCache(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	f, err := newSchemaFetcher([]string{"testdata/schemas"}, 0)
	require.NoError(t, err)
	cache, err := f.cacheDir()
	require.NoError(t, err)
	t.Cleanup(f.close)
	require.DirExists(t, cache)
	tempDirs.Lock()
	_, tracked := tempDirs.paths[cache]
	tempDirs.Unlock()
	require.True(t, tracked, "schema cache is registered for signal cleanup")

	synctest.Test(t, func(t *testing.T) {
		_, cancel := context.WithCancel(t.Context())
		defer cancel()
		signals := make(chan os.Signal, 1)
		rendered := make(chan struct{})
		stop := watchRenderRun(signals, cancel, rendered, func(int) {})
		defer stop()
		signals <- syscall.SIGTERM
		synctest.Wait()
		close(rendered)
		synctest.Wait()
		require.NoDirExists(t, cache)
	})
}

func TestSweepRemovesStaleSchemaCaches(t *testing.T) {
	root := t.TempDir()
	stale := filepath.Join(root, schemaCachePrefix+"old")
	fresh := filepath.Join(root, schemaCachePrefix+"fresh")
	for _, dir := range []string{stale, fresh} {
		require.NoError(t, os.Mkdir(dir, 0o700))
	}
	old := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(stale, old, old))

	sweepBaseCopies(root)
	require.NoDirExists(t, stale)
	require.DirExists(t, fresh)
}

func TestSchemaCacheIsPrivate(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	f, err := newSchemaFetcher([]string{"testdata/schemas"}, 0)
	require.NoError(t, err)
	cache, err := f.cacheDir()
	require.NoError(t, err)
	info, err := os.Stat(cache)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	f.close()
	require.NoDirExists(t, cache)
}
