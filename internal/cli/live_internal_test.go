package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWriteLiveOutputs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outputs")
	require.NoError(t, os.WriteFile(path, []byte("existing=kept\n"), 0o600))
	var stderr bytes.Buffer
	writeLiveOutputs(path, liveCheck{Status: liveFailed, Reason: "refused\r\nspoof=yes\u2028\x00spoofed"}, &stderr)
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, string(got) == "existing=kept\nlive-status=failed\nlive-status-reason=refused  spoof=yes  spoofed\n", "output must append two single-line values")
	require.Empty(t, stderr.String())
}

func TestAutoProbeDeadline(t *testing.T) {
	previous := liveProbeTimeout
	liveProbeTimeout = 0
	t.Cleanup(func() { liveProbeTimeout = previous })
	path := filepath.Join(t.TempDir(), "config")
	const config = `apiVersion: v1
kind: Config
current-context: test
contexts:
- name: test
  context: {cluster: test}
clusters:
- name: test
  cluster: {server: "http://127.0.0.1:12345"}
`
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	// The request context is expired before Probe can dial.
	live := selectLive("auto", path, "")
	require.Equal(t, liveFallback, live.Status)
	require.Equal(t, "the connection timed out", live.Reason)
}
