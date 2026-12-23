//go:build live

package live_test

import (
	"errors"
	"net"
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
		{"other cluster", "other-cluster", "https://127.0.0.1:6443", false},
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
	config.Contexts["other-cluster"] = &clientcmdapi.Context{Cluster: "fluxplan-live"}
	config.CurrentContext = "other-cluster"
	require.ErrorIs(t, checkKubeconfig(config), errNotHarness)
}

// adminKubeconfigFor builds a kubeconfig like kind's admin file: its context
// is named kind-fluxplan-live, not fluxplan-ci.
func adminKubeconfigFor(server string) clientcmdapi.Config {
	config := clientcmdapi.NewConfig()
	config.Clusters["kind-fluxplan-live"] = &clientcmdapi.Cluster{Server: server}
	config.Contexts["kind-fluxplan-live"] = &clientcmdapi.Context{Cluster: "kind-fluxplan-live"}
	config.CurrentContext = "kind-fluxplan-live"
	return *config
}

func TestCheckAdminKubeconfigAcceptsOnlyTheReadersLoopbackServer(t *testing.T) {
	reader := kubeconfig("fluxplan-live", "https://127.0.0.1:6443")
	for _, tt := range []struct {
		name   string
		admin  clientcmdapi.Config
		reader clientcmdapi.Config
		ok     bool
	}{
		{"same server", adminKubeconfigFor("https://127.0.0.1:6443"), reader, true},
		{"another port", adminKubeconfigFor("https://127.0.0.1:6444"), reader, false},
		{"another host", adminKubeconfigFor("https://127.0.0.2:6443"), reader, false},
		{"remote admin and reader", adminKubeconfigFor("https://10.0.0.1:6443"), kubeconfig("fluxplan-live", "https://10.0.0.1:6443"), false},
		{"named host", adminKubeconfigFor("https://api.example.test:6443"), kubeconfig("fluxplan-live", "https://api.example.test:6443"), false},
		{"no current context", func() clientcmdapi.Config {
			config := adminKubeconfigFor("https://127.0.0.1:6443")
			config.CurrentContext = ""
			return config
		}(), reader, false},
		{"invalid reader", adminKubeconfigFor("https://127.0.0.1:6443"), clientcmdapi.Config{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := checkAdminKubeconfig(tt.admin, tt.reader)
			if tt.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, errNotHarness)
			}
		})
	}
}

func TestCheckLocalhostMustResolveOnlyToLoopbackAddresses(t *testing.T) {
	original := lookupIP
	t.Cleanup(func() { lookupIP = original })
	for _, tt := range []struct {
		name  string
		addrs []net.IP
		err   error
		ok    bool
	}{
		{"loopback only", []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}, nil, true},
		{"one remote address", []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("10.0.0.1")}, nil, false},
		{"no address", nil, nil, false},
		{"lookup failure", nil, errors.New("no such host"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lookupIP = func(string) ([]net.IP, error) { return tt.addrs, tt.err }
			err := checkKubeconfig(kubeconfig("fluxplan-live", "https://localhost:6443"))
			if tt.ok {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, errNotHarness)
			}
		})
	}
}
