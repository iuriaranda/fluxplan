package cli_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestOfflineDiffGolden(t *testing.T) {
	fake := fakeFlateCommands(t, flateResult{}, flateResult{stdout: readFile(t, "testdata/pr186-flate.json")})
	outputDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	require.Zero(t, cli.Run([]string{"--path", fixtureRepo(t), "--flate", fake.path, "--base", "main", "--output-dir", outputDir}, nil, &stdout, &stderr), stderr.String())
	comment := readFile(t, filepath.Join(outputDir, "comment.md"))
	require.Contains(t, comment, "**0 created / 3 changed / 0 deleted**")
	require.Contains(t, comment, `| | Kind | Namespace/Name | Owner | What changed |
| --- | --- | --- | --- | --- |
| 🟡 changed | HelmRelease | `+"\x60"+`monitoring/kube-prometheus-stack`+"\x60"+` | Kustomization flux-system/components | chart version |
| 🟡 changed | Job | `+"\x60"+`monitoring/kube-prometheus-stack-admission-create`+"\x60"+` | HelmRelease monitoring/kube-prometheus-stack | create image |
| 🟡 changed | Job | `+"\x60"+`monitoring/kube-prometheus-stack-admission-patch`+"\x60"+` | HelmRelease monitoring/kube-prometheus-stack | patch image |`)
	require.Contains(t, comment, `#### Kustomization flux-system/components
<details>
<summary>🟡 changed HelmRelease monitoring/kube-prometheus-stack</summary>

chart version:
- 94.4.1
+ 94.5.0

</details>

#### HelmRelease monitoring/kube-prometheus-stack
<details>
<summary>🟡 changed Job monitoring/kube-prometheus-stack-admission-create</summary>

create image:
- "ghcr.io/jkroepke/kube-webhook-certgen:1.11.1"
+ "ghcr.io/jkroepke/kube-webhook-certgen:1.11.2"

</details>
<details>
<summary>🟡 changed Job monitoring/kube-prometheus-stack-admission-patch</summary>

patch image:
- "ghcr.io/jkroepke/kube-webhook-certgen:1.11.1"
+ "ghcr.io/jkroepke/kube-webhook-certgen:1.11.2"

</details>
`)
}

func TestOfflineDiffArguments(t *testing.T) {
	for _, test := range []struct {
		name                      string
		args, env                 []string
		extra, diff, renderedBase string
	}{
		{name: "no base"},
		{name: "base flag", args: []string{"--base", "main"}, diff: "main", renderedBase: "`main`"},
		{name: "base env and restricted egress", env: []string{"FLUXPLAN_BASE=main", "GITHUB_ACTIONS=true"}, extra: "--restrict-egress\n", diff: "main", renderedBase: "`main`"},
		{name: "flag wins", args: []string{"--base", "HEAD"}, env: []string{"FLUXPLAN_BASE=trunk"}, diff: "HEAD", renderedBase: "`HEAD`"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := fakeFlateCommands(t, flateResult{}, flateResult{stdout: `{"changes":[]}`, stderr: "successful diff diagnostics"})
			path, dir := fixtureRepo(t), t.TempDir()
			var stdout, stderr bytes.Buffer
			args := append([]string{"--flate", fake.path, "--path", path, "--output-dir", dir}, test.args...)
			require.Zero(t, cli.Run(args, test.env, &stdout, &stderr), stderr.String())
			want := "test\n-p\n" + path + "\n--no-progress\n" + test.extra
			validationBuild := "build\n-p\n" + path + "\n--no-progress\n" + test.extra
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			if test.diff == "" {
				require.Contains(t, comment, "Skipped: no base revision was given (`--base` or FLUXPLAN_BASE).")
			} else {
				require.Contains(t, comment, "Base "+test.renderedBase+" · offline")
			}
			argv := readFile(t, fake.argv)
			if test.diff != "" {
				build := "build\n--only-kinds=Secret\n-p\n"
				flags := "\n-o\njson\n--no-progress\n" + test.extra
				rest, found := strings.CutPrefix(argv, want+"test\n-p\n")
				require.True(t, found, argv)
				basePath, _, _ := strings.Cut(rest, "\n")
				require.NotEqual(t, path, basePath)
				want += "test\n-p\n" + basePath + "\n--no-progress\n" + test.extra
				want += validationBuild
				want += "diff\n-p\n" + path + "\n--base\n" + test.diff + "\n-o\njson\n--strip-attr\nhelm.sh/chart\n--strip-attr\napp.kubernetes.io/version\n--strip-attr\nchart\n--no-progress\n" + test.extra
				want += build + path + flags + build + basePath + flags
			} else {
				want += validationBuild
			}
			require.Equal(t, want, argv)
		})
	}
}

func runOffline(t *testing.T, result flateResult, args, env []string) (int, string, string, string) {
	t.Helper()
	fake := fakeFlateCommands(t, flateResult{}, result)
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run(append([]string{"--flate", fake.path, "--path", fixtureRepo(t), "--base", "main", "--output-dir", dir}, args...), env, &stdout, &stderr)
	return code, dir, stdout.String(), stderr.String()
}

func TestOfflineDiffCreatedAndDeleted(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `[
 {"changes":[{"status":"removed","apiVersion":"v1","kind":"ConfigMap","namespace":"apps","name":"gone",
  "parent":{"kind":"HelmRelease","namespace":"apps","name":"release","path":"apps/release.yaml"},
  "old":{"data":{"value":"before"}}}]},
 {"changes":[{"status":"added","apiVersion":"v1","kind":"Namespace","name":"apps",
  "parent":{"kind":"Kustomization","namespace":"flux-system","name":"apps"},
  "new":{"metadata":{"name":"apps"}}}]}
 ]`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "**1 created / 0 changed / 1 deleted**")
	require.Contains(t, comment, "| 🟢 created | Namespace | `apps` | Kustomization flux-system/apps | added |")
	require.Contains(t, comment, "| 🔴 deleted | ConfigMap | `apps/gone` | HelmRelease apps/release | removed |")
	require.Contains(t, comment, "<summary>🟢 created Namespace apps</summary>\n\n```yaml\nmetadata:\n  name: apps\n```\n\n</details>")
	require.Contains(t, comment, "<summary>🔴 deleted ConfigMap apps/gone</summary>\n\n```yaml\ndata:\n  value: before\n```\n\n</details>")
	require.Less(t, strings.Index(comment, "#### Kustomization"), strings.Index(comment, "#### HelmRelease"))
	require.JSONEq(t, `{"status":"ok","live":{"status":"offline","reason":"no kubeconfig configured"},"base":"main","changes":[
  {"action":"created","apiVersion":"v1","kind":"Namespace","namespace":"","name":"apps","owner":{"kind":"Kustomization","namespace":"flux-system","name":"apps","path":""},"source":"base","whatChanged":"added","edits":[]},
  {"action":"deleted","apiVersion":"v1","kind":"ConfigMap","namespace":"apps","name":"gone","owner":{"kind":"HelmRelease","namespace":"apps","name":"release","path":"apps/release.yaml"},"source":"base","whatChanged":"removed","edits":[]}
 ],"suppressed":[],"validation":{"checked":0,"skipped":0,"invalid":0}}`, readFile(t, filepath.Join(dir, "changes.json")))
}

func TestOfflineDiffExcludesSecrets(t *testing.T) {
	code, dir, stdout, stderr := runOffline(t, flateResult{stdout: `{"changes":[
  {"status":"changed","apiVersion":"v1","kind":"Secret","name":"private","old":{"data":{"token":"secret-old-canary"}},"new":{"data":{"token":"secret-new-canary"}}},
  {"status":"changed","apiVersion":"v1","kind":"ConfigMap","name":"public","old":{"data":{"value":"old"}},"new":{"data":{"value":"new"}}}
 ]}`}, nil, nil)
	require.Zero(t, code, stderr)
	require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), "| 🟡 changed | ConfigMap | `public` |")
	for _, output := range []string{stdout, stderr, readFile(t, filepath.Join(dir, "comment.md")), readFile(t, filepath.Join(dir, "report-full.md")), readFile(t, filepath.Join(dir, "changes.json"))} {
		require.NotContains(t, output, "secret-old-canary")
		require.NotContains(t, output, "secret-new-canary")
		require.NotContains(t, output, "private")
	}
}

func TestOfflineDiffDropsNoiseOnlyChanges(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[
  {"status":"changed","kind":"Deployment","name":"noise",
   "old":{"metadata":{"uid":"old","labels":{"helm.sh/chart":"1"},"annotations":{"checksum/config":"old"}}},
   "new":{"metadata":{"uid":"new","labels":{"app.kubernetes.io/version":"2"},"annotations":{"checksum.config.hash":"new"}}}}
 ]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "**0 created / 0 changed / 0 deleted**\n\nNo rendered changes. Kustomizations and HelmReleases render the same as the base branch.")
	require.NotContains(t, comment, "| | Kind")
	require.NotContains(t, comment, "### Details")
}

func TestOfflineDiffReportsSuppressedEntries(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"suppressed":[
  {"parent":{"kind":"HelmRelease","namespace":"apps","name":"release"},"side":"old","count":2,"reason":"<b>first</b>|second\n@third"}
 ]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "⚠️ 2 entries withheld for HelmRelease apps/release: `<b>first</b>|second @third`")
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), `"side":"old","count":2`)
}

func TestOfflineDiffFailure(t *testing.T) {
	for _, test := range []struct {
		name   string
		result flateResult
		want   string
		stderr string
	}{
		{"nonzero", flateResult{stdout: "raw-output-canary", stderr: "\x1b[31mbad base\x1b[0m", code: 9}, "`flate diff` exited 9.\n\n```\nbad base\n```\n", ""},
		{"invalid JSON", flateResult{stdout: "raw-output-canary"}, "The diff output could not be read: expected a diff object or array.", "fluxplan: read diff: expected a diff object or array\n"},
		{"trailing JSON", flateResult{stdout: "{} {} raw-output-canary"}, "The diff output could not be read: invalid diff JSON.", "fluxplan: read diff: invalid diff JSON\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, test.result, nil, nil)
			require.Equal(t, 1, code, stderr)
			require.Equal(t, test.stderr, stderr)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.True(t, strings.HasPrefix(comment, "## ❌ Render check failed\n\n"))
			require.Contains(t, comment, test.want)
			changes := readFile(t, filepath.Join(dir, "changes.json"))
			require.JSONEq(t, `{"status":"failed","live":{"status":"offline","reason":"no kubeconfig configured"},"base":"main","changes":[],"suppressed":[],"validation":{"checked":0,"skipped":0,"invalid":0}}`, changes)
			for _, output := range []string{comment, readFile(t, filepath.Join(dir, "report-full.md")), changes, stdout, stderr} {
				require.NotContains(t, output, "raw-output-canary")
			}
		})
	}
}

func TestOfflineDiffUnreadableReason(t *testing.T) {
	for _, test := range []struct {
		name   string
		diff   string
		reason string
	}{
		{"empty stdout", "", "empty diff"},
		{"non-JSON stdout", "raw-output-canary", "expected a diff object or array"},
		{"trailing JSON", "{} {}", "invalid diff JSON"},
		{"syntax error", `{"changes": SECRETVALUE-canary}`, "invalid diff JSON"},
		{"changes is a string", `{"changes": "SECRETVALUE-canary"}`, "the changes field is not a list"},
		{"suppressed is a string", `{"suppressed": "SECRETVALUE-canary"}`, "the suppressed field is not a list"},
		{"unknown status", `{"changes": [{"status": "SECRETVALUE-canary"}]}`, "unknown diff status"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, flateResult{stdout: test.diff}, nil, nil)
			require.Equal(t, 1, code, stderr)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Equal(t, "## ❌ Render check failed\n\nThe diff output could not be read: "+test.reason+".\n", comment)
			require.Equal(t, "fluxplan: read diff: "+test.reason+"\n", stderr)
			for _, output := range []string{comment, readFile(t, filepath.Join(dir, "report-full.md")), readFile(t, filepath.Join(dir, "changes.json")), stdout, stderr} {
				require.NotContains(t, output, "SECRETVALUE-canary")
				require.NotContains(t, output, "raw-output-canary")
			}
		})
	}
}

func TestRenderFailureSkipsDiff(t *testing.T) {
	fake := fakeFlateCommands(t, flateResult{stderr: "test failed", code: 7}, flateResult{stderr: "diff failed", code: 9})
	dir, path := t.TempDir(), fixtureRepo(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, cli.Run([]string{"--flate", fake.path, "--path", path, "--base", "main", "--output-dir", dir}, nil, &stdout, &stderr))
	require.Equal(t, "test\n-p\n"+path+"\n--no-progress\n", readFile(t, fake.argv))
	require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), "`flate test` exited 7.")
}

func TestOfflineReportStdout(t *testing.T) {
	for _, test := range []struct {
		name      string
		args, env []string
		file      string
	}{
		{name: "default", file: "comment.md"},
		{name: "full flag", args: []string{"--full"}, file: "report-full.md"},
		{name: "full env", env: []string{"FLUXPLAN_FULL=true"}, file: "report-full.md"},
		{name: "short output flag", args: []string{"-o", "json"}, file: "changes.json"},
		{name: "long output flag", args: []string{"--output", "json"}, file: "changes.json"},
		{name: "output env", env: []string{"FLUXPLAN_OUTPUT=json"}, file: "changes.json"},
		{name: "JSON takes precedence over full", args: []string{"--full", "-o", "json"}, file: "changes.json"},
		{name: "flags override env", args: []string{"--full=false", "--output", "markdown"}, env: []string{"FLUXPLAN_FULL=invalid", "FLUXPLAN_OUTPUT=json"}, file: "comment.md"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"changed","apiVersion":"v1","kind":"ConfigMap","namespace":"apps","name":"example","old":{"data":{"value":"before"}},"new":{"data":{"value":"after"}}}]}`}, test.args, test.env)
			require.Zero(t, code, stderr)
			require.Equal(t, readFile(t, filepath.Join(dir, test.file)), stdout)
			if test.file == "changes.json" {
				require.JSONEq(t, `{"status":"ok","live":{"status":"offline","reason":"no kubeconfig configured"},"base":"main","changes":[{"action":"changed","apiVersion":"v1","kind":"ConfigMap","namespace":"apps","name":"example","owner":{"kind":"Kustomization","namespace":"","name":"","path":""},"source":"base","whatChanged":"data.value","edits":[{"path":"data.value","change":"changed","old":"before","new":"after"}]}],"suppressed":[],"validation":{"checked":0,"skipped":0,"invalid":0}}`, stdout)
			}
		})
	}
}

func TestLiveChecksAreSkippedOffline(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "Render check: passed\n\n### Cluster\n\nSkipped: offline mode.\n")
	require.Contains(t, comment, "### Capacity\n\nSkipped: no kubeconfig configured.")
	require.NotContains(t, comment, "### Live checks")
}

func TestOfflineDiffHintsAndNamedListEdits(t *testing.T) {
	code, dir, _, stderr := runOffline(t, flateResult{stdout: `{"changes":[{"status":"changed","kind":"Deployment","name":"example",
  "old":{"metadata":{"labels":{"team":"old"}},"spec":{"replicas":1,"template":{"spec":{"containers":[{"name":"app","image":"old"},{"name":"gone"}]}}}},
  "new":{"metadata":{"labels":{"team":"new"}},"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"new"},{"name":"app","image":"new","env":[{"name":"MODE","value":"safe"}]}]}}}}
 }]}`}, nil, nil)
	require.Zero(t, code, stderr)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "app image, spec.replicas, added new container, removed gone container, +2 more")
	require.Contains(t, comment, "app image:\n- old\n+ new\n")
	require.Contains(t, comment, "```yaml\n- name: MODE\n  value: safe\n```")
	changes := readFile(t, filepath.Join(dir, "changes.json"))
	require.Contains(t, changes, `{"path":"spec.template.spec.containers[name=gone]","change":"removed","old":{"name":"gone"},"new":null}`)
	require.Contains(t, changes, `{"path":"spec.template.spec.containers[name=new]","change":"added","old":null,"new":{"name":"new"}}`)
}
