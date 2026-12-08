package cluster

import (
	"errors"
	"net/url"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// ErrKubeconfig identifies a kubeconfig that could not be used.
var ErrKubeconfig = errors.New("the kubeconfig could not be loaded")

// NewConfig loads a kubeconfig from the explicit path and guards its transport.
func NewConfig(kubeconfigPath string, timeout time.Duration) (*rest.Config, string, error) {
	if kubeconfigPath == "" {
		return nil, "", ErrKubeconfig
	}
	rules := &clientcmd.ClientConfigLoadingRules{ExplicitPath: kubeconfigPath}
	raw, err := rules.Load()
	if err != nil {
		return nil, "", ErrKubeconfig
	}
	config, err := clientcmd.NewNonInteractiveClientConfig(*raw, raw.CurrentContext, &clientcmd.ConfigOverrides{}, rules).ClientConfig()
	if err != nil {
		return nil, "", ErrKubeconfig
	}
	server, err := url.Parse(config.Host)
	if err != nil || server.Hostname() == "" || (server.Scheme != "https" && server.Scheme != "http") {
		return nil, "", ErrKubeconfig
	}
	config.Timeout = timeout
	config.Wrap(Guard)
	return config, server.Scheme + "://" + server.Host, nil
}
