package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
	"github.com/yannh/kubeconform/pkg/validator"
)

const schemaMirror = "testdata/schemas"
const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: example, namespace: demo}\n"
const invalidConfigMap = configMap + "data: {password: [secret-looking-canary]}\n"

func runValidation(t *testing.T, build flateResult, args, env []string) (int, string, string, string, string) {
	t.Helper()
	diff := flateResult{stdout: `{"changes":[{"status":"added","apiVersion":"v1","kind":"ConfigMap","name":"diff-canary","new":{"metadata":{"name":"diff-canary"}}}]}`}
	fake := fakeFlateCommands(t, flateResult{}, diff, build)
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run(append([]string{"--flate", fake.path, "--output-dir", out, "--path", fixtureRepo(t)}, args...), env, &stdout, &stderr)
	return code, stdout.String(), stderr.String(), readFile(t, filepath.Join(out, "report-full.md")), readFile(t, filepath.Join(out, "changes.json"))
}

func TestValidationInvalidKeepsDiff(t *testing.T) {
	code, comment, stderr, full, changes := runValidation(t, flateResult{stdout: invalidConfigMap},
		[]string{"--base", "HEAD"}, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "Render check: passed\n\n### Cluster\n\nSkipped: offline mode.\n")
	require.Contains(t, comment, "### Validation")
	require.Contains(t, comment, "❌ 1 resources checked, 1 invalid, 0 skipped (no schema)")
	require.Contains(t, comment, "- ConfigMap `demo/example`: `/data/password`: got array, want string")
	require.Contains(t, comment, "### Rendered diff\n\nBase `HEAD`")
	require.Contains(t, comment, "| 🟢 created | ConfigMap | `diff-canary` |")
	require.Contains(t, changes, `"status":"failed"`)
	require.Contains(t, changes, `"path":"/data/password"`)
	for _, output := range []string{comment, stderr, full, changes} {
		require.NotContains(t, output, "secret-looking-canary")
	}
}

func TestValidationMissingSchemasAreCounted(t *testing.T) {
	custom := "apiVersion: example.org/v1\nkind: Widget\nmetadata: {name: demo}\n"
	code, comment, stderr, _, changes := runValidation(t, flateResult{stdout: configMap + "---\n--- # empty\n" + custom + "---\n" + custom},
		nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Zero(t, code, stderr)
	require.Contains(t, comment, "✅ 1 resources checked, 0 invalid, 2 skipped (no schema)")
	require.Contains(t, comment, "example.org/Widget")
	require.Contains(t, changes, `"missingSchemas":[{"group":"example.org","kind":"Widget","count":2}]`)
}

func TestValidationSecretDocumentsAreDiscarded(t *testing.T) {
	secret := "apiVersion: v1\nkind: Secret\nmetadata: {name: secret-identity-canary}\nstringData: {password: secret-value-canary}\n"
	code, comment, stderr, full, changes := runValidation(t, flateResult{stdout: secret + "---\n" + configMap},
		nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Zero(t, code, stderr)
	require.Contains(t, comment, "✅ 1 resources checked, 0 invalid, 0 skipped (no schema)")
	for _, output := range []string{comment, stderr, full, changes} {
		require.NotContains(t, output, "secret-value-canary")
		require.NotContains(t, output, "secret-identity-canary")
	}
}

func TestValidationVersionSelectsSchema(t *testing.T) {
	for _, tc := range []struct {
		name       string
		envVersion string
		args       []string
		exit       int
	}{
		{name: "environment selects rejection", envVersion: "1.30.0", exit: 1},
		{name: "flag selects acceptance", envVersion: "1.30.0", args: []string{"--kubernetes-version", "1.29.0"}},
		{name: "flag selects rejection", envVersion: "1.29.0", args: []string{"--kubernetes-version", "1.30.0"}, exit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, comment, stderr, _, _ := runValidation(t, flateResult{stdout: configMap + "data: {removed: value}\n"}, tc.args,
				[]string{"FLUXPLAN_KUBERNETES_VERSION=" + tc.envVersion, "FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
			require.Equal(t, tc.exit, code, stderr)
			if tc.exit == 1 {
				require.Contains(t, comment, "`/data/removed`")
			}
		})
	}
}

func TestValidationBadVersionIsUsageError(t *testing.T) {
	for _, input := range []struct{ args, env []string }{
		{args: []string{"--kubernetes-version", "v1.30.0"}},
		{env: []string{"FLUXPLAN_KUBERNETES_VERSION=1.30"}},
	} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, cli.Run(append(input.args, "--flate", "missing"), input.env, &stdout, &stderr))
		require.Equal(t, "fluxplan: kubernetes version must use MAJOR.MINOR.PATCH\n", stderr.String())
	}
}

func TestValidationMissingLocationFailsSetup(t *testing.T) {
	for _, location := range []string{filepath.Join(t.TempDir(), "missing"), "{{.Unknown}}/schema.json"} {
		code, comment, stderr, _, changes := runValidation(t, flateResult{stdout: configMap}, []string{"--schema-location", location}, nil)
		require.Equal(t, 1, code, stderr)
		require.Contains(t, comment, "### Validation\n\nValidation could not run.")
		require.Contains(t, changes, `"status":"failed"`)
	}
}

func TestValidationSchemaFlagsReplaceEnvironment(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	code, comment, stderr, _, _ := runValidation(t, flateResult{stdout: configMap},
		[]string{"--schema-location", t.TempDir(), "--schema-location", schemaMirror},
		[]string{"FLUXPLAN_SCHEMA_LOCATIONS=" + missing + "\n" + missing})
	require.Zero(t, code, stderr)
	require.Contains(t, comment, "✅ 1 resources checked, 0 invalid, 0 skipped (no schema)")
}

func TestValidationBuildFailure(t *testing.T) {
	code, comment, stderr, full, changes := runValidation(t,
		flateResult{stdout: invalidConfigMap, stderr: "render failed", code: 7}, []string{"--schema-location", schemaMirror}, nil)
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "`flate build` exited 7.")
	require.Contains(t, comment, "render failed")
	require.NotContains(t, full, "secret-looking-canary")
	require.NotContains(t, changes, `"validation"`)
}

func TestValidationBudget(t *testing.T) {
	var build strings.Builder
	for i := range 24 {
		fmt.Fprintf(&build, "---\n%s", strings.Replace(invalidConfigMap, "example", fmt.Sprintf("config-%02d", i), 1))
	}
	for _, budget := range []string{"520", "60000"} {
		t.Run(budget, func(t *testing.T) {
			code, comment, _, full, _ := runValidation(t, flateResult{stdout: build.String()},
				[]string{"--schema-location", schemaMirror, "--max-comment-bytes", budget}, nil)
			require.Equal(t, 1, code)
			require.Contains(t, comment, "❌ 24 resources checked, 24 invalid, 0 skipped (no schema)")
			require.Contains(t, comment, "more in the full report")
			require.LessOrEqual(t, strings.Count(comment, "- ConfigMap"), 20)
			if budget == "520" {
				require.LessOrEqual(t, len(comment), 520)
			} else {
				require.Equal(t, 20, strings.Count(comment, "- ConfigMap"))
			}
			require.Equal(t, 24, strings.Count(full, "- ConfigMap"))
		})
	}
}

func TestValidationCapsFullReport(t *testing.T) {
	var build strings.Builder
	for range 205 {
		fmt.Fprintf(&build, "---\n%s", invalidConfigMap)
	}
	for i := 54; i >= 0; i-- {
		fmt.Fprintf(&build, "---\napiVersion: example.org/v1\nkind: Widget%02d\nmetadata: {name: demo}\n", i)
	}
	code, comment, stderr, full, changes := runValidation(t, flateResult{stdout: build.String()},
		[]string{"--schema-location", schemaMirror}, nil)
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "205 resources checked, 205 invalid, 55 skipped")
	require.Equal(t, 200, strings.Count(full, "- ConfigMap"))
	require.Equal(t, 50, strings.Count(full, "- No schema"))
	require.Equal(t, 10, strings.Count(comment, "- No schema"))
	require.Contains(t, full, "example.org/Widget00")
	require.Contains(t, full, "example.org/Widget49")
	require.NotContains(t, full, "example.org/Widget50")
	var decoded struct {
		Validation struct {
			Errors, MissingSchemas []json.RawMessage
		}
	}
	require.NoError(t, json.Unmarshal([]byte(changes), &decoded))
	require.Len(t, decoded.Validation.Errors, 200)
	require.Len(t, decoded.Validation.MissingSchemas, 50)
}

func TestKubeconformValidationBehavior(t *testing.T) {
	checker, err := validator.New([]string{schemaMirror}, validator.Opts{
		KubernetesVersion: "1.35.0", IgnoreMissingSchemas: true, Strict: false,
	})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, manifest string
		status         validator.Status
		details        []validator.ValidationError
		errText        string
	}{
		{name: "valid", manifest: configMap + "data: {key: text}\n", status: validator.Valid},
		{name: "wrong type", manifest: invalidConfigMap, status: validator.Invalid,
			details: []validator.ValidationError{{Path: "/data/password", Msg: "got array, want string"}},
			errText: "problem validating schema"},
		{name: "unknown field", manifest: configMap + "extra: true\n", status: validator.Valid},
		{name: "missing required field", manifest: "apiVersion: v1\nkind: ConfigMap\n", status: validator.Invalid,
			details: []validator.ValidationError{{Path: "", Msg: "missing property 'metadata'"}},
			errText: "problem validating schema"},
		{name: "unknown kind", manifest: "apiVersion: example.org/v1\nkind: Widget\n", status: validator.Skipped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := checker.ValidateWithContext(t.Context(), tc.name, io.NopCloser(strings.NewReader(tc.manifest)))
			require.Len(t, results, 1)
			require.Equal(t, tc.status, results[0].Status)
			if tc.errText == "" {
				require.NoError(t, results[0].Err)
				require.Empty(t, results[0].ValidationErrors)
			} else {
				require.ErrorContains(t, results[0].Err, tc.errText)
				require.Equal(t, tc.details, results[0].ValidationErrors)
			}
		})
	}
}

func TestValidationRejectsNonPlainKindAndGroup(t *testing.T) {
	traversal := "apiVersion: x/v1\nkind: ../../../../../datreeio/CRDs-catalog/main/kustomize.toolkit.fluxcd.io/kustomization\nmetadata: {name: traversal-canary}\n"
	group := "apiVersion: ../../datreeio/v1\nkind: ConfigMap\nmetadata: {name: group-canary}\n"
	duplicate := "kind: ConfigMap\nkind: ../../dup-canary\napiVersion: v1\nmetadata: {name: dup}\n"
	fragment := "apiVersion: \"v1#x\"\nkind: ConfigMap\nmetadata: {name: fragment-canary}\n"
	dots := "apiVersion: x/v1..\nkind: ConfigMap\nmetadata: {name: dots-canary}\n"
	code, comment, stderr, full, changes := runValidation(t, flateResult{stdout: configMap + "---\n" + traversal + "---\n" + group + "---\n" + duplicate + "---\n" + fragment + "---\n" + dots},
		nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "6 resources checked, 5 invalid, 0 skipped (no schema)")
	for _, output := range []string{comment, stderr, full, changes} {
		require.NotContains(t, output, "../")
		require.NotContains(t, output, "datreeio")
		require.NotContains(t, output, "dup-canary")
		require.NotContains(t, output, "#x")
		require.NotContains(t, output, "v1..")
	}
	// The rejected resources are named by their plain metadata name, so they can be found.
	require.Contains(t, full, "- `` `traversal-canary`: (empty path): resource kind/apiVersion is not a plain name")
	require.Contains(t, full, "- ConfigMap `group-canary`: (empty path): resource kind/apiVersion is not a plain name")
	require.Contains(t, full, "- ConfigMap `fragment-canary`: (empty path): resource kind/apiVersion is not a plain name")
	require.Contains(t, full, "- ConfigMap `dots-canary`: (empty path): resource kind/apiVersion is not a plain name")
	require.Equal(t, 5, strings.Count(full, "resource kind/apiVersion is not a plain name"))
}

func TestValidationSchemaDownloadFailureFailsRun(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "schema-download-canary", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	code, comment, stderr, full, changes := runValidation(t, flateResult{stdout: configMap + "---\n" + configMap},
		[]string{"--schema-location", server.URL + "/pinned/{{.ResourceKind}}.json"}, nil)
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "### Validation\n\nValidation could not run.")
	// The test server is on loopback, so the connect-time address check refuses it.
	require.Contains(t, full, "schema host resolved to blocked address 127.0.0.1")
	require.Contains(t, changes, `"reason":"schema host resolved to blocked address 127.0.0.1;`)
	require.Contains(t, changes, `"status":"failed"`)
	for _, output := range []string{comment, stderr, full, changes} {
		require.NotContains(t, output, "schema-download-canary")
	}
}

func TestValidationExpandsListsWithoutAPIVersion(t *testing.T) {
	list := "kind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n  metadata: {name: a}\n- apiVersion: v1\n  kind: ConfigMap\n  metadata: {name: b}\n  data: {x: [1]}\n"
	code, comment, stderr, _, _ := runValidation(t, flateResult{stdout: list}, nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "2 resources checked, 1 invalid, 0 skipped (no schema)")
	require.Contains(t, comment, "- ConfigMap `b`: `/data/x`: got array, want string")
}

func TestValidationEscapesMessages(t *testing.T) {
	manifest := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {x: \"<b>*x*</b> | [y]\"}\n"
	code, comment, stderr, full, _ := runValidation(t, flateResult{stdout: manifest}, nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=testdata/pattern-schemas"})
	require.Equal(t, 1, code, stderr)
	const escaped = "`'<b>*x*</b> | [y]' does not match pattern '^[a-z]+$'`"
	require.Contains(t, comment, escaped)
	require.Contains(t, full, escaped)
}

func TestValidationCountsYAMLParseErrorAsInvalid(t *testing.T) {
	code, comment, stderr, full, changes := runValidation(t, flateResult{stdout: configMap + "---\nfoo: [\n"}, nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Equal(t, 1, code, stderr)
	require.Contains(t, comment, "❌ 2 resources checked, 1 invalid, 0 skipped (no schema)")
	require.Contains(t, full, "could not parse rendered YAML")
	require.Contains(t, changes, `"status":"failed"`)
}

func TestValidationShowsEmptyPath(t *testing.T) {
	code, comment, stderr, full, _ := runValidation(t, flateResult{stdout: configMap + "---\nfoo: [\n"}, nil, []string{"FLUXPLAN_SCHEMA_LOCATIONS=" + schemaMirror})
	require.Equal(t, 1, code, stderr)
	require.Contains(t, full, "could not parse rendered YAML")
	require.Contains(t, full, "(empty path)")
	require.NotContains(t, full, ": ``:")
	require.NotContains(t, comment, ": ``:")
}

func TestSchemaLocationValuesAreNotEchoed(t *testing.T) {
	const canary = "CANARYLOCATION"
	for _, location := range []string{
		filepath.Join(t.TempDir(), canary),
		"https://user:" + canary + "@example.com/schemas",
		"http://" + canary + ".example.com/schemas",
	} {
		code, comment, stderr, full, changes := runValidation(t, flateResult{stdout: configMap}, []string{"--schema-location", location}, nil)
		require.Equal(t, 1, code, stderr)
		require.Contains(t, comment, "Validation could not run.")
		for name, output := range map[string]string{"comment": comment, "stderr": stderr, "full": full, "changes.json": changes} {
			require.NotContains(t, output, canary, name)
		}
	}
}
