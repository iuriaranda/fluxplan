package cluster

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func crdClient(t *testing.T, responses map[string]struct {
	status int
	body   string
}, requests *[]string) *Client {
	t.Helper()
	server, err := url.Parse("https://cluster.example/prefix")
	require.NoError(t, err)
	return &Client{server: server, http: &http.Client{Transport: Guard(probeTransport(func(r *http.Request) (*http.Response, error) {
		*requests = append(*requests, r.Method+" "+r.URL.RequestURI())
		response, ok := responses[r.URL.RequestURI()]
		if !ok {
			response = struct {
				status int
				body   string
			}{404, ""}
		}
		return &http.Response{StatusCode: response.status, Body: io.NopCloser(strings.NewReader(response.body)), Header: http.Header{}}, nil
	}))}}
}

const crdPage1 = `{"metadata":{"continue":"next token"},"items":[
 {"metadata":{"name":"widgets.example.com"},"spec":{"group":"example.com","names":{"kind":"Widget"},"versions":[
  {"name":"v1","served":true,"schema":{"openAPIV3Schema":{"type":"object","properties":{"spec":{"type":"object"}}}}},
  {"name":"v2","served":false}]}}]}`

const crdPage2 = `{"metadata":{},"items":[
 {"metadata":{"name":"gadgets.example.org"},"spec":{"group":"example.org","names":{"kind":"Gadget"},"versions":[
  {"name":"v1beta1","served":true,"schema":{"openAPIV3Schema":{"type":"object"}}}]}}]}`

func TestCustomResourceDefinitionsPagesWithGuardedGets(t *testing.T) {
	var requests []string
	client := crdClient(t, map[string]struct {
		status int
		body   string
	}{
		"/prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?limit=100":                     {200, crdPage1},
		"/prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?continue=next+token&limit=100": {200, crdPage2},
	}, &requests)

	crds, err := client.CustomResourceDefinitions(context.Background())
	require.NoError(t, err)
	require.Len(t, crds, 2)
	require.Equal(t, "widgets.example.com", crds[0].Name)
	require.Equal(t, "example.com", crds[0].Group)
	require.Equal(t, "Widget", crds[0].Kind)
	require.Len(t, crds[0].Versions, 1, "a version that is not served is left out")
	require.Equal(t, "v1", crds[0].Versions[0].Name)
	require.Equal(t, "object", crds[0].Versions[0].Schema["type"])
	require.Equal(t, "Gadget", crds[1].Kind)
	require.Equal(t, []string{
		"GET /prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?limit=100",
		"GET /prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?continue=next+token&limit=100",
	}, requests)
}

func TestCustomResourceDefinitionsReportsFixedReasons(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"forbidden", 403, "secret-canary", "the cluster refused the live read (HTTP 403)"},
		{"unauthorized", 401, "", "the cluster refused the live read (HTTP 401)"},
		{"not served", 404, "", "the server answered HTTP 404"},
		{"unreadable", 200, "<html>secret-canary", "the CustomResourceDefinition list could not be read"},
		{"too many pages", 200, `{"metadata":{"continue":"again"},"items":[]}`, "the CustomResourceDefinition list is too long"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var requests []string
			client := crdClient(t, map[string]struct {
				status int
				body   string
			}{
				"/prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?limit=100":                {tt.status, tt.body},
				"/prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?continue=again&limit=100": {tt.status, tt.body},
			}, &requests)
			_, err := client.CustomResourceDefinitions(context.Background())
			require.EqualError(t, err, tt.want)
			require.NotContains(t, err.Error(), "canary")
		})
	}
}

func TestCustomResourceDefinitionsErrorsKeepTheProbeKind(t *testing.T) {
	for status, want := range map[int]ProbeKind{401: Unauthorized, 403: Forbidden, 500: Unreachable} {
		var requests []string
		client := crdClient(t, map[string]struct {
			status int
			body   string
		}{"/prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?limit=100": {status, ""}}, &requests)
		_, err := client.CustomResourceDefinitions(context.Background())
		var listErr *ListError
		require.ErrorAs(t, err, &listErr)
		require.Equal(t, want, listErr.Kind)
	}
}

func TestCustomResourceDefinitionsCapsTheTotalSize(t *testing.T) {
	old := crdTotalBytes
	t.Cleanup(func() { crdTotalBytes = old })
	crdTotalBytes = int64(len(crdPage1)) + int64(len(crdPage2)) - 1
	var requests []string
	client := crdClient(t, map[string]struct {
		status int
		body   string
	}{
		"/prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?limit=100":                     {200, crdPage1},
		"/prefix/apis/apiextensions.k8s.io/v1/customresourcedefinitions?continue=next+token&limit=100": {200, crdPage2},
	}, &requests)
	_, err := client.CustomResourceDefinitions(context.Background())
	require.EqualError(t, err, "the CustomResourceDefinition list is too large")

	crdTotalBytes = int64(len(crdPage1)) + int64(len(crdPage2))
	crds, err := client.CustomResourceDefinitions(context.Background())
	require.NoError(t, err)
	require.Len(t, crds, 2)
}

func TestCustomResourceDefinitionsStopsOnCanceledContext(t *testing.T) {
	var requests []string
	client := crdClient(t, nil, &requests)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.CustomResourceDefinitions(ctx)
	require.Error(t, err)
}
