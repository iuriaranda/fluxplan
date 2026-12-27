package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/openapi/openapitest"
)

const nullSchemaMirror = "testdata/null-schemas"

func validateCatalog(doc string) *validationReport {
	return validationOptions{version: "1.35.0", locations: []string{nullSchemaMirror}}.validate(strings.NewReader(doc))
}

func embeddedOpenAPIOptions(t *testing.T) validationOptions {
	t.Helper()
	paths, err := openapitest.NewEmbeddedFileClient().Paths()
	require.NoError(t, err)
	return validationOptions{
		version: defaultKubernetesVersion,
		clusterSchemas: func() (string, *clusterSchemaReport, func()) {
			return t.TempDir(), &clusterSchemaReport{}, func() {}
		},
		openAPI: func(_ context.Context, path string) ([]byte, error) {
			if path == "" {
				index := map[string]any{"paths": map[string]any{}}
				for name := range paths {
					index["paths"].(map[string]any)[name] = map[string]any{}
				}
				return json.Marshal(index)
			}
			group, ok := paths[path]
			if !ok {
				return nil, errInvalidOpenAPI
			}
			return group.Schema("application/json")
		},
	}
}

func requireValid(t *testing.T, report *validationReport) {
	t.Helper()
	require.Empty(t, report.Reason, "%+v", report)
	require.Equal(t, 1, report.Checked, "%+v", report)
	require.Zero(t, report.Invalid, "%+v", report.Errors)
	require.Empty(t, report.Errors)
}

func requireInvalidPath(t *testing.T, report *validationReport, path string) {
	t.Helper()
	require.Empty(t, report.Reason, "%+v", report)
	require.Equal(t, 1, report.Checked, "%+v", report)
	require.Equal(t, 1, report.Invalid, "%+v", report)
	require.NotEmpty(t, report.Errors)
	require.Equal(t, path, report.Errors[0].Path, "%+v", report.Errors)
}

const serviceAnnotationsNull = `apiVersion: v1
kind: Service
metadata:
  name: kube-state-metrics
  namespace: monitoring
  annotations: null
spec: {}
`

const daemonSetHTTPHeadersNull = `apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: kube-prometheus-stack-prometheus-node-exporter
  namespace: monitoring
spec:
  selector:
    matchLabels: {app: node-exporter}
  template:
    spec:
      containers:
      - name: node-exporter
        image: example
        livenessProbe:
          httpGet:
            path: /metrics
            port: 9100
            httpHeaders: null
`

const deploymentHostnameNull = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: pihole
  namespace: pihole
spec:
  selector:
    matchLabels: {app: pihole}
  template:
    spec:
      hostname: null
      containers:
      - name: pihole
        image: example
`

const deploymentEnvValueNull = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: operator
  namespace: tailscale
spec:
  selector:
    matchLabels: {app: operator}
  template:
    spec:
      containers:
      - name: operator
        image: example
        env:
        - name: FOO
          value: null
`

const deploymentHostnameWrongType = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: pihole
  namespace: pihole
spec:
  selector:
    matchLabels: {app: pihole}
  template:
    spec:
      hostname: [pihole]
      containers:
      - name: pihole
        image: example
`

func TestCatalogTreatsExplicitNullOptionalFieldsAsUnset(t *testing.T) {
	for _, tc := range []struct {
		name, doc string
	}{
		{"metadata.annotations", serviceAnnotationsNull},
		{"probe httpGet.httpHeaders", daemonSetHTTPHeadersNull},
		{"pod hostname", deploymentHostnameNull},
		{"container env value", deploymentEnvValueNull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireValid(t, validateCatalog(tc.doc))
		})
	}
}

func TestCatalogStillRejectsWrongNonNullType(t *testing.T) {
	requireInvalidPath(t, validateCatalog(deploymentHostnameWrongType), "/spec/template/spec/hostname")
}

func TestOpenAPITreatsExplicitNullOptionalFieldsAsUnset(t *testing.T) {
	opts := embeddedOpenAPIOptions(t)
	for _, tc := range []struct {
		name, doc string
	}{
		{"metadata.annotations", serviceAnnotationsNull},
		{"probe httpGet.httpHeaders", daemonSetHTTPHeadersNull},
		{"pod hostname", deploymentHostnameNull},
		{"container env value", deploymentEnvValueNull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireValid(t, opts.validate(strings.NewReader(tc.doc)))
		})
	}
}

func TestOpenAPIStillRejectsWrongNonNullType(t *testing.T) {
	opts := embeddedOpenAPIOptions(t)
	requireInvalidPath(t, opts.validate(strings.NewReader(deploymentHostnameWrongType)), "/spec/template/spec/hostname")
}

func TestOpenAPIStillRejectsRequiredNullContainers(t *testing.T) {
	opts := embeddedOpenAPIOptions(t)
	doc := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: pihole
  namespace: pihole
spec:
  selector:
    matchLabels: {app: pihole}
  template:
    spec:
      containers: null
`
	report := opts.validate(strings.NewReader(doc))
	require.Empty(t, report.Reason, "%+v", report)
	require.Equal(t, 1, report.Invalid, "%+v", report)
}

func TestCRDNullableNullRemainsValid(t *testing.T) {
	dir := t.TempDir()
	crd := cluster.CRD{
		Name:  "widgets.example.org",
		Group: "example.org",
		Kind:  "Widget",
		Versions: []cluster.CRDVersion{{
			Name: "v1",
			Schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"spec": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"note": map[string]any{"type": "string", "nullable": true},
						},
					},
				},
			},
		}},
	}
	report := writeCRDSchemas(dir, []cluster.CRD{crd})
	require.Zero(t, report.Unconvertible, "%+v", report.Details)
	doc := "apiVersion: example.org/v1\nkind: Widget\nmetadata: {name: demo}\nspec: {note: null}\n"
	requireValid(t, validationOptions{version: "1.35.0", locations: []string{crdSchemaLocation(dir)}}.validate(strings.NewReader(doc)))
}
