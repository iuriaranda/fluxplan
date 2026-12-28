package cli_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

const flateLogWithHeading = "some flate output\n### Cluster\nmore flate output\n"

func TestFailedRenderWithHeadingInLogKeepsLiveSection(t *testing.T) {
	for _, mode := range []string{"auto", "live"} {
		t.Run(mode, func(t *testing.T) {
			fake := newFakeFlate(t, flateLogWithHeading, "", 1)
			dir := t.TempDir()
			var stdout, stderr bytes.Buffer
			args := []string{"--mode", mode, "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", filepath.Join(t.TempDir(), "missing")}
			require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr))
			for _, report := range []string{readFile(t, filepath.Join(dir, "comment.md")), readFile(t, filepath.Join(dir, "report-full.md"))} {
				require.Contains(t, report, "Render check failed")
				require.Equal(t, 2, strings.Count(report, "### Cluster"), "the real Cluster section is missing (only the log's copy is there):\n"+report)
				require.NotContains(t, report, "### Live checks")
				if mode == "auto" {
					require.Contains(t, report, "Skipped: no usable kubeconfig")
				} else {
					require.Contains(t, report, "Failed: the kubeconfig could not be loaded")
				}
			}
		})
	}
}

func TestFailedRenderAddsLiveSectionToCommentAndFullIndependently(t *testing.T) {
	fake := newFakeFlate(t, flateLogWithHeading, "", 1)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "auto", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", filepath.Join(t.TempDir(), "missing")}
	require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr))
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	// The log copy sits inside a code fence, the real section follows the fence.
	for name, report := range map[string]string{"comment": comment, "full": full} {
		fenceEnd := strings.LastIndex(report, "```")
		require.Greater(t, fenceEnd, 0, name)
		require.Contains(t, report, "### Cluster", "the real Cluster section is missing from the "+name)
		require.Less(t, strings.Index(report, "### Cluster"), strings.Index(report, "```"), "the Cluster section belongs near the beginning of the "+name)
	}
}

func TestCommentBudgetDoesNotHideLiveSectionInFullReport(t *testing.T) {
	fake := newFakeFlate(t, flateLogWithHeading, "", 1)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "auto", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--kubeconfig", filepath.Join(t.TempDir(), "missing"), "--max-comment-bytes", "250"}
	require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr))
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	require.LessOrEqual(t, len(comment), 250)
	require.Equal(t, 1, strings.Count(comment, "### Cluster"), "the comment keeps only the log's copy of the heading")
	require.Equal(t, 2, strings.Count(full, "### Cluster"), "the full report must still get the real Cluster section:\n"+full)
	require.NotContains(t, comment, "### Live checks")
	require.NotContains(t, full, "### Live checks")
}
