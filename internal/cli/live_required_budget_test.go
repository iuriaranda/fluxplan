package cli_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestLiveRequiredBannerCountsAgainstCommentBudget(t *testing.T) {
	const budget = 160
	fake := newFakeFlate(t, "", "", 0)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--mode", "live", "--path", t.TempDir(), "--flate", fake.path, "--output-dir", dir, "--max-comment-bytes", "160", "--kubeconfig", filepath.Join(t.TempDir(), "missing")}
	require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr))
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.True(t, strings.HasPrefix(comment, "❌ **The live check failed:**"))
	require.LessOrEqual(t, len(comment), budget)
}
