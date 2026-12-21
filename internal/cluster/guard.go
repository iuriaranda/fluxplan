// Package cluster provides guarded Kubernetes API access.
package cluster

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
)

// ErrBlocked identifies requests rejected before reaching the transport.
var ErrBlocked = errors.New("cluster request blocked")

// Guard wraps the transport used for Kubernetes API requests.
func Guard(rt http.RoundTripper) http.RoundTripper { return guarded{rt} }

type guarded struct{ inner http.RoundTripper }

func (g guarded) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL == nil || req.URL.Opaque != "" || hasUnsafeHeaders(req.Header) || ambiguousPath(req.URL) || blockedResourcePath(req.URL.Path) {
		return reject(req)
	}
	switch req.Method {
	case http.MethodGet:
	case http.MethodPatch:
		query, err := url.ParseQuery(req.URL.RawQuery)
		dryRun := query["dryRun"]
		if err != nil || len(dryRun) != 1 || dryRun[0] != "All" || !isApply(req.Header) {
			return reject(req)
		}
	default:
		return reject(req)
	}
	return g.inner.RoundTrip(req)
}

func reject(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	return nil, ErrBlocked
}

func hasUnsafeHeaders(headers http.Header) bool {
	for name, values := range headers {
		switch strings.ToLower(name) {
		case "x-http-method-override", "x-method-override", "x-http-method", "upgrade":
			return true
		case "connection":
			for _, value := range values {
				for option := range strings.SplitSeq(value, ",") {
					if strings.EqualFold(strings.TrimSpace(option), "upgrade") {
						return true
					}
				}
			}
		}
	}
	return false
}

func isApply(headers http.Header) bool {
	count := 0
	for name, values := range headers {
		if strings.EqualFold(name, "Content-Type") {
			if len(values) != 1 || values[0] != "application/apply-patch+yaml" {
				return false
			}
			count++
		}
	}
	return count == 1
}

// ambiguousPath reports a path that the guard and the API server could read
// differently. Go sends the escaped path as written, and kube-apiserver splits
// it as received without cleaning it. A decoded "." or ".." segment, which
// includes %2e forms, or an encoded slash would make the guard guess, so the
// request is refused.
func ambiguousPath(u *url.URL) bool {
	if slices.ContainsFunc(strings.Split(u.Path, "/"), func(segment string) bool { return segment == "." || segment == ".." }) {
		return true
	}
	return strings.Contains(strings.ToUpper(u.EscapedPath()), "%2F")
}

func blockedResourcePath(requestPath string) bool {
	// Check the decoded, normalized path, including servers behind a URL prefix.
	segments := strings.Split(path.Clean(requestPath), "/")
	for i := 0; i+2 < len(segments); i++ {
		if segments[i] != "api" || segments[i+1] != "v1" {
			continue
		}
		resource := segments[i+2:]
		// Proxy endpoints forward requests to a backend that may ignore dryRun.
		if resource[0] == "proxy" {
			return true
		}
		if resource[0] == "watch" {
			resource = resource[1:]
		}
		if len(resource) >= 3 && resource[0] == "namespaces" {
			resource = resource[2:]
		}
		if len(resource) >= 3 && resource[2] == "proxy" {
			switch resource[0] {
			case "pods", "services", "nodes":
				return true
			}
		}
		if len(resource) > 0 && resource[0] == "secrets" {
			return true
		}
	}
	return false
}
