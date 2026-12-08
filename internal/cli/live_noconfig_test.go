package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestAutoFallbackWithoutUsableKubeconfigNamesTheCause(t *testing.T) {
	unusable := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(unusable, []byte("apiVersion: ["), 0o600))
	for _, tt := range []struct{ name, config string }{
		{"missing file", filepath.Join(t.TempDir(), "missing")},
		{"invalid file", unusable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := newFakeFlate(t, "", "", 0)
			dir := t.TempDir()
			var stdout, stderr bytes.Buffer
			args := []string{"--mode", "auto", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", tt.config}
			require.Zero(t, cli.Run(args, nil, &stdout, &stderr))
			require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), `"status":"fallback"`)
			for _, report := range []string{stdout.String(), readFile(t, filepath.Join(dir, "comment.md")), readFile(t, filepath.Join(dir, "report-full.md"))} {
				require.True(t, strings.HasPrefix(report, "⚠️ **Live check skipped:** no usable kubeconfig. This report is offline only.\n\n"), report)
				require.NotContains(t, report, "could not reach the cluster at `unknown`")
			}
		})
	}
}
