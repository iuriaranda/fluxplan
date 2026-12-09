package cli_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	require.JSONEq(t, `{"status":"partial","live":{"status":"offline","reason":"no kubeconfig configured"},"base":"main","changes":[],"suppressed":[],"validation":{"checked":0,"skipped":0,"invalid":0},"secretWarning":"`+warning+`"}`,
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
	signalBaseSecretBuild(t, syscall.SIGTERM)
}

func TestFluxplanSIGINTCancelsBaseSecretBuild(t *testing.T) {
	signalBaseSecretBuild(t, syscall.SIGINT)
}

func signalBaseSecretBuild(t *testing.T, sig syscall.Signal) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds and signals the CLI executable")
	}
	repo := fixtureRepo(t)
	root := t.TempDir()
	marker := filepath.Join(t.TempDir(), "base-path")
	fake := filepath.Join(t.TempDir(), "flate")
	script := `#!/bin/sh
case "$1" in
test) exit 0 ;;
diff) printf '{}' ;;
build)
    if [ "$2" = "--only-kinds=Secret" ] && [ "$4" != ` + shellQuote(repo) + ` ]; then
        printf '%s %s\n' "$$" "$4" > ` + shellQuote(marker) + `
        exec /bin/sleep 5
    fi
    if [ "$2" = "--only-kinds=Secret" ]; then printf '[]'; fi
    ;;
esac
`
	require.NoError(t, os.WriteFile(fake, []byte(script), 0o700))

	var pid int
	t.Cleanup(func() {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	signalFluxplan(t, repo, root, fake, sig, func() {
		waitForSignalMarker(t, marker)
		pidText, basePath, ok := strings.Cut(strings.TrimSpace(readFile(t, marker)), " ")
		require.True(t, ok)
		var err error
		pid, err = strconv.Atoi(pidText)
		require.NoError(t, err)
		require.NoError(t, syscall.Kill(pid, 0))
		require.DirExists(t, basePath)
		require.Equal(t, root, filepath.Dir(basePath))
	})
	require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH)
	pid = 0
}

func TestFluxplanSIGTERMCleansPlaceholderSupply(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and signals the CLI executable")
	}
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "cluster-config.yaml", `apiVersion: v1
kind: Secret
metadata: {name: cluster-config, namespace: flux-system}
data: {HOST: 'ENC[canary]'}
sops: {}
`)
	root := t.TempDir()
	marker := filepath.Join(t.TempDir(), "supply-path")
	fake := filepath.Join(t.TempDir(), "flate")
	script := `#!/bin/sh
command=$1
while [ "$#" -gt 1 ] && [ "$1" != --supply ]; do shift; done
case "$command" in
test)
    if [ "$1" = --supply ] && [ -f "$2" ]; then exit 0; fi
    printf '%s
' 'blocked by flux-system/cluster-config (not found)' >&2
    exit 1
    ;;
diff)
    [ "$1" = --supply ] && [ -f "$2" ] || exit 2
    printf '%s
' "$2" > ` + shellQuote(marker) + `
    exec /bin/sleep 5
    ;;
esac
`
	require.NoError(t, os.WriteFile(fake, []byte(script), 0o700))
	signalFluxplan(t, repo, root, fake, syscall.SIGTERM, func() {
		waitForSignalMarker(t, marker)
		supply := strings.TrimSpace(readFile(t, marker))
		require.FileExists(t, supply)
		require.Equal(t, root, filepath.Dir(filepath.Dir(supply)))
	})
}

func TestFluxplanSIGTERMBeforeTempDirStopsFlate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and signals the CLI executable")
	}
	repo := fixtureRepo(t)
	root := t.TempDir()
	marker := filepath.Join(t.TempDir(), "flate-pid")
	fake := filepath.Join(t.TempDir(), "flate")
	script := "#!/bin/sh\nprintf '%s\\n' \"$$\" > " + shellQuote(marker) + "\nexec /bin/sleep 5\n"
	require.NoError(t, os.WriteFile(fake, []byte(script), 0o700))
	signalFluxplan(t, repo, root, fake, syscall.SIGTERM, func() {
		waitForSignalMarker(t, marker)
		pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, marker)))
		require.NoError(t, err)
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		// Cleanups run last in, first out, so this check runs before the kill above.
		t.Cleanup(func() {
			require.Eventually(t, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH },
				3*time.Second, 10*time.Millisecond, "flate is still running after fluxplan exited")
		})
	})
}

func waitForSignalMarker(t *testing.T, marker string) {
	t.Helper()
	require.Eventually(t, func() bool {
		info, err := os.Stat(marker)
		return err == nil && info.Size() > 0
	}, 3*time.Second, 10*time.Millisecond, "the flate command did not start")
}

func signalFluxplan(t *testing.T, repo, root, fake string, sig syscall.Signal, ready func()) {
	t.Helper()
	module, err := filepath.Abs("../..")
	require.NoError(t, err)
	binary := filepath.Join(t.TempDir(), "fluxplan")
	build := exec.CommandContext(t.Context(), "go", "-C", module, "build", "-o", binary, "./cmd/fluxplan")
	build.Dir = t.TempDir()
	build.Env = append(build.Environ(), "GOPROXY=off", "GOSUMDB=off")
	output, err := build.CombinedOutput()
	require.NoError(t, err, "%s", output)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	reportDir := t.TempDir()
	cmd := exec.CommandContext(ctx, binary, "--flate", fake, "--path", repo, "--base", "main", "--output-dir", reportDir)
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
	ready()
	require.NoError(t, cmd.Process.Signal(sig))
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("fluxplan did not exit promptly after the signal")
	}
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Empty(t, entries)
	var exitErr *exec.ExitError
	require.ErrorAs(t, waitErr, &exitErr)
	require.Equal(t, 128+int(sig), exitErr.ExitCode())
	reports, err := os.ReadDir(reportDir)
	require.NoError(t, err)
	require.Empty(t, reports)
}
