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

// singleLine turns every invisible rune into a space, including the
// Default_Ignorable_Code_Point characters that no Unicode category covers.
func TestSingleLineReplacesInvisibleRunesWithSpaces(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"variation selector":            {"a\ufe0fb", "a b"},
		"Hangul filler":                 {"a\u3164b", "a b"},
		"combining grapheme joiner":     {"a\u034fb", "a b"},
		"supplementary variation":       {"a\U000e0100b", "a b"},
		"format character":              {"a\u200bb", "a b"},
		"control and ANSI":              {"a\x1b[31m\x01b", "a b"},
		"line separator":                {"a\u2028b", "a b"},
		"visible text is unchanged":     {"cluster-1.example:6443", "cluster-1.example:6443"},
		"neighbours of the ranges stay": {"\u3163\u3165\ufe10", "\u3163\u3165\ufe10"},
		"edges are trimmed":             {"\ufe0f a \u3164", "a"},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, singleLine(tc.in))
		})
	}
}
