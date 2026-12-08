package cli_test

import (
	"fmt"
	"os"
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
	return path
}

type fakeFlate struct {
	path string
	argv string
	env  string
}

func newFakeFlate(t *testing.T, stdout, stderr string, exitCode int) fakeFlate {
	t.Helper()
	return fakeFlateCommands(t, flateResult{stdout, stderr, exitCode}, flateResult{})
}

type flateResult struct {
	stdout, stderr string
	code           int
}

func fakeFlateCommands(t *testing.T, render, diff flateResult) fakeFlate {
	t.Helper()
	dir := t.TempDir()
	fake := fakeFlate{
		path: filepath.Join(dir, "flate"),
		argv: filepath.Join(dir, "argv"),
		env:  filepath.Join(dir, "env"),
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" >> %s
{
    /usr/bin/awk 'BEGIN { for (name in ENVIRON) print name }'
    [ "$PATH" = /usr/bin:/bin ] && printf '%%s\n' PATH-matches
    [ "$LC_ALL" = C ] && printf '%%s\n' LC_ALL-matches
    [ "$https_proxy" = http://proxy.example ] && printf '%%s\n' https_proxy-matches
} >> %s
case "$1" in
test)
%s
;;
diff)
%s
;;
esac
`, shellQuote(fake.argv), shellQuote(fake.env), render.shell(), diff.shell())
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
