package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

func convertJSON(t *testing.T, schema string) (string, error) {
	t.Helper()
	var input map[string]any
	require.NoError(t, json.Unmarshal([]byte(schema), &input))
	out, err := convertCRDSchema(input)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(out)
	require.NoError(t, err)
	return string(encoded), nil
}

func TestConvertCRDSchema(t *testing.T) {
	const draft = `"$schema":"http://json-schema.org/draft-07/schema#"`
	for _, tt := range []struct{ name, in, want string }{
		{"root gets a type and the draft",
			`{"properties":{"spec":{"type":"object"}}}`,
			`{` + draft + `,"type":"object","properties":{"spec":{"type":"object"}}}`},
		{"int or string keeps anyOf and loses the extension",
			`{"type":"object","properties":{"port":{"x-kubernetes-int-or-string":true,"anyOf":[{"type":"integer"},{"type":"string"}]}}}`,
			`{` + draft + `,"type":"object","properties":{"port":{"anyOf":[{"type":"integer"},{"type":"string"}]}}}`},
		{"int or string without anyOf gets one and drops its type",
			`{"type":"object","properties":{"port":{"type":"string","x-kubernetes-int-or-string":true}}}`,
			`{` + draft + `,"type":"object","properties":{"port":{"anyOf":[{"type":"integer"},{"type":"string"}]}}}`},
		{"nullable becomes a type list",
			`{"type":"object","properties":{"name":{"type":"string","nullable":true}}}`,
			`{` + draft + `,"type":"object","properties":{"name":{"type":["string","null"]}}}`},
		{"nullable int or string accepts null",
			`{"type":"object","properties":{"port":{"x-kubernetes-int-or-string":true,"nullable":true}}}`,
			`{` + draft + `,"type":"object","properties":{"port":{"anyOf":[{"type":"integer"},{"type":"string"},{"type":"null"}]}}}`},
		{"kubernetes extensions are dropped, validations and constraints stay",
			`{"type":"object","x-kubernetes-preserve-unknown-fields":true,"x-kubernetes-validations":[{"rule":"true"}],"required":["a"],"properties":{"a":{"type":"string","enum":["x"],"pattern":"^a$","maxLength":3,"x-kubernetes-list-type":"atomic"}}}`,
			`{` + draft + `,"type":"object","required":["a"],"properties":{"a":{"type":"string","enum":["x"],"pattern":"^a$","maxLength":3}}}`},
		{"property names are not keywords",
			`{"type":"object","properties":{"nullable":{"type":"boolean"},"x-kubernetes-foo":{"type":"string","nullable":true},"type":{"type":"string"}}}`,
			`{` + draft + `,"type":"object","properties":{"nullable":{"type":"boolean"},"type":{"type":"string"},"x-kubernetes-foo":{"type":["string","null"]}}}`},
		{"default and enum values are data",
			`{"type":"object","properties":{"v":{"type":"object","default":{"nullable":true,"x-kubernetes-int-or-string":true},"enum":[{"nullable":true}]}}}`,
			`{` + draft + `,"type":"object","properties":{"v":{"type":"object","default":{"nullable":true,"x-kubernetes-int-or-string":true},"enum":[{"nullable":true}]}}}`},
		{"nested schemas are converted",
			`{"type":"object","properties":{"l":{"type":"array","items":{"type":"string","nullable":true}},"m":{"type":"object","additionalProperties":{"type":"integer","nullable":true}},"o":{"anyOf":[{"type":"string","nullable":true}],"allOf":[{"x-kubernetes-int-or-string":true}],"oneOf":[{"type":"boolean","nullable":true}],"not":{"type":"string","nullable":true}},"b":{"type":"object","additionalProperties":true}}}`,
			`{` + draft + `,"type":"object","properties":{"b":{"type":"object","additionalProperties":true},"l":{"type":"array","items":{"type":["string","null"]}},"m":{"type":"object","additionalProperties":{"type":["integer","null"]}},"o":{"allOf":[{"anyOf":[{"type":"integer"},{"type":"string"}]}],"anyOf":[{"type":["string","null"]}],"not":{"type":["string","null"]},"oneOf":[{"type":["boolean","null"]}]}}}`},
		{"nested objects with properties reject unknown fields",
			`{"type":"object","properties":{"spec":{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"string"}}}}}}}`,
			`{` + draft + `,"type":"object","properties":{"spec":{"type":"object","additionalProperties":false,"properties":{"a":{"type":"object","additionalProperties":false,"properties":{"b":{"type":"string"}}}}}}}`},
		{"root metadata stays open even when it lists properties",
			`{"type":"object","properties":{"metadata":{"type":"object","properties":{"name":{"type":"string","maxLength":63}}},"spec":{"type":"object","properties":{"metadata":{"type":"object","properties":{"x":{"type":"string"}}}}}}}`,
			`{` + draft + `,"type":"object","properties":{"metadata":{"type":"object","properties":{"name":{"type":"string","maxLength":63}}},"spec":{"type":"object","additionalProperties":false,"properties":{"metadata":{"type":"object","additionalProperties":false,"properties":{"x":{"type":"string"}}}}}}}`},
		{"the root stays open",
			`{"type":"object","properties":{"spec":{"type":"string"}}}`,
			`{` + draft + `,"type":"object","properties":{"spec":{"type":"string"}}}`},
		{"items and additionalProperties objects are closed",
			`{"type":"object","properties":{"l":{"type":"array","items":{"type":"object","properties":{"a":{"type":"string"}}}},"m":{"type":"object","additionalProperties":{"type":"object","properties":{"a":{"type":"string"}}}}}}`,
			`{` + draft + `,"type":"object","properties":{"l":{"type":"array","items":{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"}}}},"m":{"type":"object","additionalProperties":{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"}}}}}}`},
		{"an object that sets additionalProperties is left alone",
			`{"type":"object","properties":{"a":{"type":"object","additionalProperties":true,"properties":{"b":{"type":"string"}}},"c":{"type":"object","additionalProperties":{"type":"string"},"properties":{"b":{"type":"string"}}}}}`,
			`{` + draft + `,"type":"object","properties":{"a":{"type":"object","additionalProperties":true,"properties":{"b":{"type":"string"}}},"c":{"type":"object","additionalProperties":{"type":"string"},"properties":{"b":{"type":"string"}}}}}`},
		{"preserve unknown fields keeps an object open, and false does not",
			`{"type":"object","properties":{"a":{"type":"object","x-kubernetes-preserve-unknown-fields":true,"properties":{"b":{"type":"string"}}},"c":{"type":"object","x-kubernetes-preserve-unknown-fields":false,"properties":{"b":{"type":"string"}}}}}`,
			`{` + draft + `,"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"string"}}},"c":{"type":"object","additionalProperties":false,"properties":{"b":{"type":"string"}}}}}`},
		{"an object without properties stays open",
			`{"type":"object","properties":{"a":{"type":"object"}}}`,
			`{` + draft + `,"type":"object","properties":{"a":{"type":"object"}}}`},
		{"combinators are not closed",
			`{"type":"object","properties":{"a":{"allOf":[{"type":"object","properties":{"b":{"type":"object","properties":{"c":{"type":"string"}}}}}],"anyOf":[{"type":"object","properties":{"b":{"type":"string"}}}],"oneOf":[{"type":"object","properties":{"b":{"type":"string"}}}],"not":{"type":"object","properties":{"b":{"type":"string"}}}}}}`,
			`{` + draft + `,"type":"object","properties":{"a":{"allOf":[{"type":"object","properties":{"b":{"type":"object","properties":{"c":{"type":"string"}}}}}],"anyOf":[{"type":"object","properties":{"b":{"type":"string"}}}],"oneOf":[{"type":"object","properties":{"b":{"type":"string"}}}],"not":{"type":"object","properties":{"b":{"type":"string"}}}}}}`},
		{"a property named additionalProperties is a property",
			`{"type":"object","properties":{"a":{"type":"object","properties":{"additionalProperties":{"type":"string"}}}}}`,
			`{` + draft + `,"type":"object","properties":{"a":{"type":"object","additionalProperties":false,"properties":{"additionalProperties":{"type":"string"}}}}}`},
		{"a true exclusive bound becomes the bound itself",
			`{"type":"object","properties":{"a":{"type":"integer","minimum":0,"exclusiveMinimum":true,"maximum":10,"exclusiveMaximum":true}}}`,
			`{` + draft + `,"type":"object","properties":{"a":{"type":"integer","exclusiveMinimum":0,"exclusiveMaximum":10}}}`},
		{"a false exclusive bound is dropped",
			`{"type":"object","properties":{"a":{"type":"integer","minimum":1,"exclusiveMinimum":false,"maximum":5,"exclusiveMaximum":false}}}`,
			`{` + draft + `,"type":"object","properties":{"a":{"type":"integer","minimum":1,"maximum":5}}}`},
		{"an exclusive flag without a bound is dropped",
			`{"type":"object","properties":{"a":{"type":"integer","exclusiveMinimum":true,"exclusiveMaximum":true}}}`,
			`{` + draft + `,"type":"object","properties":{"a":{"type":"integer"}}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := convertJSON(t, tt.in)
			require.NoError(t, err)
			require.JSONEq(t, tt.want, got)
		})
	}
}

func TestConvertedExclusiveBoundsCompile(t *testing.T) {
	report := writeCRDSchemas(t.TempDir(), []cluster.CRD{{Name: "w.example.com", Group: "example.com", Kind: "W", Versions: []cluster.CRDVersion{crdVersion("v1",
		map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer", "minimum": 0, "exclusiveMinimum": true}}})}}})
	require.Equal(t, 1, report.Converted)
	require.Zero(t, report.Unconvertible)
}

func TestWriteCRDSchemasRefusesExternalReferences(t *testing.T) {
	// The referenced file is a valid schema, so only a refusal keeps it out.
	target := filepath.Join(t.TempDir(), "other.json")
	require.NoError(t, os.WriteFile(target, []byte(`{"type":"string"}`), 0o600))
	report := writeCRDSchemas(t.TempDir(), []cluster.CRD{{Name: "w.example.com", Group: "example.com", Kind: "W", Versions: []cluster.CRDVersion{crdVersion("v1",
		map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"$ref": "file://" + target}}})}}})
	require.Zero(t, report.Converted)
	require.Equal(t, []unconvertibleCRD{{Name: "w.example.com", Version: "v1", Reason: "the schema does not compile"}}, report.Details)
}

func TestClusterSchemaLocationsDropTheCRDCatalog(t *testing.T) {
	require.Equal(t, []string{crdSchemaLocation("/d"), kubernetesSchemaLocation()}, clusterSchemaLocations("/d", nil))
	for _, location := range clusterSchemaLocations("/d", nil) {
		require.NotContains(t, location, "CRDs-catalog")
	}
	require.Equal(t, []string{crdSchemaLocation("/d"), "/mirror"}, clusterSchemaLocations("/d", []string{"/mirror"}))
}

func TestConvertCRDSchemaDoesNotChangeItsInput(t *testing.T) {
	const in = `{"type":"object","properties":{"a":{"type":"string","nullable":true,"x-kubernetes-foo":1}}}`
	var input map[string]any
	require.NoError(t, json.Unmarshal([]byte(in), &input))
	_, err := convertCRDSchema(input)
	require.NoError(t, err)
	encoded, err := json.Marshal(input)
	require.NoError(t, err)
	require.JSONEq(t, in, string(encoded))
}

func TestConvertCRDSchemaRejects(t *testing.T) {
	deep := strings.Repeat(`{"type":"object","properties":{"a":`, 300) + `{"type":"string"}` + strings.Repeat(`}}`, 300)
	for _, tt := range []struct{ name, in, want string }{
		{"properties is not an object", `{"type":"object","properties":[1]}`, "the schema is not valid OpenAPI v3"},
		{"a property is not a schema", `{"type":"object","properties":{"a":"string"}}`, "the schema is not valid OpenAPI v3"},
		{"items is not a schema", `{"type":"array","items":[{"type":"string"}]}`, "the schema is not valid OpenAPI v3"},
		{"type is not a string", `{"type":["object"]}`, "the schema is not valid OpenAPI v3"},
		{"nested too deeply", deep, "the schema is nested too deeply"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := convertJSON(t, tt.in)
			require.EqualError(t, err, tt.want)
		})
	}
}

func crdVersion(name string, schema map[string]any) cluster.CRDVersion {
	return cluster.CRDVersion{Name: name, Schema: schema}
}

func TestWriteCRDSchemas(t *testing.T) {
	dir := t.TempDir()
	plain := map[string]any{"type": "object", "properties": map[string]any{"spec": map[string]any{"type": "object"}}}
	lookahead := map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string", "pattern": "^(?!x)"}}}
	report := writeCRDSchemas(dir, []cluster.CRD{
		{Name: "widgets.example.com", Group: "example.com", Kind: "Widget", Versions: []cluster.CRDVersion{crdVersion("v1", plain), crdVersion("v2", plain)}},
		{Name: "gadgets.example.org", Group: "example.org", Kind: "Gadget", Versions: []cluster.CRDVersion{crdVersion("v1", lookahead), crdVersion("v2", nil), crdVersion("v3", plain)}},
		{Name: "evil", Group: "../escape", Kind: "Evil", Versions: []cluster.CRDVersion{crdVersion("v1", plain)}},
		{Name: "evil2", Group: "example.net", Kind: "../Evil", Versions: []cluster.CRDVersion{crdVersion("v1", plain)}},
		{Name: "evil3", Group: "example.net", Kind: "Evil", Versions: []cluster.CRDVersion{crdVersion("../v1", plain)}},
		{Name: "v\x1b[31mred\ncrd", Group: "example.net", Kind: "Red", Versions: []cluster.CRDVersion{crdVersion("v1", nil)}},
	})
	require.Equal(t, 3, report.Converted)
	require.Equal(t, 6, report.Unconvertible)
	const plainName = "the group, kind or version is not a plain name"
	require.Equal(t, []unconvertibleCRD{
		{Name: "gadgets.example.org", Version: "v1", Reason: "the schema does not compile"},
		{Name: "gadgets.example.org", Version: "v2", Reason: "the version declares no schema"},
		{Name: "evil", Version: "v1", Reason: plainName},
		{Name: "evil2", Version: "v1", Reason: plainName},
		{Name: "evil3", Version: "(invalid)", Reason: plainName},
		{Name: "(unnamed)", Version: "v1", Reason: "the version declares no schema"},
	}, report.Details)

	var written []string
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			rel, _ := filepath.Rel(dir, path)
			written = append(written, rel)
		}
		return err
	}))
	require.ElementsMatch(t, []string{
		"example.com/widget_v1.json", "example.com/widget_v2.json", "example.org/gadget_v3.json",
	}, written)
	info, err := os.Stat(filepath.Join(dir, "example.com", "widget_v1.json"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestCRDSchemaLocationTemplate(t *testing.T) {
	require.Equal(t, "/tmp/x/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json", crdSchemaLocation("/tmp/x"))
}

func TestWriteCRDSchemasCapsTheDetails(t *testing.T) {
	var crds []cluster.CRD
	for range 120 {
		crds = append(crds, cluster.CRD{Name: "w.example.com", Group: "example.com", Kind: "W", Versions: []cluster.CRDVersion{crdVersion("v1", nil)}})
	}
	report := writeCRDSchemas(t.TempDir(), crds)
	require.Equal(t, 120, report.Unconvertible)
	require.Len(t, report.Details, 50)
}

func loadCRD(t *testing.T, file string) cluster.CRD {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "crds", file))
	require.NoError(t, err)
	var doc struct {
		Metadata struct{ Name string }
		Spec     struct {
			Group    string
			Names    struct{ Kind string }
			Versions []struct {
				Name   string
				Schema struct {
					OpenAPIV3Schema map[string]any `yaml:"openAPIV3Schema"`
				}
			}
		}
	}
	require.NoError(t, yaml.Unmarshal(data, &doc))
	crd := cluster.CRD{Name: doc.Metadata.Name, Group: doc.Spec.Group, Kind: doc.Spec.Names.Kind}
	for _, version := range doc.Spec.Versions {
		crd.Versions = append(crd.Versions, cluster.CRDVersion{Name: version.Name, Schema: version.Schema.OpenAPIV3Schema})
	}
	require.NotEmpty(t, crd.Versions)
	return crd
}

// The CRDs are copies of real projects: cert-manager, Flux and
// prometheus-operator. Each one has a valid and a broken custom resource.
func TestRealCRDsValidateCustomResources(t *testing.T) {
	for _, tt := range []struct {
		file, valid, invalid string
		wantPath             string
	}{
		{"cert-manager-certificates.yaml",
			"apiVersion: cert-manager.io/v1\nkind: Certificate\nmetadata: {name: c, namespace: d}\nspec: {secretName: s, issuerRef: {name: i, kind: ClusterIssuer}, dnsNames: [a.example.com], duration: 2160h}\n",
			"apiVersion: cert-manager.io/v1\nkind: Certificate\nmetadata: {name: c, namespace: d}\nspec: {secretName: s, issuerRef: {kind: ClusterIssuer}, duration: 5}\n",
			"/spec/duration"},
		{"flux-kustomizations.yaml",
			"apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata: {name: k, namespace: flux-system}\nspec: {interval: 10m, path: ./apps, prune: true, sourceRef: {kind: GitRepository, name: repo}}\n",
			"apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata: {name: k, namespace: flux-system}\nspec: {interval: 10m, path: ./apps, prune: yes-please, sourceRef: {kind: Bogus, name: repo}}\n",
			"/spec/prune"},
		{"prometheus-operator-servicemonitors.yaml",
			"apiVersion: monitoring.coreos.com/v1\nkind: ServiceMonitor\nmetadata: {name: m, namespace: d}\nspec: {selector: {matchLabels: {app: x}}, endpoints: [{port: web, interval: 30s, targetPort: 8080}]}\n",
			"apiVersion: monitoring.coreos.com/v1\nkind: ServiceMonitor\nmetadata: {name: m, namespace: d}\nspec: {endpoints: web}\n",
			"/spec/endpoints"},
	} {
		t.Run(tt.file, func(t *testing.T) {
			dir := t.TempDir()
			crd := loadCRD(t, tt.file)
			report := writeCRDSchemas(dir, []cluster.CRD{crd})
			require.Zero(t, report.Unconvertible, "%+v", report.Details)
			require.Equal(t, len(crd.Versions), report.Converted)

			check := validationOptions{version: "1.30", locations: []string{crdSchemaLocation(dir)}}
			good := check.validate(strings.NewReader(tt.valid))
			require.Empty(t, good.Reason)
			require.Equal(t, 1, good.Checked)
			require.Zero(t, good.Invalid, "%+v", good.Errors)
			require.Zero(t, good.Skipped)

			bad := check.validate(strings.NewReader(tt.invalid))
			require.Empty(t, bad.Reason)
			require.Equal(t, 1, bad.Invalid)
			var paths []string
			for _, item := range bad.Errors {
				paths = append(paths, item.Path)
			}
			require.Contains(t, paths, tt.wantPath)
		})
	}
}

func TestRealFluxCRDRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	report := writeCRDSchemas(dir, []cluster.CRD{loadCRD(t, "flux-kustomizations.yaml")})
	require.Zero(t, report.Unconvertible)
	typos := "apiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata: {name: k, namespace: flux-system}\n" +
		"spec: {interval: 10m, intervall: 5m, path: ./apps, prune: true, sourceRef: {kind: GitRepository, name: repo, nmae: typo}}\n" //nolint:misspell // a deliberate typo
	result := validationOptions{version: "1.30", locations: []string{crdSchemaLocation(dir)}}.validate(strings.NewReader(typos))
	require.Empty(t, result.Reason)
	require.Equal(t, 1, result.Invalid)
	var messages []string
	for _, item := range result.Errors {
		messages = append(messages, item.Path+": "+item.Message)
	}
	joined := strings.Join(messages, "\n")
	require.Contains(t, joined, "intervall")
	require.Contains(t, joined, "nmae") //nolint:misspell // a deliberate typo
}
