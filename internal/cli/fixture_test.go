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
	dir := t.TempDir()
	fake := fakeFlate{
		path: filepath.Join(dir, "flate"),
		argv: filepath.Join(dir, "argv"),
		env:  filepath.Join(dir, "env"),
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %s
/usr/bin/env > %s
printf '%%s' %s
printf '%%s' %s >&2
exit %d
`, shellQuote(fake.argv), shellQuote(fake.env), shellQuote(stdout), shellQuote(stderr), exitCode)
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
