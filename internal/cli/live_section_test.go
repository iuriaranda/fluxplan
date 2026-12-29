package cli_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestAutoFallbackSectionWithoutUsableKubeconfigNamesTheCause(t *testing.T) {
	fake := newFakeFlate(t, "", "", 0)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "auto", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", filepath.Join(t.TempDir(), "missing")}
	require.Zero(t, cli.Run(args, nil, &stdout, &stderr))
	for _, report := range []string{stdout.String(), readFile(t, filepath.Join(dir, "comment.md")), readFile(t, filepath.Join(dir, "report-full.md"))} {
		require.Contains(t, report, "### Cluster\n\nSkipped: no usable kubeconfig (the kubeconfig could not be loaded).")
		require.NotContains(t, report, "### Live checks")
		require.NotContains(t, report, "Skipped: could not reach the cluster")
	}
}

func TestLiveChecksSectionAppearsOnceWhenExplicitLiveFails(t *testing.T) {
	for _, render := range []struct {
		name   string
		output string
		code   int
	}{{"render ok", "", 0}, {"render failed", "render failed", 1}} {
		t.Run(render.name, func(t *testing.T) {
			dir := t.TempDir()
			fake := newFakeFlate(t, render.output, "", render.code)
			var stdout, stderr bytes.Buffer
			args := []string{"--mode", "live", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", filepath.Join(t.TempDir(), "missing")}
			require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr))
			for _, report := range []string{stdout.String(), readFile(t, filepath.Join(dir, "comment.md")), readFile(t, filepath.Join(dir, "report-full.md"))} {
				require.LessOrEqual(t, strings.Count(report, "### Cluster"), 1, "the Cluster section is duplicated:\n"+report)
				require.NotContains(t, report, "### Live checks")
			}
			require.Equal(t, 1, strings.Count(readFile(t, filepath.Join(dir, "comment.md")), "### Cluster"), "the comment must contain the Cluster section")
		})
	}
}
