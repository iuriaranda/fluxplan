package cli_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestRenderPasses(t *testing.T) {
	fake := newFakeFlate(t, "rendered\n", "", 0)
	outputDir := filepath.Join(t.TempDir(), "reports")
	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--path", fixtureRepo(t), "--output-dir", outputDir, "--flate", fake.path}, nil, &stdout, &stderr)

	require.Zero(t, code, stderr.String())
	comment := readFile(t, filepath.Join(outputDir, "comment.md"))
	require.Contains(t, comment, "Render check: passed")
	require.Equal(t, comment, readFile(t, filepath.Join(outputDir, "report-full.md")))
	require.Equal(t, "{\"status\":\"ok\",\"live\":{\"status\":\"offline\",\"reason\":\"no kubeconfig configured\"},\"base\":\"\",\"changes\":[],\"suppressed\":[],\"validation\":{\"checked\":0,\"skipped\":0,\"invalid\":0}}\n", readFile(t, filepath.Join(outputDir, "changes.json")))
}

func TestRenderFails(t *testing.T) {
	fake := newFakeFlate(t, "blocked resource\n", "missing input\n", 9)
	outputDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--path", fixtureRepo(t), "--output-dir", outputDir, "--flate", fake.path}, nil, &stdout, &stderr)

	require.Equal(t, 1, code, stderr.String())
	comment := readFile(t, filepath.Join(outputDir, "comment.md"))
	headline, _, _ := strings.Cut(comment, "\n")
	require.Equal(t, "## ❌ Render check failed", headline)
	require.Contains(t, comment, "\x60\x60\x60\nblocked resource\nmissing input\n\x60\x60\x60\n")
	require.Equal(t, comment, readFile(t, filepath.Join(outputDir, "report-full.md")))
	require.Equal(t, "{\"status\":\"failed\",\"live\":{\"status\":\"offline\",\"reason\":\"no kubeconfig configured\"},\"base\":\"\",\"changes\":[],\"suppressed\":[]}\n", readFile(t, filepath.Join(outputDir, "changes.json")))
}

func TestRenderFailureFormatsOutput(t *testing.T) {
	fake := newFakeFlate(t, "\x1b[31mer\x01ror\x1b[0m\r\n\x60\x60\x60\n\x60\x60\x60\x60\n\x1b]0;title\x07de\u202etails\u2060\n\t</details>\n<script>alert(1)</script>\u009b0m\t\n\n", "", 1)
	outputDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--path", fixtureRepo(t), "--output-dir", outputDir, "--flate", fake.path}, nil, &stdout, &stderr)

	require.Equal(t, 1, code, stderr.String())
	require.Equal(t, "## ❌ Render check failed\n\n\x60flate test\x60 exited 1.\n\n\x60\x60\x60\x60\x60\nerror\n\x60\x60\x60\n\x60\x60\x60\x60\ndetails\n\t</details>\n<script>alert(1)</script>\t\n\n\x60\x60\x60\x60\x60\n",
		readFile(t, filepath.Join(outputDir, "comment.md")))
}

func TestFlateArguments(t *testing.T) {
	for _, test := range []struct {
		name  string
		env   []string
		flags []string
		want  bool
	}{
		{name: "local"},
		{name: "outside GitHub Actions", env: []string{"GITHUB_ACTIONS=false"}},
		{name: "GitHub Actions", env: []string{"GITHUB_ACTIONS=true"}, want: true},
		{name: "explicit true", flags: []string{"--restrict-egress"}, want: true},
		{name: "explicit false in CI", env: []string{"GITHUB_ACTIONS=true"}, flags: []string{"--restrict-egress=false"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeFlate(t, "", "", 0)
			path := fixtureRepo(t)
			args := append([]string{"--path", path, "--output-dir", t.TempDir(), "--flate", fake.path}, test.flags...)
			var stdout, stderr bytes.Buffer
			require.Zero(t, cli.Run(args, test.env, &stdout, &stderr), stderr.String())
			expected := "test\n-p\n" + path + "\n--no-progress\n"
			if test.want {
				expected += "--restrict-egress\n"
			}
			require.Equal(t, expected+strings.Replace(expected, "test", "build", 1), readFile(t, fake.argv))
		})
	}
}

func TestFlateEnvironmentIsScrubbed(t *testing.T) {
	fake := newFakeFlate(t, "", "render failed", 1)
	outputDir := t.TempDir()
	env := []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "https_proxy=http://proxy.example"}
	blocked := map[string]string{
		"GITHUB_TOKEN":                   "canary-github-token",
		"ACTIONS_RUNTIME_TOKEN":          "canary-runtime-token",
		"ACTIONS_ID_TOKEN_REQUEST_TOKEN": "canary-id-token",
		"FLATE_CACHE_DIR":                "/tmp/canary-cache",
		"FLATE_SKIP_KINDS":               "canary-skip-kinds",
		"CUSTOM_SECRET":                  "canary-custom-secret",
	}
	for key, value := range blocked {
		t.Setenv(key, value)
		env = append(env, key+"="+value)
	}
	var stdout, stderr bytes.Buffer
	code := cli.Run([]string{"--path", fixtureRepo(t), "--output-dir", outputDir, "--flate", fake.path}, env, &stdout, &stderr)

	require.Equal(t, 1, code, stderr.String())
	childEnv := strings.Split(readFile(t, fake.env), "\n")
	for _, entry := range env[:3] {
		key, _, _ := strings.Cut(entry, "=")
		require.Truef(t, slices.Contains(childEnv, key+"-matches"), "missing allowed environment entry %s", key)
	}
	for _, entry := range childEnv {
		key, _, _ := strings.Cut(entry, "=")
		_, forbidden := blocked[key]
		require.Falsef(t, forbidden, "child received %s", key)
	}
	require.NotContains(t, readFile(t, fake.argv), "--cache-dir")

	outputs := []string{stdout.String(), stderr.String()}
	for _, name := range []string{"comment.md", "report-full.md", "changes.json"} {
		outputs = append(outputs, readFile(t, filepath.Join(outputDir, name)))
	}
	for _, output := range outputs {
		for _, value := range blocked {
			require.NotContains(t, output, value)
		}
	}
}

func TestFlagAndEnvironmentPrecedence(t *testing.T) {
	for _, test := range []struct {
		name      string
		override  bool
		envEgress string
		flag      string
		ci        string
		want      bool
	}{
		{name: "env enables egress restriction", envEgress: "true", ci: "false", want: true},
		{name: "env disables egress restriction", envEgress: "false", ci: "true"},
		{name: "flags override env", override: true, envEgress: "true", flag: "false"},
		{name: "flags override invalid env", override: true, envEgress: "invalid", flag: "true", want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeFlate(t, "", "", 0)
			path, outputDir := fixtureRepo(t), t.TempDir()
			env := []string{
				"FLUXPLAN_PATH=" + path, "FLUXPLAN_OUTPUT_DIR=" + outputDir,
				"FLUXPLAN_FLATE=" + fake.path, "FLUXPLAN_RESTRICT_EGRESS=" + test.envEgress,
				"GITHUB_ACTIONS=" + test.ci,
			}
			var args []string
			if test.override {
				env[0] = "FLUXPLAN_PATH=unused-path"
				env[1] = "FLUXPLAN_OUTPUT_DIR=" + filepath.Join(outputDir, "unused")
				env[2] = "FLUXPLAN_FLATE=unused-flate"
				args = []string{"--path=" + path, "--output-dir=" + outputDir, "--flate=" + fake.path, "--restrict-egress=" + test.flag}
			}
			var stdout, stderr bytes.Buffer
			require.Zero(t, cli.Run(args, env, &stdout, &stderr), stderr.String())
			expected := "test\n-p\n" + path + "\n--no-progress\n"
			if test.want {
				expected += "--restrict-egress\n"
			}
			require.Equal(t, expected+strings.Replace(expected, "test", "build", 1), readFile(t, fake.argv))
			require.Contains(t, readFile(t, filepath.Join(outputDir, "comment.md")), "Render check: passed")
		})
	}
}

func TestFlateCannotStart(t *testing.T) {
	for _, name := range []string{"missing", "not executable"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			binary := filepath.Join(dir, "flate")
			if name == "not executable" {
				require.NoError(t, os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o644))
			}
			outputDir := filepath.Join(dir, "reports")
			var stdout, stderr bytes.Buffer
			code := cli.Run([]string{"--path", fixtureRepo(t), "--output-dir", outputDir, "--flate", binary}, nil, &stdout, &stderr)

			require.Equal(t, 2, code)
			require.Contains(t, stderr.String(), "start flate")
			require.NoDirExists(t, outputDir)
			require.Empty(t, stdout.String())
		})
	}
}

func TestVersion(t *testing.T) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	require.Zero(t, cli.Run([]string{"version"}, nil, &stdout, &stderr), stderr.String())
	require.Equal(t, "dev\n", stdout.String())
	require.Empty(t, stderr.String())
}

func TestUsageErrors(t *testing.T) {
	for _, test := range []struct {
		args []string
		env  []string
		want string
	}{
		{args: []string{"--bogus"}, want: "flag provided but not defined"},
		{args: []string{"-o", "yaml"}, want: "output must be markdown or json"},
		{env: []string{"FLUXPLAN_OUTPUT=yaml"}, want: "output must be markdown or json"},
		{env: []string{"FLUXPLAN_FULL=maybe"}, want: "FLUXPLAN_FULL must be a boolean"},
		{args: []string{"--path"}, want: "flag needs an argument"},
		{args: []string{"--restrict-egress=maybe"}, want: "invalid boolean"},
		{args: []string{"bogus"}, want: "unexpected argument"},
		{args: []string{"version", "extra"}, want: "unexpected argument"},
		{env: []string{"FLUXPLAN_RESTRICT_EGRESS=maybe"}, want: "FLUXPLAN_RESTRICT_EGRESS must be a boolean"},
	} {
		t.Run(test.want, func(t *testing.T) {
			t.Chdir(t.TempDir())
			var stdout, stderr bytes.Buffer
			require.Equal(t, 2, cli.Run(test.args, test.env, &stdout, &stderr))
			require.Contains(t, stderr.String(), test.want)
			require.Empty(t, stdout.String())
			require.NoFileExists(t, "comment.md")
		})
	}
}
