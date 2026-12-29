package cli_test

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

const blockedClusterConfig = "  ⊘  Kustomization  flux-system/components  blocked by flux-system/cluster-config (not found)\n✗ 0 passed · 1 blocked\n"

func TestPlaceholderSecret(t *testing.T) {
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "components.yaml", `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: components, namespace: flux-system}
spec:
  postBuild:
    substituteFrom: [{kind: Secret, name: cluster-config}]
`)
	writePlaceholderFixture(t, repo, "cluster-config.sops.yaml", `apiVersion: v1
kind: Secret
metadata: {name: cluster-config, namespace: flux-system}
data:
  CLUSTER_HOST: ENC[host-canary]
stringData:
  CLUSTER_REGION: ENC[region-canary]
sops:
  age: [{recipient: age-canary}]
`)
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	record := readFile(t, fake.supplies+".0")
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(record), &doc))
	require.Equal(t, map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata":   map[string]any{"name": "cluster-config", "namespace": "flux-system"},
		"stringData": map[string]any{"CLUSTER_HOST": "placeholder", "CLUSTER_REGION": "placeholder"},
	}, doc)
	for _, output := range append(outputs, record) {
		for _, canary := range []string{"ENC[", "host-canary", "region-canary", "age-canary"} {
			require.NotContains(t, output, canary)
		}
	}
}

func writePlaceholderFixture(t *testing.T, repo, name, contents string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(repo, name), []byte(contents), 0o644))
}

func fakePlaceholderFlate(t *testing.T, repo, blocked string, supplied ...flateResult) fakeFlate {
	t.Helper()
	return fakeFlateSecrets(t, repo, flateResult{stderr: blocked, code: 1},
		flateResult{stdout: "{}"}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"}, supplied...)
}

func runPlaceholder(t *testing.T, repo string, fake fakeFlate, args ...string) (int, []string) {
	t.Helper()
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run(append([]string{"--path", repo, "--flate", fake.path, "--output-dir", dir}, args...),
		[]string{"PATH=" + os.Getenv("PATH")}, &stdout, &stderr)
	return code, []string{stdout.String(), stderr.String(), readFile(t, filepath.Join(dir, "comment.md")),
		readFile(t, filepath.Join(dir, "report-full.md")), readFile(t, filepath.Join(dir, "changes.json"))}
}

func TestPlaceholderReport(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  CLUSTER_HOST: ignored\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig+blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	const note = "These inputs could not be read, so each key was rendered as \"placeholder\". Values behind a placeholder are not shown, and changes to them are not reported."
	for _, markdown := range []string{outputs[0], outputs[2], outputs[3]} {
		require.Contains(t, markdown, "Render check: passed\n\n### Cluster\n\nSkipped: offline mode.\n\n### Placeholder inputs\n\n"+note+
			"\n\n- Secret `flux-system/cluster-config` (1 key)\n\n### Validation")
		require.Equal(t, 1, strings.Count(markdown, note))
	}
	require.JSONEq(t, `{"status":"ok","live":{"status":"offline","reason":"no kubeconfig configured"},"base":"","changes":[],"suppressed":[],"validation":{"checked":0,"skipped":0,"invalid":0},"placeholders":[
		{"kind":"Secret","namespace":"flux-system","name":"cluster-config","keys":1}
	]}`, outputs[4])
}

func writeClusterConfig(t *testing.T, repo, data string) {
	t.Helper()
	writePlaceholderFixture(t, repo, "cluster-config.yaml", "apiVersion: v1\nkind: Secret\nmetadata: {name: cluster-config, namespace: flux-system}\nsops: {}\ndata:\n"+data)
}

func TestPlaceholderSupplyOutsideCheckout(t *testing.T) {
	checkout := fixtureRepo(t)
	tree := filepath.Join(checkout, "clusters")
	require.NoError(t, os.Mkdir(tree, 0o755))
	temp := filepath.Join(checkout, "tmp")
	require.NoError(t, os.Mkdir(temp, 0o755))
	t.Setenv("TMPDIR", temp)
	writeClusterConfig(t, tree, "  CLUSTER_HOST: ignored\n")
	fake := fakePlaceholderFlate(t, tree, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, tree, fake)
	require.Zero(t, code, outputs[0])
	_, path, found := strings.Cut(readFile(t, fake.argv), "--supply\n")
	require.True(t, found)
	path, _, _ = strings.Cut(path, "\n")
	rel, err := filepath.Rel(checkout, path)
	require.NoError(t, err)
	require.False(t, filepath.IsLocal(rel), path)
	require.NoFileExists(t, path)
	require.NoDirExists(t, filepath.Dir(path))
}

func TestPlaceholderSupplyUsedByValidationDiffAndSecretBuilds(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  CLUSTER_HOST: ignored\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "main")
	require.Zero(t, code, outputs[0])
	argv := readFile(t, fake.argv)
	_, path, found := strings.Cut(argv, "--supply\n")
	require.True(t, found)
	path, _, _ = strings.Cut(path, "\n")
	supply := "--supply\n" + path + "\n"
	test := "test\n-p\n" + repo + "\n--no-progress\n"
	validationBuild := "build\n-p\n" + repo + "\n--no-progress\n"
	diff := "diff\n-p\n" + repo + "\n--base\nmain\n-o\njson\n--strip-attr\nhelm.sh/chart\n--strip-attr\napp.kubernetes.io/version\n--strip-attr\nchart\n--no-progress\n"
	build := "build\n--only-kinds=Secret\n-p\n"
	flags := "\n-o\njson\n--no-progress\n"
	rest, found := strings.CutPrefix(argv, test+test+supply+"test\n-p\n")
	require.True(t, found, argv)
	base, _, _ := strings.Cut(rest, "\n")
	require.NotEqual(t, repo, base)
	require.Equal(t, base+"\n--no-progress\n"+supply+validationBuild+supply+diff+supply+build+repo+flags+supply+build+base+flags+supply, rest)
}

func TestPlaceholderMissingDocument(t *testing.T) {
	repo := fixtureRepo(t)
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Equal(t, 1, code)
	require.Contains(t, outputs[2], "`flate test` exited 1.")
	require.Contains(t, outputs[2], "blocked by flux-system/cluster-config (not found)")
	require.Equal(t, "test\n-p\n"+repo+"\n--no-progress\n", readFile(t, fake.argv))
	require.NoFileExists(t, fake.supplies+".0")
}

func TestPlaceholderKeyValidation(t *testing.T) {
	for _, key := range []string{"a: b", "x\ny", "..hidden", ".", "..", strings.Repeat("a", 254), "", "key\"quoted", "{brace}"} {
		t.Run(strconv.Quote(key), func(t *testing.T) {
			repo := fixtureRepo(t)
			writeClusterConfig(t, repo, "  "+strconv.Quote(key)+": ENC[bad-key-canary]\n")
			fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
			code, outputs := runPlaceholder(t, repo, fake)
			require.Equal(t, 1, code)
			const failure = "## ❌ Render check failed\n\nThe placeholder input for `flux-system/cluster-config` could not be created because one of its keys is not a valid Kubernetes key.\n"
			require.Equal(t, []string{failure, "", failure, failure}, outputs[:4])
			require.JSONEq(t, `{"status":"failed","live":{"status":"offline","reason":"no kubeconfig configured"},"base":"","changes":[],"suppressed":[]}`, outputs[4])
			for _, output := range outputs {
				require.NotContains(t, output, "bad-key-canary")
				if len(key) > 2 {
					require.NotContains(t, output, key)
				}
			}
			require.NoFileExists(t, fake.supplies+".0")
		})
	}
}

func TestPlaceholderAcceptsKubernetesKeys(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  my-key: ignored\n  app.conf: ignored\n  A_B: ignored\n  0: ignored\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	var supply struct {
		StringData map[string]string `yaml:"stringData"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(readFile(t, fake.supplies+".0")), &supply))
	require.Equal(t, map[string]string{"my-key": "placeholder", "app.conf": "placeholder", "A_B": "placeholder", "0": "placeholder"}, supply.StringData)
}

func TestPlaceholderConfigMapDiscovery(t *testing.T) {
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "00-wrong-namespace.yaml", "kind: ConfigMap\nmetadata: {name: cluster-config, namespace: other}\ndata: {WRONG: ignored}\nsops: {}\n")
	writePlaceholderFixture(t, repo, ".git/00-hidden.yaml", "kind: ConfigMap\nmetadata: {name: cluster-config}\ndata: {HIDDEN: ignored}\nsops: {}\n")
	writePlaceholderFixture(t, repo, "00-too-large.yaml", "kind: ConfigMap\nmetadata: {name: cluster-config}\ndata: {LARGE: ignored}\nsops: {}\n#"+strings.Repeat("x", 1<<20))
	writePlaceholderFixture(t, repo, "00-unparseable.yaml", "kind: ConfigMap\nmetadata: {name: cluster-config}\ndata: {UNPARSEABLE: ignored}\nsops: {}\n---\n[")
	external := t.TempDir()
	writePlaceholderFixture(t, external, "external.yaml", "kind: ConfigMap\nmetadata: {name: cluster-config}\ndata: {LINK: ignored}\nsops: {}\n")
	require.NoError(t, os.Symlink(filepath.Join(external, "external.yaml"), filepath.Join(repo, "00-link.yaml")))
	writePlaceholderFixture(t, repo, "10-config.sops.yaml", `apiVersion: v1
kind: Example
metadata: {name: unrelated}
data: unrelated scalar
---
apiVersion: v1
kind: ConfigMap
metadata: {name: cluster-config}
data: {HOST: 'ENC[config-canary]'}
binaryData: {FILE: 'ENC[binary-canary]'}
sops: {}
`)
	writePlaceholderFixture(t, repo, "20-duplicate.yml", "kind: ConfigMap\nmetadata: {name: cluster-config}\ndata: {LATER: ignored}\nsops: {}\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	record := readFile(t, fake.supplies+".0")
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(record), &doc))
	require.Equal(t, map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "cluster-config", "namespace": "flux-system"},
		"data":     map[string]any{"HOST": "placeholder", "FILE": "placeholder", "LATER": "placeholder"},
	}, doc)
	for _, output := range append(outputs, record) {
		require.NotContains(t, output, "config-canary")
		require.NotContains(t, output, "binary-canary")
	}
}

func TestPlaceholderReferenceChain(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  CLUSTER_HOST: ignored\n")
	writePlaceholderFixture(t, repo, "second.yml", "kind: ConfigMap\nmetadata: {name: second, namespace: flux-system}\ndata: {MODE: ignored}\nsops: {}\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig,
		flateResult{stderr: "blocked by flux-system/second (not found)\n", code: 1}, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	require.Contains(t, outputs[2], "- Secret `flux-system/cluster-config` (1 key)\n- ConfigMap `flux-system/second` (1 key)\n")
	record := readFile(t, fake.supplies+".1")
	decoder := yaml.NewDecoder(strings.NewReader(record))
	for _, kind := range []string{"Secret", "ConfigMap"} {
		var doc struct{ Kind string }
		require.NoError(t, decoder.Decode(&doc))
		require.Equal(t, kind, doc.Kind)
	}
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF)
	require.Equal(t, 3, strings.Count(readFile(t, fake.argv), "--supply\n"))
}

func TestPlaceholderStopsRetrying(t *testing.T) {
	for _, tc := range []struct {
		name    string
		retries int
	}{
		{"same reference", 1},
		{"retry limit", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fixtureRepo(t)
			writeClusterConfig(t, repo, "  CLUSTER_HOST: ignored\n")
			var supplied []flateResult
			for index := range tc.retries {
				blocked := blockedClusterConfig
				if tc.retries > 1 {
					name := "next-" + strconv.Itoa(index)
					writePlaceholderFixture(t, repo, name+".yaml", "kind: ConfigMap\nmetadata: {name: "+name+"}\ndata: {HOST: ignored}\nsops: {}\n")
					blocked = "blocked by flux-system/" + name + " (not found)\n"
				}
				supplied = append(supplied, flateResult{stderr: blocked, code: 1})
			}
			fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, supplied...)
			code, outputs := runPlaceholder(t, repo, fake)
			require.Equal(t, 1, code)
			require.Contains(t, outputs[2], strings.TrimSpace(supplied[len(supplied)-1].stderr))
			argv := readFile(t, fake.argv)
			require.Equal(t, tc.retries, strings.Count(argv, "--supply\n"))
			_, path, _ := strings.Cut(argv, "--supply\n")
			path, _, _ = strings.Cut(path, "\n")
			require.NoDirExists(t, filepath.Dir(path))
		})
	}
}

func TestPlaceholderSuppliesOnlySOPSDocuments(t *testing.T) {
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "secret.yaml", "kind: Secret\nmetadata: {name: cluster-config}\ndata: {HOST: ignored}\nsops: {}\n")
	writePlaceholderFixture(t, repo, "config.yaml", "kind: ConfigMap\nmetadata: {name: cluster-config}\ndata: {MODE: ignored}\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	require.Contains(t, outputs[2], "- Secret `flux-system/cluster-config` (1 key)")
	require.NotContains(t, readFile(t, fake.supplies+".0"), "kind: ConfigMap")
}

func TestPlaceholderPrefersExactNamespace(t *testing.T) {
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "00-fallback.yaml", "kind: Secret\nmetadata: {name: cluster-config}\ndata: {FALLBACK: ignored}\nsops: {}\n")
	writeClusterConfig(t, repo, "  EXACT: ignored\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	record := readFile(t, fake.supplies+".0")
	require.Contains(t, record, "EXACT: placeholder")
	require.NotContains(t, record, "FALLBACK")
}

func TestPlaceholderMergesKeysAcrossRevisions(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  BASE: ignored\n")
	fixtureGit(t, repo, "add", ".")
	fixtureGit(t, repo, "commit", "-qm", "base placeholder")
	writeClusterConfig(t, repo, "  HEAD: ignored\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "HEAD")
	require.Zero(t, code, outputs[0])
	require.Equal(t, 1, strings.Count(outputs[2], "- Secret `flux-system/cluster-config`"))
	require.Contains(t, outputs[2], "- Secret `flux-system/cluster-config` (2 keys)")
	// The last supply snapshot is from the base Secret build.
	record := readFile(t, fake.supplies+".5")
	require.Contains(t, record, "BASE: placeholder")
	require.Contains(t, record, "HEAD: placeholder")
	require.Equal(t, 1, strings.Count(record, "kind: Secret"))
}

func TestPlaceholderBaseOnlySupply(t *testing.T) {
	t.Run("outside checkout", func(t *testing.T) { testPlaceholderBaseOnlySupply(t, false) })
	t.Run("TMPDIR inside checkout", func(t *testing.T) { testPlaceholderBaseOnlySupply(t, true) })
}

func testPlaceholderBaseOnlySupply(t *testing.T, tempInsideCheckout bool) {
	t.Helper()
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  BASE_HOST: ENC[base-host-canary]\n")
	fixtureGit(t, repo, "add", ".")
	fixtureGit(t, repo, "commit", "-qm", "base placeholder")
	require.NoError(t, os.Remove(filepath.Join(repo, "cluster-config.yaml")))
	temp := t.TempDir()
	if tempInsideCheckout {
		temp = filepath.Join(repo, "tmp")
		require.NoError(t, os.Mkdir(temp, 0o755))
	}
	t.Setenv("TMPDIR", temp)

	blocked := flateResult{stderr: blockedClusterConfig, code: 1}
	diff := flateResult{stdout: "{}"}
	emptySecrets := flateResult{stdout: "[]"}
	fake := fakeFlateWithBase(t, repo, flateResult{}, blocked, emptySecrets, emptySecrets,
		baseFlateResults{test: blocked, suppliedDiff: &diff})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "HEAD")
	require.Zero(t, code, outputs[0])
	require.Contains(t, outputs[2], "- Secret `flux-system/cluster-config` (1 key)")
	require.NotContains(t, outputs[2], "Secrets could not be listed")
	argv := readFile(t, fake.argv)
	rest, found := strings.CutPrefix(argv, "test\n-p\n"+repo+"\n--no-progress\ntest\n-p\n")
	require.True(t, found, argv)
	base, _, _ := strings.Cut(rest, "\n")
	require.NotEqual(t, repo, base)
	_, path, found := strings.Cut(rest, "--supply\n")
	require.True(t, found, argv)
	path, _, _ = strings.Cut(path, "\n")
	for _, dir := range []string{base, filepath.Dir(path)} {
		relative, err := filepath.Rel(repo, dir)
		require.NoError(t, err)
		require.False(t, filepath.IsLocal(relative), dir)
		require.NoDirExists(t, dir)
	}
	supply := "--supply\n" + path + "\n"
	baseTest := "test\n-p\n" + base + "\n--no-progress\n"
	validationBuild := "build\n-p\n" + repo + "\n--no-progress\n"
	diffCommand := "diff\n-p\n" + repo + "\n--base\nHEAD\n-o\njson\n--strip-attr\nhelm.sh/chart\n--strip-attr\napp.kubernetes.io/version\n--strip-attr\nchart\n--no-progress\n"
	build := "build\n--only-kinds=Secret\n-p\n"
	flags := "\n-o\njson\n--no-progress\n"
	require.Equal(t, base+"\n--no-progress\n"+baseTest+supply+validationBuild+supply+diffCommand+supply+
		build+repo+flags+supply+build+base+flags+supply, rest)
	for i := range 5 {
		record := readFile(t, fake.supplies+"."+strconv.Itoa(i))
		require.Contains(t, record, "BASE_HOST: placeholder")
		require.NotContains(t, record, "base-host-canary")
	}
	for _, output := range outputs {
		require.NotContains(t, output, "base-host-canary")
	}
	entries, err := os.ReadDir(temp)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestPlaceholderBaseWithoutDocument(t *testing.T) {
	repo := fixtureRepo(t)
	blocked := flateResult{stderr: blockedClusterConfig, code: 1}
	fake := fakeFlateWithBase(t, repo, flateResult{}, blocked, flateResult{}, flateResult{}, baseFlateResults{test: blocked})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "main")
	require.Equal(t, 1, code)
	require.Contains(t, outputs[2], "`flate diff` exited 1.")
	require.Contains(t, outputs[2], "blocked by flux-system/cluster-config (not found)")
	require.NotContains(t, readFile(t, fake.argv), "--supply")
	require.NoFileExists(t, fake.supplies+".0")
}

func TestPlaceholderBaseBadKey(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  'bad key': ENC[bad-key-canary]\n")
	fixtureGit(t, repo, "add", ".")
	fixtureGit(t, repo, "commit", "-qm", "invalid base placeholder")
	blocked := flateResult{stderr: blockedClusterConfig, code: 1}
	fake := fakeFlateWithBase(t, repo, flateResult{}, flateResult{stdout: "{}"}, flateResult{}, flateResult{}, baseFlateResults{test: blocked})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "HEAD")
	require.Equal(t, 1, code)
	const failure = "## ❌ Render check failed\n\nThe placeholder input for `flux-system/cluster-config` could not be created because one of its keys is not a valid Kubernetes key.\n"
	require.Equal(t, []string{failure, "", failure, failure}, outputs[:4])
	require.NotContains(t, readFile(t, fake.argv), "\ndiff\n")
	require.NoFileExists(t, fake.supplies+".0")
}

func TestPlaceholderIgnoresUnrelatedBaseTestFailure(t *testing.T) {
	repo := fixtureRepo(t)
	emptySecrets := flateResult{stdout: "[]"}
	fake := fakeFlateWithBase(t, repo, flateResult{}, flateResult{stdout: "{}"}, emptySecrets, emptySecrets,
		baseFlateResults{test: flateResult{stderr: "unrelated base test error", code: 9}})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "main")
	require.Zero(t, code, outputs[0])
	require.NotContains(t, outputs[2], "unrelated base test error")
	require.NotContains(t, outputs[2], "Secrets could not be listed")
	require.NoFileExists(t, fake.supplies+".0")
}

func TestPlaceholderRejectsIneligibleDocuments(t *testing.T) {
	for _, tc := range []struct{ name, metadata, sops string }{
		{"different namespace", "{name: cluster-config, namespace: other}", "sops: {}\n"},
		{"missing sops", "{name: cluster-config}", ""},
		{"scalar sops", "{name: cluster-config}", "sops: encrypted\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fixtureRepo(t)
			writePlaceholderFixture(t, repo, "config.yaml", "kind: ConfigMap\nmetadata: "+tc.metadata+"\ndata: {HOST: ignored}\n"+tc.sops)
			fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
			code, outputs := runPlaceholder(t, repo, fake)
			require.Equal(t, 1, code)
			require.Contains(t, outputs[2], "`flate test` exited 1.")
			require.Contains(t, outputs[2], "blocked by flux-system/cluster-config (not found)")
			require.NoFileExists(t, fake.supplies+".0")
		})
	}
}

func TestPlaceholderSuppliesBothSOPSKinds(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  HOST: ignored\n")
	writePlaceholderFixture(t, repo, "config.yaml", "kind: ConfigMap\nmetadata: {name: cluster-config}\ndata: {MODE: ignored}\nsops: {}\n")
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{stderr: blockedClusterConfig, code: 1}, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	require.Contains(t, outputs[2], "- Secret `flux-system/cluster-config` (1 key)")
	require.Contains(t, outputs[2], "- ConfigMap `flux-system/cluster-config` (1 key)")
	record := readFile(t, fake.supplies+".0")
	require.Contains(t, record, "HOST: placeholder")
	require.Contains(t, record, "MODE: placeholder")
}
