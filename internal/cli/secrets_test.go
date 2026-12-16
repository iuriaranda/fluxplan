package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func runSecretReport(t *testing.T, repo, base string, fake fakeFlate, env []string) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	args := []string{"--flate", fake.path, "--path", repo, "--base", base, "--output-dir", dir}
	require.Zero(t, cli.Run(args, env, &stdout, &stderr), stderr.String())
	return dir, stdout.String(), stderr.String()
}

func TestOfflineListsSecretIdentities(t *testing.T) {
	repo := fixtureRepo(t)
	head := flateResult{stdout: `[
		{"apiVersion":"v1","kind":"Secret","metadata":{"namespace":"apps","name":"new","labels":{"kustomize.toolkit.fluxcd.io/name":"app","kustomize.toolkit.fluxcd.io/namespace":"flux-system"}}},
		{"apiVersion":"v1","kind":"Secret","metadata":{"namespace":"apps","name":"shared"},"stringData":{"key":"after"}}
	]`}
	base := flateResult{stdout: `[
		{"apiVersion":"v1","kind":"Secret","metadata":{"namespace":"apps","name":"old","labels":{"helm.toolkit.fluxcd.io/name":"release","helm.toolkit.fluxcd.io/namespace":"charts"}}},
		{"apiVersion":"v1","kind":"Secret","metadata":{"namespace":"apps","name":"shared"},"stringData":{"key":"before"}}
	]`}
	fake := fakeFlateSecrets(t, repo, flateResult{}, flateResult{stdout: "{}"}, head, base)
	dir, comment, stderr := runSecretReport(t, repo, "main", fake, nil)
	require.Empty(t, stderr)
	require.Contains(t, comment, "**1 created / 0 changed / 1 deleted**")
	require.Contains(t, comment, "| 🟢 created | Secret | `apps/new` | Kustomization flux-system/app | added |")
	require.Contains(t, comment, "| 🔴 deleted | Secret | `apps/old` | HelmRelease charts/release | removed |")
	require.NotContains(t, comment, "shared")
	require.NotContains(t, comment, "<details>")
	require.NotContains(t, comment, "#### ")
	require.JSONEq(t, `{"status":"ok","live":{"status":"offline","reason":"no kubeconfig configured"},"base":"main","suppressed":[],"changes":[
		{"action":"created","apiVersion":"v1","kind":"Secret","namespace":"apps","name":"new","owner":{"kind":"Kustomization","namespace":"flux-system","name":"app","path":""},"source":"base","whatChanged":"added","edits":[]},
		{"action":"deleted","apiVersion":"v1","kind":"Secret","namespace":"apps","name":"old","owner":{"kind":"HelmRelease","namespace":"charts","name":"release","path":""},"source":"base","whatChanged":"removed","edits":[]}
	],"validation":{"checked":0,"skipped":0,"invalid":0}}`, readFile(t, filepath.Join(dir, "changes.json")))
}

func TestOfflineSecretCaveat(t *testing.T) {
	const old = "Secrets and CustomResourceDefinitions are not in this diff. Checksum annotations and Helm chart metadata are omitted."
	const caveat = "CustomResourceDefinitions are not in this diff. Secrets are listed by name only, and Secret value changes are never shown. Checksum annotations and Helm chart metadata are omitted."
	for _, tt := range []struct{ name, head, want string }{
		{"with rows", `[{"apiVersion":"v1","kind":"Secret","metadata":{"name":"new"}}]`, caveat},
		{"without rows", "[]", old},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := fixtureRepo(t)
			fake := fakeFlateSecrets(t, repo, flateResult{}, flateResult{stdout: "{}"}, flateResult{stdout: tt.head}, flateResult{stdout: "[]"})
			_, comment, _ := runSecretReport(t, repo, "main", fake, nil)
			require.Contains(t, comment, tt.want)
			require.Equal(t, 1, strings.Count(comment, tt.want))
			require.Equal(t, strings.Count(tt.want, "Secret value changes are never shown"), strings.Count(comment, "Secret value changes are never shown"))
		})
	}
}

func TestOfflineSecretCanary(t *testing.T) {
	const canary = "private-secret-value-canary"
	const doc = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"private"},"stringData":{"value":"` + canary + `"}}`
	for _, tt := range []struct {
		name   string
		base   flateResult
		reason string
	}{
		{"success", flateResult{stdout: "[]", stderr: canary}, ""},
		{"exit", flateResult{stdout: "[" + doc + "]", stderr: canary, code: 7}, "flate exited with status 7"},
		{"truncated", flateResult{stdout: "[" + doc[:len(doc)-1], stderr: canary}, "document 1 (Secret) could not be parsed"},
		{"wrong type", flateResult{stdout: `[{},{"kind":"Secret","metadata":{"name":["` + canary + `"]}}]`, stderr: canary}, "document 2 (Secret) could not be parsed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := fixtureRepo(t)
			fake := fakeFlateSecrets(t, repo, flateResult{}, flateResult{stdout: "{}"}, flateResult{stdout: "[" + doc + "]", stderr: canary}, tt.base)
			dir, stdout, stderr := runSecretReport(t, repo, "main", fake, nil)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			full := readFile(t, filepath.Join(dir, "report-full.md"))
			json := readFile(t, filepath.Join(dir, "changes.json"))
			for _, output := range []string{stdout, stderr, comment, full, json} {
				require.NotContains(t, output, canary)
			}
			require.Empty(t, stderr)
			if tt.reason == "" {
				require.Contains(t, comment, "| Secret | `private` |")
				require.NotContains(t, json, "secretWarning")
			} else {
				warning := "Secrets could not be listed: " + tt.reason + "."
				require.Contains(t, comment, "**0 created / 0 changed / 0 deleted**\n\n⚠️ "+warning+"\n")
				require.Contains(t, full, "⚠️ "+warning+"\n")
				require.JSONEq(t, `{"status":"partial","live":{"status":"offline","reason":"no kubeconfig configured"},"base":"main","changes":[],"suppressed":[],"validation":{"checked":0,"skipped":0,"invalid":0},"secretWarning":"`+warning+`"}`, json)
			}
		})
	}
}

func TestOfflineSecretBuildDoesNotUseCache(t *testing.T) {
	repo := fixtureRepo(t)
	home := t.TempDir()
	cache := filepath.Join(home, "cache")
	fake := fakeFlateCommands(t, flateResult{}, flateResult{stdout: "{}"})
	runSecretReport(t, repo, "main", fake, []string{"HOME=" + home, "FLATE_CACHE_DIR=" + cache})
	argv := readFile(t, fake.argv)
	require.Equal(t, 2, strings.Count(argv, "\nbuild\n--only-kinds=Secret\n-p\n"))
	require.Equal(t, 3, strings.Count(argv, "\n-o\njson\n"))
	require.NotContains(t, argv, "--cache-dir")
	require.NotContains(t, argv, "--skip-kinds")
	require.NotContains(t, readFile(t, fake.env), "FLATE_CACHE_DIR")
	require.NoDirExists(t, cache)
}

func TestOfflineSecretBuildUsesBaseTree(t *testing.T) {
	repo := fixtureRepo(t)
	subdir := filepath.Join(repo, "cluster")
	require.NoError(t, os.Mkdir(subdir, 0o755))
	marker := filepath.Join(subdir, "marker")
	require.NoError(t, os.WriteFile(marker, []byte("base contents"), 0o644))
	require.NoError(t, os.Symlink("marker", filepath.Join(subdir, "link")))
	fixtureGit(t, repo, "add", ".")
	fixtureGit(t, repo, "commit", "-qm", "base marker")
	require.NoError(t, os.WriteFile(marker, []byte("head contents"), 0o644))
	fixtureGit(t, repo, "add", ".")
	fixtureGit(t, repo, "commit", "-qm", "change marker")

	fake := fakeFlateSecrets(t, subdir, flateResult{}, flateResult{stdout: "{}"}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"})
	record := filepath.Join(t.TempDir(), "base")
	script := strings.Replace(readFile(t, fake.path), "build)\n", "build)\n"+`
if [ "$4" != `+shellQuote(subdir)+` ]; then
    [ ! -L "$4/link" ] && [ ! -e "$4/link" ] || exit 99
    { printf '%s\n' "$4"; [ -d "$4/../.git" ] && printf 'git root\n'; /bin/cat "$4/marker"; } > `+shellQuote(record)+`
fi
`, 1)
	require.NoError(t, os.WriteFile(fake.path, []byte(script), 0o755))
	_, comment, _ := runSecretReport(t, subdir, "HEAD~1", fake, nil)
	require.NotContains(t, comment, "Secrets could not be listed")
	basePath, rest, _ := strings.Cut(readFile(t, record), "\n")
	// flate finds the Flux paths from the git root, so the copy needs one.
	gitRoot, contents, _ := strings.Cut(rest, "\n")
	require.Equal(t, "git root", gitRoot)
	require.Equal(t, "base contents", contents)
	require.Equal(t, "cluster", filepath.Base(basePath))
	relative, err := filepath.Rel(repo, basePath)
	require.NoError(t, err)
	require.False(t, filepath.IsLocal(relative))
	require.NoDirExists(t, filepath.Dir(basePath))
}

func TestOfflineSecretBuildRejectsInvalidBase(t *testing.T) {
	for _, base := range []string{"--help", "missing-revision"} {
		t.Run(base, func(t *testing.T) {
			repo := fixtureRepo(t)
			fake := fakeFlateCommands(t, flateResult{}, flateResult{stdout: "{}"})
			_, comment, stderr := runSecretReport(t, repo, base, fake, nil)
			require.Empty(t, stderr)
			require.Contains(t, comment, "⚠️ Secrets could not be listed: could not read the base revision.")
			require.Equal(t, "test\n-p\n"+repo+"\n--no-progress\nbuild\n-p\n"+repo+"\n--no-progress\ndiff\n-p\n"+repo+"\n--base\n"+base+"\n-o\njson\n--strip-attr\nhelm.sh/chart\n--strip-attr\napp.kubernetes.io/version\n--strip-attr\nchart\n--no-progress\n", readFile(t, fake.argv))
		})
	}
}

func TestOfflineSecretReaderFiltersDocuments(t *testing.T) {
	for _, head := range []string{"", "[]", `[
		{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"config"}},
		{"apiVersion":"v2","kind":"Secret","metadata":{"name":"future"}},
		{"apiVersion":"v1","kind":"Secret","metadata":{"name":"shared","namespace":"other"}}
	]`} {
		repo := fixtureRepo(t)
		base := flateResult{stdout: `[{"apiVersion":"v1","kind":"Secret","metadata":{"name":"shared","namespace":"apps"}}]`}
		fake := fakeFlateSecrets(t, repo, flateResult{}, flateResult{stdout: "{}"}, flateResult{stdout: head}, base)
		_, comment, _ := runSecretReport(t, repo, "main", fake, nil)
		require.Contains(t, comment, "| 🔴 deleted | Secret | `apps/shared` | Kustomization | removed |")
		require.NotContains(t, comment, "Secrets could not be listed")
		require.NotContains(t, comment, "| ConfigMap |")
		require.NotContains(t, comment, "`future`")
		if strings.Contains(head, "other") {
			require.Contains(t, comment, "| 🟢 created | Secret | `other/shared` | Kustomization | added |")
		}
	}
}
