package cluster_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
)

type countingTransport struct{ calls int }

func (rt *countingTransport) RoundTrip(_ *http.Request) (*http.Response, error) {
	rt.calls++
	return &http.Response{StatusCode: http.StatusOK}, nil
}

func TestGuard(t *testing.T) {
	const apply = "application/apply-patch+yaml"
	type guardCase struct {
		name, method, target, contentType, header, value string
		allowed                                          bool
	}
	tests := []guardCase{
		{"get", "GET", "/version", "", "", "", true},
		{"list", "GET", "/api/v1/namespaces?limit=1", "", "", "", true},
		{"watch", "GET", "/api/v1/watch/pods", "", "", "", true},
		{"dry-run apply", "PATCH", "/pods?dryRun=All", apply, "", "", true},
		{"missing dryRun", "PATCH", "/pods", apply, "", "", false},
		{"empty dryRun", "PATCH", "/pods?dryRun=", apply, "", "", false},
		{"none dryRun", "PATCH", "/pods?dryRun=none", apply, "", "", false},
		{"lowercase dryRun", "PATCH", "/pods?dryRun=all", apply, "", "", false},
		{"duplicate dryRun", "PATCH", "/pods?dryRun=All&dryRun=", apply, "", "", false},
		{"duplicate All", "PATCH", "/pods?dryRun=All&dryRun=All", apply, "", "", false},
		{"malformed query", "PATCH", "/pods?dryRun=All&dryRun=%ZZ", apply, "", "", false},
		{"merge dry-run", "PATCH", "/pods?dryRun=All", "application/merge-patch+json", "", "", false},
		{"strategic dry-run", "PATCH", "/pods?dryRun=All", "application/strategic-merge-patch+json", "", "", false},
		{"JSON dry-run", "PATCH", "/pods?dryRun=All", "application/json-patch+json", "", "", false},
		{"parameterized apply", "PATCH", "/pods?dryRun=All", apply + "; charset=utf-8", "", "", false},
		{"override", "GET", "/pods", "", "X-HTTP-Method-Override", "DELETE", false},
		{"alternate override", "GET", "/pods", "", "x-method-override", "", false},
		{"method header", "GET", "/pods", "", "X-HTTP-Method", "POST", false},
		{"upgrade", "GET", "/pods/p/exec", "", "Upgrade", "websocket", false},
		{"connection upgrade", "GET", "/pods/p/attach", "", "Connection", "keep-alive, UpGrAdE", false},
		{"core secrets", "GET", "/api/v1/secrets", "", "", "", false},
		{"namespaced secret", "GET", "/api/v1/namespaces/ns/secrets/name", "", "", "", false},
		{"watch secrets", "GET", "/api/v1/watch/secrets", "", "", "", false},
		{"watch namespaced secrets", "GET", "/api/v1/watch/namespaces/ns/secrets/name", "", "", "", false},
		{"escaped secrets", "GET", "/prefix/api/v1/namespaces/ns/%73ecrets/name", "", "", "", false},
		{"other secrets resource", "GET", "/apis/example.test/v1/secrets", "", "", "", true},
		{"dry-run apply secret", "PATCH", "/api/v1/namespaces/ns/secrets/name?dryRun=All&fieldManager=fluxplan", apply, "", "", false},
		{"dry-run apply secrets collection", "PATCH", "/api/v1/secrets?dryRun=All", apply, "", "", false},
		{"dry-run apply escaped secret", "PATCH", "/prefix/api/v1/namespaces/ns/%73ecrets/name?dryRun=All", apply, "", "", false},
	}
	for _, tc := range []struct {
		target  string
		allowed bool
	}{
		{"/api/v1/namespaces/ns/pods/p/proxy", false},
		{"/api/v1/namespaces/ns/pods/p/proxy/path", false},
		{"/api/v1/namespaces/ns/services/s/proxy", false},
		{"/api/v1/namespaces/ns/services/s/proxy/path", false},
		{"/api/v1/nodes/n/proxy", false},
		{"/api/v1/nodes/n/proxy/path", false},
		{"/api/v1/proxy", false},
		{"/api/v1/proxy/path", false},
		{"/prefix/api//v1/nodes/n/%70roxy/path", false},
		{"/api/v1/namespaces/ns/pods/proxy", true},
		{"/api/v1/namespaces/ns/services/proxy", true},
		{"/api/v1/nodes/proxy", true},
	} {
		tests = append(tests,
			guardCase{"GET " + tc.target, "GET", tc.target, "", "", "", tc.allowed},
			guardCase{"PATCH " + tc.target, "PATCH", tc.target + "?dryRun=All", apply, "", "", tc.allowed},
		)
	}
	for _, method := range []string{"POST", "PUT", "DELETE", "HEAD", "OPTIONS", "CONNECT", "TRACE", "get", "patch", "BREW"} {
		for _, query := range []string{"", "?dryRun=All"} {
			tests = append(tests, guardCase{method + query, method, "/pods" + query, apply, "", "", false})
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "http://127.0.0.1"+tt.target, nil)
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			if tt.header != "" {
				req.Header[tt.header] = []string{tt.value}
			}
			inner := &countingTransport{}
			_, err := cluster.Guard(inner).RoundTrip(req)
			if tt.allowed {
				require.NoError(t, err)
				require.Equal(t, 1, inner.calls)
			} else {
				require.ErrorIs(t, err, cluster.ErrBlocked)
				require.Zero(t, inner.calls)
			}
		})
	}
}

func TestGuardOpaqueRequest(t *testing.T) {
	inner := &countingTransport{}
	req := httptest.NewRequest("PATCH", "http://127.0.0.1/resource?dryRun=All", nil)
	req.URL.Opaque = "//127.0.0.1/other"
	req.Header.Set("Content-Type", "application/apply-patch+yaml")
	_, err := cluster.Guard(inner).RoundTrip(req)
	require.ErrorIs(t, err, cluster.ErrBlocked)
	require.Zero(t, inner.calls)
}

func TestGuardBlocksSecretPathsWithDotSegmentsAndDoubleSlashes(t *testing.T) {
	for _, target := range []string{
		"/api/v1/./secrets",
		"/api/v1/../v1/secrets",
		"/api//v1//secrets",
		"/api/v1//secrets",
		"/api/v1/namespaces/../secrets",
		"/api/v1/watch/./secrets",
		"/api/v1/namespaces/ns/./secrets/name",
		"//api/v1/secrets",
	} {
		t.Run(target, func(t *testing.T) {
			req := httptest.NewRequest("GET", "http://127.0.0.1"+target, nil)
			require.Equal(t, target, req.URL.Path, "the request must keep the unnormalized path")
			inner := &countingTransport{}
			_, err := cluster.Guard(inner).RoundTrip(req)
			require.ErrorIs(t, err, cluster.ErrBlocked)
			require.Zero(t, inner.calls)
		})
	}
}

// The guard must not depend on how the API server reads a path. Go sends the
// escaped path as written, and kube-apiserver splits it without cleaning it,
// so a path with a dot segment or an encoded slash is refused outright.
func TestGuardRefusesPathsItWouldHaveToGuessAbout(t *testing.T) {
	for _, target := range []string{
		"/api/v1/secrets/..",
		"/api/v1/secrets/.",
		"/api/v1/namespaces/x/../secrets",
		"/api/v1/namespaces/x/./pods",
		"/api/v1/namespaces/x/pods/..",
		"/api/v1/namespaces/x/pods/.",
		"/api/v1/namespaces/x/%2e%2e/secrets",
		"/api/v1/namespaces/x/%2E%2E/secrets",
		"/api/v1/namespaces/x/%2e./pods",
		"/api/v1/namespaces/x/.%2e/pods",
		"/api/v1/namespaces/x/%2e/pods",
		"/api/v1/secrets/%2e%2e",
		"/api/v1/namespaces/x%2Fsecrets",
		"/api/v1/namespaces/x%2fsecrets/name",
		"/api/v1/namespaces/x/pods%2F..%2Fsecrets",
		"/api/v1%2Fsecrets",
		"/api/v1/namespaces/x/pods%2fy",
		"/api/v1/namespaces/x/pods%2Fy",
		"/prefix/%2F/api/v1/pods",
		"/api/v1/secrets/..?dryRun=All",
	} {
		for _, method := range []string{"GET", "PATCH"} {
			t.Run(method+" "+target, func(t *testing.T) {
				req := httptest.NewRequest(method, "http://127.0.0.1"+target, nil)
				if method == "PATCH" {
					req.Header.Set("Content-Type", "application/apply-patch+yaml")
					req.URL.RawQuery = "dryRun=All"
				}
				inner := &countingTransport{}
				_, err := cluster.Guard(inner).RoundTrip(req)
				require.ErrorIs(t, err, cluster.ErrBlocked)
				require.Zero(t, inner.calls)
			})
		}
	}
}

func TestGuardKeepsOrdinaryRequests(t *testing.T) {
	for _, target := range []string{
		"/version",
		"/api",
		"/apis",
		"/api/v1/namespaces?limit=1",
		"/api/v1/namespaces/x/pods",
		"/api/v1/namespaces/x/pods/my-pod",
		"/api/v1/namespaces/a.b/pods/my..pod",
		"/api/v1/namespaces/x/pods/.hidden",
		"/api/v1/namespaces/x/pods/name.",
		"/api/v1/namespaces/x/pods/a%2eb",
		"/apis/apps/v1/namespaces/x/deployments/api",
		"/prefix/api/v1/namespaces",
		"/api/v1/namespaces/x/pods/a%20b",
		"/api/v1/namespaces/x/pods/a%3Fb",
	} {
		t.Run(target, func(t *testing.T) {
			req := httptest.NewRequest("GET", "http://127.0.0.1"+target, nil)
			inner := &countingTransport{}
			_, err := cluster.Guard(inner).RoundTrip(req)
			require.NoError(t, err)
			require.Equal(t, 1, inner.calls)
		})
	}
}
