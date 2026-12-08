package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

const (
	ageBegin   = "-----BEGIN AGE ENCRYPTED FILE-----"
	ageEnd     = "-----END AGE ENCRYPTED FILE-----"
	customPair = "x_internal_id: CANARYCUSTOM"
)

var credentialCanaries = []string{
	"ENC[AES256_GCM,data:CANARYENC,iv:x,tag:y,type:str]",
	ageBegin + "\nCANARYAGE\n" + ageEnd,
	"AGE-SECRET-KEY-1CANARYAGEKEY",
	"-----BEGIN RSA PRIVATE KEY-----\nCANARYPEM\n-----END RSA PRIVATE KEY-----",
	"password: CANARYPW",
	"MOSQUITTO_PASSWORD=CANARYPW2", //nolint:misspell // Mosquitto is the broker name.
	`"client_secret": "CANARY SECRET WITH SPACE"`,
	"Authorization: Bearer CANARYBEARER",
}

func redactDiff(t *testing.T, rows ...map[string]any) flateResult {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"changes": rows})
	require.NoError(t, err)
	return flateResult{stdout: string(raw)}
}

func requireRedacted(t *testing.T, dir, stdout, stderr string) {
	t.Helper()
	for name, output := range map[string]string{
		"stdout": stdout, "stderr": stderr,
		"comment.md":     readFile(t, filepath.Join(dir, "comment.md")),
		"report-full.md": readFile(t, filepath.Join(dir, "report-full.md")),
		"changes.json":   readFile(t, filepath.Join(dir, "changes.json")),
	} {
		require.NotContains(t, output, "CANARY", name)
	}
}

func TestRedactsDiffOutputs(t *testing.T) {
	log := strings.Join(credentialCanaries, "\n")
	manifest := func(side string) map[string]any {
		return map[string]any{
			"data":     map[string]any{"log": side + "\n" + log, "dbPassword": side + " CANARYSCALAR WITH SPACE", "apiKey": map[string]any{"mode": "nested-safe"}},
			"metadata": map[string]any{"annotations": map[string]any{"example.com/note": side + "\n" + log}},
		}
	}
	diff := redactDiff(t,
		map[string]any{"kind": "ConfigMap", "name": "updated", "old": manifest("before"), "new": manifest("after")},
		map[string]any{"kind": "ConfigMap", "name": "created", "status": "added", "new": manifest("created")},
		map[string]any{"kind": "ConfigMap", "name": "deleted", "status": "removed", "old": manifest("deleted")},
	)
	for _, format := range []string{"markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, diff, []string{"-o", format}, nil)
			require.Zero(t, code, stderr)
			requireRedacted(t, dir, stdout, stderr)
			changes := readFile(t, filepath.Join(dir, "changes.json"))
			require.True(t, json.Valid([]byte(changes)))
			require.Contains(t, changes, `{"path":"data.dbPassword","change":"changed","old":"[redacted]","new":"[redacted]"}`)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Contains(t, comment, "**1 created / 1 changed / 1 deleted**")
			require.Contains(t, comment, "data.dbPassword:\n- `\"[redacted]\"`\n+ `\"[redacted]\"`")
			require.Contains(t, comment, "mode: nested-safe")
			if format == "json" {
				require.Equal(t, changes, stdout)
			} else {
				require.Equal(t, comment, stdout)
			}
		})
	}
}

// runRedaction uses the fixture renderer for failure and argument tests.
func runRedaction(t *testing.T, render flateResult, args, env []string) (int, string, string, string) {
	t.Helper()
	fake := fakeFlateCommands(t, render, flateResult{})
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	code := cli.Run(append([]string{"--flate", fake.path, "--output-dir", dir}, args...), env, &stdout, &stderr)
	return code, dir, stdout.String(), stderr.String()
}

func TestRedactsFailureLogsBeforeBudgeting(t *testing.T) {
	for _, tt := range []struct{ name, log string }{
		{"complete blocks", strings.Join(credentialCanaries, "\n")},
		{"age block across budget cut", ageBegin + "\n" + strings.Repeat("block body\n", 30) + "CANARYAGETAIL\n" + ageEnd},
		{"unterminated age", ageBegin + "\n" + strings.Repeat("block body\n", 30) + "CANARYTRUNCATEDAGE"},
		{"unterminated SOPS", "ENC[CANARYTRUNCATEDSOPS\nfollowing line"},
		{"unterminated PEM", "-----BEGIN PRIVATE KEY-----\nCANARYTRUNCATEDPEM"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The start of the block falls in the middle of the log. The tail
			// can fit the body of the block even when the budget drops its start.
			log := "start\n" + strings.Repeat("intermediate diagnostic\n", 40) + tt.log
			code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: log, code: 7}, []string{"--max-comment-bytes", "290"}, nil)
			require.Equal(t, 1, code, stderr)
			requireRedacted(t, dir, stdout, stderr)
			require.Contains(t, stdout, "## ❌ Render check failed")
			require.Contains(t, stdout, "Log truncated")
			require.LessOrEqual(t, len(stdout), 290)
			require.Contains(t, readFile(t, filepath.Join(dir, "report-full.md")), "[redacted]")
		})
	}
}

func TestRedactsStderr(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"start failure", []string{"--flate", "/nonexistent/password=CANARYPW"}, "fluxplan: start flate:"},
		{"unknown flag", []string{"--unknown-" + credentialCanaries[4]}, "flag provided but not defined"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			code, _, stdout, stderr := runRedaction(t, flateResult{}, tt.args, nil)
			require.Equal(t, 2, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, tt.want)
			require.NotContains(t, stderr, "CANARY")
			require.Contains(t, stderr, "password")
			require.Contains(t, stderr, "[redacted]")
		})
	}
}

func TestRedactionKeepsHarmlessKeys(t *testing.T) {
	const harmless = "secretName: my-secret\nimagePullSecrets: pull-auth\ntokenizer: abc\nkeyboard: x\nautomountServiceAccountToken: true\npassword:\n  nested: x"
	log := "before\n" + harmless
	diff := redactDiff(t, map[string]any{
		"kind": "ConfigMap", "name": "safe",
		"old": map[string]any{"spec": map[string]any{"replicas": 1, "automountServiceAccountToken": true}, "data": map[string]any{"log": log}},
		"new": map[string]any{"spec": map[string]any{"replicas": 2, "automountServiceAccountToken": false}, "data": map[string]any{"log": "after\n" + harmless}},
	})
	code, dir, stdout, stderr := runOffline(t, diff, nil, nil)
	require.Zero(t, code, stderr)
	for _, line := range strings.Split(harmless, "\n") {
		require.Contains(t, stdout, line)
	}
	require.Contains(t, stdout, "spec.replicas:\n- 1\n+ 2")
	require.Contains(t, stdout, "automountServiceAccountToken:\n- true\n+ false")
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), `{"path":"spec.replicas","change":"changed","old":1,"new":2}`)
}

func TestRedactionExtraPatterns(t *testing.T) {
	const secondPair = "trace-ref=SECONDVALUE"
	diff := redactDiff(t, map[string]any{
		"kind": "ConfigMap", "name": "custom",
		"new": map[string]any{"data": map[string]any{"log": customPair + "\n" + secondPair, "prefix.X_INTERNAL_ID": "CANARYSTRUCTURAL"}},
		"old": map[string]any{"data": map[string]any{"log": "before", "prefix.X_INTERNAL_ID": "old CANARYSTRUCTURAL"}},
	})
	for _, tt := range []struct {
		name           string
		args, env      []string
		custom, second bool
	}{
		{name: "default", custom: true, second: true},
		{name: "flag", args: []string{"--redact-key", "x_internal_id"}, second: true},
		{name: "repeated flag", args: []string{"--redact-key", "x_internal_id", "--redact-key", "trace[-_]ref"}},
		{name: "env", env: []string{"FLUXPLAN_REDACT_KEYS=x_internal_id\ntrace[-_]ref"}},
		{name: "flag replaces env", args: []string{"--redact-key", "trace[-_]ref"}, env: []string{"FLUXPLAN_REDACT_KEYS=x_internal_id"}, custom: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, diff, tt.args, tt.env)
			require.Zero(t, code, stderr)
			changes := readFile(t, filepath.Join(dir, "changes.json"))
			require.True(t, json.Valid([]byte(changes)))
			for _, output := range []string{stdout, changes, readFile(t, filepath.Join(dir, "report-full.md"))} {
				require.Equal(t, tt.custom, strings.Contains(output, "CANARYCUSTOM"))
				require.Equal(t, tt.custom, strings.Contains(output, "CANARYSTRUCTURAL"))
				require.Equal(t, tt.second, strings.Contains(output, "SECONDVALUE"))
			}
		})
	}
}

func TestRedactionRejectsInvalidPatterns(t *testing.T) {
	for _, tt := range []struct {
		name      string
		args, env []string
	}{
		{"flag", []string{"--redact-key", "valid", "--redact-key", "[CANARYINVALID"}, nil},
		{"whitespace", []string{"--redact-key", "valid", "--redact-key", " \t"}, nil},
		{"env", nil, []string{"FLUXPLAN_REDACT_KEYS=valid\n[CANARYINVALID"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			code, dir, stdout, stderr := runRedaction(t, flateResult{}, tt.args, tt.env)
			require.Equal(t, 2, code)
			require.Empty(t, stdout)
			require.Equal(t, "fluxplan: --redact-key: invalid pattern 2\n", stderr)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

func TestRedactionPreservesCredentialEditKinds(t *testing.T) {
	diff := redactDiff(t, map[string]any{
		"kind": "ConfigMap", "name": "scalar-credentials",
		"old": map[string]any{"data": map[string]any{"password": "CANARYREMOVED"}},
		"new": map[string]any{"data": map[string]any{"access_key": 1234567, "enabledToken": true}},
	})
	code, dir, stdout, stderr := runOffline(t, diff, nil, nil)
	require.Zero(t, code, stderr)
	requireRedacted(t, dir, stdout, stderr)
	require.Contains(t, stdout, "data.password`: removed")
	require.Contains(t, stdout, "data.access_key`: added")
	changes := readFile(t, filepath.Join(dir, "changes.json"))
	require.Contains(t, changes, `{"path":"data.password","change":"removed","old":"[redacted]","new":null}`)
	require.Contains(t, changes, `{"path":"data.access_key","change":"added","old":null,"new":"[redacted]"}`)
	require.Contains(t, changes, `{"path":"data.enabledToken","change":"added","old":null,"new":true}`)
}

func TestRedactsQuotedArgumentError(t *testing.T) {
	code, _, stdout, stderr := runRedaction(t, flateResult{}, []string{`"password": "CANARY QUOTED ARGUMENT"`}, nil)
	require.Equal(t, 2, code)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "unexpected argument")
	require.NotContains(t, stderr, "CANARY")
	require.NotContains(t, stderr, "QUOTED ARGUMENT")
}

func TestRedactsWholeTextCredentialValues(t *testing.T) {
	log := strings.Join([]string{
		`password: "before \"quoted\" CANARYESCAPED"`,
		"token: 'CANARY SINGLE QUOTED'",
		"Authorization=Basic CANARYBASIC",
		"api_key: [redacted]CANARYSUFFIX",
		"diagnostic after credentials",
	}, "\n")
	code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: log, code: 7}, nil, nil)
	require.Equal(t, 1, code, stderr)
	requireRedacted(t, dir, stdout, stderr)
	require.Contains(t, stdout, `password: "[redacted]"`)
	require.Contains(t, stdout, "token: '[redacted]'")
	require.Contains(t, stdout, "Authorization=[redacted]")
	require.Contains(t, stdout, "diagnostic after credentials")
}

func TestRedactsPlaceholderReferences(t *testing.T) {
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "odd.sops.yaml", `apiVersion: v1
kind: Secret
metadata: {name: "password=CANARYPW", namespace: flux-system}
stringData:
  KEY: ENC[CANARYENC]
sops: {age: [{recipient: age}]}
`)
	blocked := "  ⊘  Kustomization  flux-system/components  blocked by flux-system/password=CANARYPW (not found)\n✗ 0 passed · 1 blocked\n"
	fake := fakePlaceholderFlate(t, repo, blocked, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	require.Contains(t, outputs[2], "### Placeholder inputs")
	for i, output := range outputs {
		require.NotContains(t, output, "CANARY", i)
	}
}

func TestRedactsReportURL(t *testing.T) {
	args := []string{"--max-comment-bytes", "6000", "--report-url", "https://example.com/run?token=CANARYTOKEN"}
	code, dir, stdout, stderr := runOffline(t, longFencedDiff(t), args, nil)
	require.Zero(t, code, stderr)
	requireRedacted(t, dir, stdout, stderr)
	// The link keeps its delimiters, so the URL is redacted before rendering.
	require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), "[full report](<https://example.com/run?token=[redacted]>)")
}

func TestRedactsPlaceholderFailureMessage(t *testing.T) {
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "odd.sops.yaml", `apiVersion: v1
kind: Secret
metadata: {name: "password=CANARYPW", namespace: flux-system}
stringData:
  "bad key": ENC[CANARYENC]
sops: {age: [{recipient: age}]}
`)
	blocked := "  ⊘  Kustomization  flux-system/components  blocked by flux-system/password=CANARYPW (not found)\n✗ 0 passed · 1 blocked\n"
	fake := fakePlaceholderFlate(t, repo, blocked, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Equal(t, 1, code, outputs[1])
	require.Contains(t, outputs[2], "not a valid Kubernetes key")
	for i, output := range outputs {
		require.NotContains(t, output, "CANARY", i)
	}
}

func TestRedactsStderrWithCustomPatterns(t *testing.T) {
	args := []string{"--redact-key", "internal_id", "--flate", "/nonexistent/x_internal_id=CANARYCUSTOM"}
	code, _, _, stderr := runRedaction(t, flateResult{}, args, nil)
	require.Equal(t, 2, code)
	require.Contains(t, stderr, "fluxplan: start flate:")
	require.NotContains(t, stderr, "CANARY")
}
