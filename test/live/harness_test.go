//go:build live

package live_test

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// errNotHarness means the kubeconfig is not the harness's reader file.
var errNotHarness = errors.New("not the live harness cluster")

const (
	harnessCluster = "fluxplan-live"
	harnessContext = "fluxplan-ci"
	harnessUser    = "system:serviceaccount:fluxplan-live:fluxplan-ci"
)

// checkKubeconfig refuses a kubeconfig whose current context or cluster is not
// the harness's, or whose server is not on loopback.
func checkKubeconfig(config clientcmdapi.Config) error {
	if config.CurrentContext != harnessContext {
		return fmt.Errorf("%w: current context is %q, want %q", errNotHarness, config.CurrentContext, harnessContext)
	}
	current, ok := config.Contexts[config.CurrentContext]
	if !ok || current.Cluster != harnessCluster {
		return fmt.Errorf("%w: context %q does not use cluster %q", errNotHarness, harnessContext, harnessCluster)
	}
	cluster, ok := config.Clusters[current.Cluster]
	if !ok {
		return fmt.Errorf("%w: cluster %q is missing", errNotHarness, harnessCluster)
	}
	server, err := url.Parse(cluster.Server)
	if err != nil {
		return fmt.Errorf("%w: server URL is invalid", errNotHarness)
	}
	host := server.Hostname()
	if host != "localhost" {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("%w: server host %q is not loopback", errNotHarness, host)
		}
	}
	return nil
}

func checkUsername(username string) error {
	if username != harnessUser {
		return fmt.Errorf("%w: authenticated as %q, want %q", errNotHarness, username, harnessUser)
	}
	return nil
}

func loadKubeconfig(path string) (clientcmdapi.Config, error) {
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: path}, &clientcmd.ConfigOverrides{}).RawConfig()
}

// adminKubeconfig is the kind admin kubeconfig next to the reader file.
func adminKubeconfig(t *testing.T) string {
	t.Helper()
	return filepath.Join(filepath.Dir(readerKubeconfig(t)), "admin.kubeconfig")
}
