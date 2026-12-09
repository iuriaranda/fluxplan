package cluster

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"syscall"

	"net/http"
	"net/url"
	"sync"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

// ProbeKind describes the result of attempting the live read.
type ProbeKind uint8

// Probe outcomes distinguish connection errors from a refused live read.
const (
	Unreachable ProbeKind = iota
	Reachable
	Unauthorized
	Forbidden
)

// ProbeResult contains only safe diagnostics from a probe.
type ProbeResult struct {
	Kind    ProbeKind
	Reason  string
	Version string
}

// Client performs guarded cluster reads.
type Client struct {
	http   *http.Client
	server *url.URL
	config *rest.Config

	mu       sync.Mutex
	dynamic  dynamic.Interface
	versions map[string]*versionResources
}

// NewClient loads the kubeconfig and builds a client for live reads.
func NewClient(kubeconfigPath string, timeout time.Duration) (*Client, string, error) {
	config, host, err := NewConfig(kubeconfigPath, timeout)
	if err != nil {
		return nil, host, err
	}
	transport, err := rest.HTTPClientFor(config)
	if err != nil {
		return nil, host, ErrKubeconfig
	}
	transport.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	server, err := url.Parse(config.Host)
	if err != nil {
		return nil, host, ErrKubeconfig
	}
	config.QPS, config.Burst = readQPS, readBurst
	return &Client{http: transport, server: server, config: config, versions: map[string]*versionResources{}}, host, nil
}

// namespaceReadPath is the live read permission check (list namespaces).
const namespaceReadPath = "/api/v1/namespaces"
const namespaceReadQuery = "limit=1"

var unsafeVersion = regexp.MustCompile(`[^A-Za-z0-9.+_-]`)

// Probe requests the server version and checks permission to list namespaces.
func (c *Client) Probe(ctx context.Context) ProbeResult {
	resp, result := c.get(ctx, "/version", "")
	if result.Kind != Reachable {
		return result
	}
	var version struct {
		GitVersion string `json:"gitVersion"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&version)
	_ = resp.Body.Close()
	if decodeErr != nil {
		if ctx.Err() != nil {
			return connectionFailure(ctx.Err())
		}
		return ProbeResult{Kind: Unreachable, Reason: "the server returned an unreadable Kubernetes version"}
	}

	resp, result = c.get(ctx, namespaceReadPath, namespaceReadQuery)
	if resp != nil {
		_ = resp.Body.Close()
	}
	result.Version = unsafeVersion.ReplaceAllString(version.GitVersion, "")
	if len(result.Version) > 40 {
		result.Version = result.Version[:40]
	}
	return result
}

func (c *Client) get(ctx context.Context, route, query string) (*http.Response, ProbeResult) {
	endpoint := c.server.JoinPath(route)
	endpoint.RawQuery, endpoint.ForceQuery = query, false
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, connectionFailure(err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, connectionFailure(err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp, ProbeResult{Kind: Reachable}
	}
	_ = resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return nil, ProbeResult{Kind: Unauthorized, Reason: "the cluster refused the live read (HTTP 401)"}
	case http.StatusForbidden:
		return nil, ProbeResult{Kind: Forbidden, Reason: "the cluster refused the live read (HTTP 403)"}
	default:
		return nil, ProbeResult{Kind: Unreachable, Reason: fmt.Sprintf("the server answered HTTP %03d", resp.StatusCode)}
	}
}

func connectionFailure(err error) ProbeResult {
	var network net.Error
	var dns *net.DNSError
	var tlsVerify *tls.CertificateVerificationError
	var unknownCA x509.UnknownAuthorityError
	var invalidCert x509.CertificateInvalidError
	var hostname x509.HostnameError
	reason := "the connection failed"
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		reason = "the connection was refused"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		reason = "the connection timed out"
	case errors.As(err, &dns):
		reason = "DNS lookup failed"
	case errors.As(err, &tlsVerify), errors.As(err, &unknownCA), errors.As(err, &invalidCert), errors.As(err, &hostname):
		reason = "TLS verification failed"
	}
	return ProbeResult{Kind: Unreachable, Reason: reason}
}
