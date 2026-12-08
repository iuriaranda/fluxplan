package cluster_test

import (
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
)

func writeConfig(t *testing.T, server, auth string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config")
	contents := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
contexts:
- name: test
  context: {cluster: test, user: test}
clusters:
- name: test
  cluster: {server: %q}
users:
- name: test
  user: {%s}
`, server, auth)
	require.NoError(t, os.WriteFile(file, []byte(contents), 0o600))
	return file
}

func TestNewConfig(t *testing.T) {
	const canary = "synthetic-credential-canary"
	cert := base64.StdEncoding.EncodeToString([]byte(canary))
	file := writeConfig(t, "https://user:"+canary+"@127.0.0.1:12345/prefix?hidden="+canary,
		"token: "+canary+", client-certificate-data: "+cert+", client-key-data: "+cert)
	config, host, err := cluster.NewConfig(file, time.Second)
	require.True(t, err == nil, "explicit kubeconfig should load")
	require.NotNil(t, config)
	require.True(t, host == "https://127.0.0.1:12345", "display host must contain only scheme and authority")
	require.Equal(t, time.Second, config.Timeout)

	malformed := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(malformed, []byte("["+canary), 0o600))
	for _, path := range []string{"", malformed, malformed + ".missing", filepath.Dir(malformed)} {
		_, host, err := cluster.NewConfig(path, time.Second)
		require.True(t, err != nil && err.Error() == cluster.ErrKubeconfig.Error(), "load errors must use the fixed category")
		require.Empty(t, host)
	}
}

func TestNewConfigInstallsGuard(t *testing.T) {
	config, _, err := cluster.NewConfig(writeConfig(t, "http://127.0.0.1:12345", ""), time.Second)
	require.NoError(t, err)
	require.NotNil(t, config.WrapTransport, "client-go config must carry the guard")
	inner := &countingTransport{}
	req := httptest.NewRequest("DELETE", "http://127.0.0.1:12345/resource", nil)
	_, err = config.WrapTransport(inner).RoundTrip(req)
	require.ErrorIs(t, err, cluster.ErrBlocked)
	require.Zero(t, inner.calls)
}
