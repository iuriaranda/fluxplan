package cli

import (
	"archive/tar"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestArchiveCommand(t *testing.T) {
	cmd := archiveCommand("/repo", "--output=x", nil)
	require.Equal(t, []string{"git", "-C", "/repo", "archive", "--format=tar", "--end-of-options", "--output=x"}, cmd.Args)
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
	fresh := filepath.Join(root, "fluxplan-base-fresh")
	unrelated := filepath.Join(root, "unrelated")
	file := filepath.Join(root, "fluxplan-base-file")
	link := filepath.Join(root, "fluxplan-base-link")
	for _, dir := range []string{stale, fresh, unrelated} {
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
	old := now.Add(-2 * time.Hour)
	for _, path := range []string{stale, unrelated, target, file} {
		require.NoError(t, os.Chtimes(path, old, old))
	}

	_, cleanup, err := extractSecretBase(repo, "HEAD", env)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	_, err = os.Lstat(stale)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.DirExists(t, fresh)
	require.DirExists(t, unrelated)
	require.FileExists(t, file)
	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.Equal(t, os.ModeSymlink, info.Mode().Type())
	require.FileExists(t, marker)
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
