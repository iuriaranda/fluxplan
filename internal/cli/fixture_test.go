package cli_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func fixtureRepo(t *testing.T) string {
	t.Helper()
	path := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(path, "kustomization.yaml"), []byte(
		"apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources: [configmap.yaml]\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(path, "configmap.yaml"), []byte(
		"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: example\n"), 0o644))
	fixtureGit(t, path, "init", "-q", "-b", "main")
	fixtureGit(t, path, "add", ".")
	fixtureGit(t, path, "commit", "-qm", "base")
	return path
}

func fixtureGit(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + cmd.Dir}
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
}

type fakeFlate struct {
	path     string
	argv     string
	env      string
	supplies string
}

func newFakeFlate(t *testing.T, stdout, stderr string, exitCode int) fakeFlate {
	t.Helper()
	return fakeFlateCommands(t, flateResult{stdout, stderr, exitCode}, flateResult{})
}

type flateResult struct {
	stdout, stderr string
	code           int
}

func fakeFlateCommands(t *testing.T, render, diff flateResult, build ...flateResult) fakeFlate {
	t.Helper()
	var full flateResult
	if len(build) != 0 {
		full = build[0]
	}
	return fakeFlateBuild(t, "", render, diff, flateResult{stdout: "[]"}, flateResult{stdout: "[]"}, full)
}

func fakeFlateSecrets(t *testing.T, repo string, render, diff, headSecrets, baseSecrets flateResult, supplied ...flateResult) fakeFlate {
	t.Helper()
	return fakeFlateWithBase(t, repo, render, diff, headSecrets, baseSecrets, baseFlateResults{}, supplied...)
}

type baseFlateResults struct {
	test, suppliedTest flateResult
	rollout            flateResult
	suppliedDiff       *flateResult
}

func fakeFlateWithBase(t *testing.T, repo string, render, diff, headSecrets, baseSecrets flateResult, base baseFlateResults, supplied ...flateResult) fakeFlate {
	t.Helper()
	return fakeFlateWithResults(t, repo, render, diff, headSecrets, baseSecrets, flateResult{}, base, supplied...)
}

func fakeFlateBuild(t *testing.T, repo string, render, diff, headSecrets, baseSecrets, build flateResult, supplied ...flateResult) fakeFlate {
	t.Helper()
	return fakeFlateWithResults(t, repo, render, diff, headSecrets, baseSecrets, build, baseFlateResults{}, supplied...)
}

func fakeFlateWithResults(t *testing.T, repo string, render, diff, headSecrets, baseSecrets, build flateResult, base baseFlateResults, supplied ...flateResult) fakeFlate {
	t.Helper()
	dir := t.TempDir()
	fake := fakeFlate{
		path:     filepath.Join(dir, "flate"),
		argv:     filepath.Join(dir, "argv"),
		env:      filepath.Join(dir, "env"),
		supplies: filepath.Join(dir, "supplies"),
	}
	var cases strings.Builder
	for index, result := range supplied {
		fmt.Fprintf(&cases, "%d)\n%s\n;;\n", index+1, result.shell())
	}
	diffWithSupply := diff
	if base.suppliedDiff != nil {
		diffWithSupply = *base.suppliedDiff
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" >> %s
{
    /usr/bin/awk 'BEGIN { for (name in ENVIRON) if (name ~ /^(GITHUB_TOKEN|ACTIONS_RUNTIME_TOKEN|ACTIONS_ID_TOKEN_REQUEST_TOKEN|FLATE_CACHE_DIR|FLATE_SKIP_KINDS|CUSTOM_SECRET)$/) print name }'
    [ "$PATH" = /usr/bin:/bin ] && printf '%%s\n' PATH-matches
    [ "$LC_ALL" = C ] && printf '%%s\n' LC_ALL-matches
    [ "$https_proxy" = http://proxy.example ] && printf '%%s\n' https_proxy-matches
} >> %s
documents=0
has_supply=0
record=%s
index=0
previous=
for arg in "$@"; do
    if [ "$previous" = --supply ]; then
        has_supply=1
        while [ -e "$record.$index" ]; do
            index=$((index+1))
        done
        /bin/cp "$arg" "$record.$index" || exit 99
        documents=$((documents+$(/bin/grep -c '^apiVersion:' "$arg")))
    fi
    previous=$arg
done
case "$1" in
test)
if [ -n %[4]s ] && [ "$3" != %[4]s ]; then
    if [ "$has_supply" = 1 ]; then
        %[5]s
    fi
    %[6]s
fi
case "$documents" in
%[7]s
esac
%[8]s
;;
diff)
if [ "$3" = %[4]s ] && [ "$has_supply" = 1 ]; then
    %[9]s
fi
%[10]s
;;
build)
# The rollout lookup is also a -p build, so it is matched before validation.
if [ "$4" = --only-kinds=PersistentVolumeClaim,Kustomization,HelmRelease,PodDisruptionBudget ] || [ "$4" = --only-kinds=PersistentVolumeClaim,Kustomization,HelmRelease,PodDisruptionBudget,Deployment,StatefulSet ]; then
%[14]s
fi
if [ "$2" = -p ]; then
%[13]s
fi
# The Secret call must discard stderr: its output may hold Secret values.
[ ! -e /proc/self/fd/2 ] || [ "$(readlink /proc/self/fd/2)" = /dev/null ] || exit 98
if [ "$4" = %[4]s ]; then
%[11]s
else
%[12]s
fi
;;
esac
`, shellQuote(fake.argv), shellQuote(fake.env), shellQuote(fake.supplies), shellQuote(repo), base.suppliedTest.shell(), base.test.shell(), cases.String(), render.shell(), diffWithSupply.shell(), diff.shell(), headSecrets.shell(), baseSecrets.shell(), build.shell(), base.rollout.shell())
	require.NoError(t, os.WriteFile(fake.path, []byte(script), 0o755))
	return fake
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func (r flateResult) shell() string {
	return fmt.Sprintf("printf '%%s' %s\nprintf '%%s' %s >&2\nexit %d", shellQuote(r.stdout), shellQuote(r.stderr), r.code)
}
