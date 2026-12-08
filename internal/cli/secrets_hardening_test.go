package cli_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSecretReportDeduplicatesIdentities(t *testing.T) {
	repo := fixtureRepo(t)
	const doc = `{"apiVersion":"v1","kind":"Secret","metadata":{"namespace":"apps","name":"duplicate"}}`
	fake := fakeFlateSecrets(t, repo, flateResult{}, flateResult{stdout: "{}"}, flateResult{stdout: "[" + doc + "," + doc + "]"}, flateResult{stdout: "[]"})
	_, comment, _ := runSecretReport(t, repo, "main", fake, nil)
	require.Equal(t, 1, strings.Count(comment, "| Secret | `apps/duplicate` |"))
}

func TestSecretReportPartialStatus(t *testing.T) {
	repo := fixtureRepo(t)
	fake := fakeFlateSecrets(t, repo, flateResult{}, flateResult{stdout: "{}"}, flateResult{code: 7}, flateResult{})
	dir, comment, stderr := runSecretReport(t, repo, "main", fake, nil)
	require.Empty(t, stderr)
	const warning = "Secrets could not be listed: flate exited with status 7."
	require.Contains(t, comment, "⚠️ "+warning+"\n\nNo rendered changes.")
	require.JSONEq(t, `{"status":"partial","base":"main","changes":[],"suppressed":[],"secretWarning":"`+warning+`"}`,
		readFile(t, filepath.Join(dir, "changes.json")))
}

func TestSecretReportWarningBeforeSummaryTable(t *testing.T) {
	repo := fixtureRepo(t)
	diff := flateResult{stdout: `{"changes":[{"kind":"ConfigMap","apiVersion":"v1","name":"config","status":"added","new":{}}]}`}
	fake := fakeFlateSecrets(t, repo, flateResult{}, diff, flateResult{code: 7}, flateResult{})
	_, comment, _ := runSecretReport(t, repo, "main", fake, nil)
	require.Contains(t, comment, "**1 created / 0 changed / 0 deleted**\n\n"+
		"⚠️ Secrets could not be listed: flate exited with status 7.\n\n| | Kind |")
}

func TestFluxplanSIGTERMCleansSecretBase(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and signals the CLI executable")
	}
	repo := fixtureRepo(t)
	module, err := filepath.Abs("../..")
	require.NoError(t, err)
	binary := filepath.Join(t.TempDir(), "fluxplan")
	build := exec.CommandContext(t.Context(), "go", "-C", module, "build", "-o", binary, "./cmd/fluxplan")
	build.Dir = t.TempDir()
	build.Env = append(build.Environ(), "GOPROXY=off", "GOSUMDB=off")
	output, err := build.CombinedOutput()
	require.NoError(t, err, "%s", output)

	root := t.TempDir()
	marker := filepath.Join(t.TempDir(), "base-path")
	fake := filepath.Join(t.TempDir(), "flate")
	script := `#!/bin/sh
case "$1" in
test) exit 0 ;;
diff) printf '{}' ;;
build)
    if [ "$2" = "--only-kinds=Secret" ] && [ "$4" != ` + shellQuote(repo) + ` ]; then
        printf '%s\n' "$4" > ` + shellQuote(marker) + `
        exec /bin/sleep 5
    fi
    printf '[]'
    ;;
esac
`
	require.NoError(t, os.WriteFile(fake, []byte(script), 0o700))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--flate", fake, "--path", repo, "--base", "main", "--output-dir", t.TempDir())
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + cmd.Dir, "TMPDIR=" + root}
	require.NoError(t, cmd.Start())
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	defer func() {
		_ = cmd.Process.Kill()
		<-exited
	}()
	require.Eventually(t, func() bool {
		info, err := os.Stat(marker)
		return err == nil && info.Size() > 0
	}, 3*time.Second, 10*time.Millisecond, "the base Secret build did not start")
	basePath := strings.TrimSpace(readFile(t, marker))
	require.DirExists(t, basePath)
	require.Equal(t, root, filepath.Dir(basePath))
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	select {
	case <-exited:
		var exitErr *exec.ExitError
		require.ErrorAs(t, waitErr, &exitErr)
		require.Equal(t, 143, exitErr.ExitCode())
	case <-time.After(3 * time.Second):
		t.Fatal("fluxplan did not exit promptly after SIGTERM")
	}
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)
}
