package cli

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/openapi/openapitest"
)

type catalogRequestCounter int

func (c *catalogRequestCounter) RoundTrip(*http.Request) (*http.Response, error) {
	*c++
	return nil, errors.New("unexpected schema catalog request")
}

func TestOpenAPIValidationAvoidsCatalog(t *testing.T) {
	var requests []string
	var catalog catalogRequestCounter
	dir := t.TempDir()
	opts := validationOptions{version: defaultKubernetesVersion, transport: &catalog,
		clusterSchemas: func() (string, *clusterSchemaReport, func()) { return dir, &clusterSchemaReport{}, func() {} },
		openAPI: func(_ context.Context, path string) ([]byte, error) {
			requests = append(requests, path)
			if path == "" {
				return []byte(`{"paths":{"api/v1":{"serverRelativeURL":"/openapi/v3/api/v1?hash=abc"}}}`), nil
			}
			require.Equal(t, "api/v1", path)
			return []byte(`{"components":{"schemas":{"ConfigMap":{"x-kubernetes-group-version-kind":[{"group":"","version":"v1","kind":"ConfigMap"}],"properties":{"data":{"$ref":"#/components/schemas/Fields"}}},"Fields":{"required":["clusterOnly"]}}}}`), nil
		}}
	input := "apiVersion: v1\nkind: ConfigMap\ndata: {}\n---\napiVersion: v1\nkind: ConfigMap\ndata: {clusterOnly: yes}\n---\napiVersion: example.org/v1\nkind: Unknown\n"
	report := opts.validate(strings.NewReader(input))
	require.Empty(t, report.Reason)
	require.Empty(t, report.OpenAPIUnavailable)
	require.Equal(t, 2, report.Checked)
	require.Equal(t, 1, report.Invalid)
	require.Equal(t, 1, report.Skipped)
	require.Equal(t, "/data", report.Errors[0].Path)
	require.Equal(t, []string{"", "api/v1"}, requests)
	require.Zero(t, catalog)
}

type fallbackCatalog struct{ urls []string }

func (c *fallbackCatalog) RoundTrip(req *http.Request) (*http.Response, error) {
	c.urls = append(c.urls, req.URL.String())
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"type":"object","required":["fromFallback"]}`)), Header: make(http.Header), Request: req}, nil
}

func TestOpenAPIReadFailureUsesPinnedCatalog(t *testing.T) {
	for _, failed := range []string{"index", "group"} {
		t.Run(failed, func(t *testing.T) {
			dir := t.TempDir()
			catalog := &fallbackCatalog{}
			opts := validationOptions{version: defaultKubernetesVersion, transport: catalog,
				clusterSchemas: func() (string, *clusterSchemaReport, func()) { return dir, &clusterSchemaReport{}, func() {} },
				openAPI: func(_ context.Context, path string) ([]byte, error) {
					if path == "" && failed == "group" {
						return []byte(`{"paths":{"api/v1":{}}}`), nil
					}
					return nil, errors.New("the server answered HTTP 503")
				}}
			report := opts.validate(strings.NewReader("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: demo}\n"))
			require.Empty(t, report.Reason)
			require.Equal(t, 1, report.Invalid)
			require.Equal(t, "the server answered HTTP 503", report.OpenAPIUnavailable)
			require.Contains(t, report.Errors[0].Message, "fromFallback")
			require.Equal(t, []string{"https://raw.githubusercontent.com/yannh/kubernetes-json-schema/" + kubernetesSchemaCommit + "/v" + defaultKubernetesVersion + "-standalone/configmap-v1.json"}, catalog.urls)
		})
	}
}

func TestOpenAPICompilesKubernetesDeployment(t *testing.T) {
	paths, err := openapitest.NewEmbeddedFileClient().Paths()
	require.NoError(t, err)
	v := openAPIValidation{groups: make(map[string]*openAPIGroup), read: func(_ context.Context, path string) ([]byte, error) {
		if path == "" {
			return []byte(`{"paths":{"apis/apps/v1":{}}}`), nil
		}
		return paths[path].Schema("application/json")
	}}
	schema, err := v.schema("apps", "v1", "Deployment")
	require.NoError(t, err)
	require.NotNil(t, schema)
	good := map[string]any{"spec": map[string]any{"selector": map[string]any{}, "template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "web", "image": "example"}}}}}}
	require.NoError(t, schema.Validate(good))
	good["spec"].(map[string]any)["replicas"] = "many"
	require.Error(t, schema.Validate(good))
}
