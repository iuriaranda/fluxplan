package cli_test

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestLiveRequiredFailureSurvivesSecretListingFailure(t *testing.T) {
	repo := fixtureRepo(t)
	fake := fakeFlateSecrets(t, repo, flateResult{}, flateResult{stdout: "{}"}, flateResult{code: 7}, flateResult{})
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--flate", fake.path, "--path", repo, "--base", "main", "--output-dir", dir, "--mode", "live", "--kubeconfig", filepath.Join(t.TempDir(), "missing")}
	require.Equal(t, 1, cli.Run(args, nil, &stdout, &stderr))
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), `"status":"failed"`)
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), "Secrets could not be listed")
}
