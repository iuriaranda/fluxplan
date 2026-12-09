//go:build live

package live_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// kubeconfig builds a kubeconfig like the harness's reader file, whose
// current context is fluxplan-ci and whose cluster is cluster.
func kubeconfig(cluster, server string) clientcmdapi.Config {
	config := clientcmdapi.NewConfig()
	config.Clusters[cluster] = &clientcmdapi.Cluster{Server: server}
	config.Contexts["fluxplan-ci"] = &clientcmdapi.Context{Cluster: cluster}
	config.CurrentContext = "fluxplan-ci"
	return *config

}

func TestCheckKubeconfigAcceptsOnlyTheHarnessCluster(t *testing.T) {
	for _, tt := range []struct {
		name, cluster, server string
		ok                    bool
	}{
		{"harness", "fluxplan-live", "https://127.0.0.1:6443", true},
		{"ipv6 loopback", "fluxplan-live", "https://[::1]:6443", true},
		{"localhost", "fluxplan-live", "https://localhost:6443", true},
		{"other cluster", "homelab", "https://127.0.0.1:6443", false},
		{"remote server", "fluxplan-live", "https://10.0.0.1:6443", false},
		{"named host", "fluxplan-live", "https://api.example.test:6443", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := checkKubeconfig(kubeconfig(tt.cluster, tt.server))
			if tt.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, errNotHarness)
			}
		})
	}
}

func TestCheckUsernameAcceptsOnlyTheTestIdentity(t *testing.T) {
	require.NoError(t, checkUsername("system:serviceaccount:fluxplan-live:fluxplan-ci"))
	for _, name := range []string{"", "kubernetes-admin", "system:serviceaccount:flux-system:kustomize-controller", "system:serviceaccount:fluxplan-live:other"} {
		require.True(t, errors.Is(checkUsername(name), errNotHarness), "%q must be refused", name)
	}
}

func TestCheckKubeconfigRefusesAnotherCurrentContext(t *testing.T) {
	config := kubeconfig("fluxplan-live", "https://127.0.0.1:6443")
	config.Contexts["homelab"] = &clientcmdapi.Context{Cluster: "fluxplan-live"}
	config.CurrentContext = "homelab"
	require.ErrorIs(t, checkKubeconfig(config), errNotHarness)
}
