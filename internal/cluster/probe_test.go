package cluster

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

type probeTransport func(*http.Request) (*http.Response, error)

func (f probeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbe(t *testing.T) {
	const canary = "synthetic-credential-canary"
	for _, tt := range []struct {
		name                      string
		versionStatus, listStatus int
		transportError            error
		want                      ProbeResult
	}{
		{"success", 200, 200, nil, ProbeResult{Kind: Reachable, Version: "v1.29.4+_preview-01abcdefghijklmnopqrstu"}},
		{"unauthorized version", 401, 0, nil, ProbeResult{Kind: Unauthorized, Reason: "the cluster refused the live read (HTTP 401)"}},
		{"forbidden list", 200, 403, nil, ProbeResult{Kind: Forbidden, Reason: "the cluster refused the live read (HTTP 403)", Version: "v1.29.4+_preview-01abcdefghijklmnopqrstu"}},
		{"unavailable", 503, 0, nil, ProbeResult{Kind: Unreachable, Reason: "the server answered HTTP 503"}},
		{"unexpected", 200, 302, nil, ProbeResult{Kind: Unreachable, Reason: "the server answered HTTP 302", Version: "v1.29.4+_preview-01abcdefghijklmnopqrstu"}},
		{"refused", 0, 0, syscall.ECONNREFUSED, ProbeResult{Kind: Unreachable, Reason: "the connection was refused"}},
		{"deadline", 0, 0, context.DeadlineExceeded, ProbeResult{Kind: Unreachable, Reason: "the connection timed out"}},
		{"DNS", 0, 0, &net.DNSError{Err: canary}, ProbeResult{Kind: Unreachable, Reason: "DNS lookup failed"}},
		{"TLS", 0, 0, x509.UnknownAuthorityError{}, ProbeResult{Kind: Unreachable, Reason: "TLS verification failed"}},
		{"other", 0, 0, errors.New(canary), ProbeResult{Kind: Unreachable, Reason: "the connection failed"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server, err := url.Parse("http://user:" + canary + "@127.0.0.1:12345/prefix")
			require.True(t, err == nil)
			var requests []string
			client := Client{server: server, http: &http.Client{Transport: Guard(probeTransport(func(r *http.Request) (*http.Response, error) {
				require.Equal(t, "GET", r.Method)
				requests = append(requests, r.URL.RequestURI())
				if tt.transportError != nil {
					return nil, tt.transportError
				}
				status, body := tt.versionStatus, `{"gitVersion":"v1.29.4+_<preview>-01abcdefghijklmnopqrstuvwxyz0123456789","major":"ignored"}`
				if len(requests) > 1 {
					status, body = tt.listStatus, "{}"
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))}}
			result := client.Probe(t.Context())
			require.False(t, strings.Contains(result.Reason+result.Version, canary), "probe exposed credentials")
			require.Equal(t, tt.want, result)
			expected := []string{"/prefix/version"}
			if tt.listStatus != 0 {
				expected = append(expected, "/prefix/api/v1/namespaces?limit=1")
			}
			require.Equal(t, expected, requests)
		})
	}
}
