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

// lookupIP resolves localhost; tests replace it.
var lookupIP = net.LookupIP

// loopbackHost reports whether host is a loopback address, or is localhost and
// every address it resolves to is loopback.
func loopbackHost(host string) bool {
	if host != "localhost" {
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	addrs, err := lookupIP(host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, addr := range addrs {
		if !addr.IsLoopback() {
			return false
		}
	}
	return true
}

// serverOf returns the server URL of a kubeconfig's current context cluster.
func serverOf(config clientcmdapi.Config, wantCluster string) (*url.URL, error) {
	current, ok := config.Contexts[config.CurrentContext]
	if !ok {
		return nil, fmt.Errorf("%w: current context %q is missing", errNotHarness, config.CurrentContext)
	}
	if wantCluster != "" && current.Cluster != wantCluster {
		return nil, fmt.Errorf("%w: context %q does not use cluster %q", errNotHarness, config.CurrentContext, wantCluster)
	}
	cluster, ok := config.Clusters[current.Cluster]
	if !ok {
		return nil, fmt.Errorf("%w: cluster %q is missing", errNotHarness, current.Cluster)
	}
	server, err := url.Parse(cluster.Server)
	if err != nil || server.Host == "" {
		return nil, fmt.Errorf("%w: server URL is invalid", errNotHarness)
	}
	if !loopbackHost(server.Hostname()) {
		return nil, fmt.Errorf("%w: server host %q is not loopback", errNotHarness, server.Hostname())
	}
	return server, nil
}

// checkKubeconfig refuses a kubeconfig whose current context or cluster is not
// the harness's, or whose server is not on loopback.
func checkKubeconfig(config clientcmdapi.Config) error {
	if config.CurrentContext != harnessContext {
		return fmt.Errorf("%w: current context is %q, want %q", errNotHarness, config.CurrentContext, harnessContext)
	}
	_, err := serverOf(config, harnessCluster)
	return err
}

// checkAdminKubeconfig refuses an admin kubeconfig whose server is not
// loopback or is not the reader's server. Kind names the admin context
// kind-fluxplan-live, so the context name is not checked; the server is.
func checkAdminKubeconfig(admin, reader clientcmdapi.Config) error {
	readerServer, err := serverOf(reader, "")
	if err != nil {
		return err
	}
	adminServer, err := serverOf(admin, "")
	if err != nil {
		return err
	}
	if adminServer.Scheme != readerServer.Scheme || adminServer.Host != readerServer.Host {
		return fmt.Errorf("%w: the admin server %q is not the reader's server %q", errNotHarness, adminServer.Host, readerServer.Host)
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
