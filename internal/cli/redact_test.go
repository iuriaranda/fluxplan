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
	const harmless = "secretName: my-secret\nimagePullSecrets: pull-auth\ntokenizer: abc\nkeyboard: x\nautomountServiceAccountToken: true\nmaxTokens: 8192\npassword:\n  nested: x"
	log := "before\n" + harmless
	diff := redactDiff(t, map[string]any{
		"kind": "ConfigMap", "name": "safe",
		"old": map[string]any{"spec": map[string]any{"replicas": 1, "automountServiceAccountToken": true, "maxTokens": 8192}, "data": map[string]any{"log": log}},
		"new": map[string]any{"spec": map[string]any{"replicas": 2, "automountServiceAccountToken": false, "maxTokens": 9000}, "data": map[string]any{"log": "after\n" + harmless}},
	})
	code, dir, stdout, stderr := runOffline(t, diff, nil, nil)
	require.Zero(t, code, stderr)
	for _, line := range strings.Split(harmless, "\n") {
		require.Contains(t, stdout, line)
	}
	require.Contains(t, stdout, "spec.replicas:\n- 1\n+ 2")
	require.Contains(t, stdout, "automountServiceAccountToken:\n- true\n+ false")
	require.Contains(t, stdout, "maxTokens:\n- 8192\n+ 9000")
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

func TestRedactionEnvPatternLines(t *testing.T) {
	for _, tc := range []struct {
		name, value, diagnostic string
		args                    []string
		custom                  bool
	}{
		{name: "trailing newline", value: "x_internal_id\n", custom: true},
		{name: "CRLF", value: "  x_internal_id \r\n\t\r\n", custom: true},
		{name: "blank", value: " \r\n\t\n"},
		{name: "empty"},
		{name: "invalid", value: "\n valid \r\n\n [CANARYINVALID \r\n", diagnostic: "fluxplan: --redact-key: invalid pattern 2\n"},
		{name: "empty flag", args: []string{"--redact-key", ""}, diagnostic: "fluxplan: --redact-key: invalid pattern 1\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: customPair, code: 7}, tc.args, []string{"FLUXPLAN_REDACT_KEYS=" + tc.value})
			if tc.diagnostic != "" {
				require.Equal(t, 2, code)
				require.Equal(t, tc.diagnostic, stderr)
				return
			}
			require.Equal(t, 1, code, stderr)
			if tc.custom {
				requireRedacted(t, dir, stdout, stderr)
			} else {
				require.Contains(t, stdout, customPair)
			}
		})
	}
}

func TestRedactsCredentialBlockScalars(t *testing.T) {
	block := func(side string) string {
		return "  password: |- # credential\n    CANARY" + side + "\n\n      CANARYMORE\n  mode: safe\n" +
			"token: >+\n  CANARYFOLDED\napi_key: |2\n  CANARYINDENT\nstatus: ok"
	}
	for _, tc := range []struct{ name, separator string }{{"plain", "\n"}, {"escaped", `\n`}} {
		t.Run(tc.name, func(t *testing.T) {
			display := func(side string) string {
				if tc.separator == "\n" {
					return block(side)
				}
				return `"settings\n` + strings.ReplaceAll(block(side), "\n", tc.separator) + `"`
			}
			want := "password: |- # credential" + tc.separator + "    [redacted]" + tc.separator + "  mode: safe"
			t.Run("log", func(t *testing.T) {
				code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: display("LOG"), code: 7}, nil, nil)
				require.Equal(t, 1, code, stderr)
				requireRedacted(t, dir, stdout, stderr)
				require.Contains(t, stdout, want)
				require.Contains(t, stdout, "status: ok")
			})
			t.Run("argument", func(t *testing.T) {
				code, _, _, stderr := runRedaction(t, flateResult{}, []string{"--unknown-\n" + display("ARG")}, nil)
				require.Equal(t, 2, code)
				require.NotContains(t, stderr, "CANARY")
				require.Contains(t, stderr, want)
			})
			diff := redactDiff(t, map[string]any{
				"kind": "ConfigMap", "name": "settings",
				"old": map[string]any{"data": map[string]any{"config": display("OLD")}},
				"new": map[string]any{"data": map[string]any{"config": display("NEW")}},
			})
			for _, format := range []string{"markdown", "json"} {
				t.Run(format, func(t *testing.T) {
					code, dir, stdout, stderr := runOffline(t, diff, []string{"-o", format}, nil)
					require.Zero(t, code, stderr)
					requireRedacted(t, dir, stdout, stderr)
					require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), "status: ok")
				})
			}
		})
	}
}

func TestRedactsSlashCredentialKeys(t *testing.T) {
	manifest := func(side string) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"annotations": map[string]any{
				"vault.example.com/api-key": "CANARY" + side,
				"example.com/db-password":   "CANARYDB" + side,
				"example.com/token.note":    "safe annotation",
			}},
			"data": map[string]any{"log": "example.com/db-password: CANARYLOG\nstatus: " + side},
		}
	}
	diff := redactDiff(t,
		map[string]any{"kind": "ConfigMap", "name": "updated", "old": manifest("old"), "new": manifest("new")},
		map[string]any{"kind": "ConfigMap", "name": "created", "status": "added", "new": manifest("created")},
		map[string]any{"kind": "ConfigMap", "name": "added-metadata", "old": map[string]any{}, "new": manifest("added-metadata")},
	)
	for _, format := range []string{"markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, diff, []string{"-o", format}, nil)
			require.Zero(t, code, stderr)
			requireRedacted(t, dir, stdout, stderr)
			changes := readFile(t, filepath.Join(dir, "changes.json"))
			require.Contains(t, changes, `{"path":"metadata.annotations.vault.example.com/api-key","change":"changed","old":"[redacted]","new":"[redacted]"}`)
			require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), "token.note: safe annotation")
		})
	}
}

func TestRedactsSensitiveArrayItems(t *testing.T) {
	manifest := func(side string, number int) map[string]any {
		return map[string]any{"data": map[string]any{
			"credentials": []any{"CANARY" + side, number, true, []any{"CANARYNESTED"}, map[string]any{"mode": "nested-safe", "token": "CANARYMAP"}},
			"tokens":      []any{"CANARYFIRST", "CANARYSECOND" + side},
		}}
	}
	diff := redactDiff(t,
		map[string]any{"kind": "ConfigMap", "name": "updated", "old": manifest("old", 1234567), "new": manifest("new", 2345678)},
		map[string]any{"kind": "ConfigMap", "name": "created", "status": "added", "new": manifest("created", 3456789)},
	)
	for _, format := range []string{"markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, diff, []string{"-o", format}, nil)
			require.Zero(t, code, stderr)
			requireRedacted(t, dir, stdout, stderr)
			changes := readFile(t, filepath.Join(dir, "changes.json"))
			require.Contains(t, changes, `"old":["[redacted]","[redacted]",true,["[redacted]"],{"mode":"nested-safe","token":"[redacted]"}]`)
			require.Contains(t, changes, `"new":["[redacted]","[redacted]",true`)
			for _, name := range []string{"comment.md", "report-full.md"} {
				output := readFile(t, filepath.Join(dir, name))
				require.NotContains(t, output, "3456789")
				require.Contains(t, output, "nested-safe")
			}
		})
	}
}

func TestRedactsEscapedJSONPairs(t *testing.T) {
	const log = `{\"password\": \"CANARY PASSWORD WITH SPACE\", \"token\":\"CANARYTOKEN\", \"client_secret\":\"before \\\"quoted\\\" CANARYSECRET\", \"mode\":\"safe\"}`
	const want = `{\"password\": \"[redacted]\", \"token\":\"[redacted]\", \"client_secret\":\"[redacted]\", \"mode\":\"safe\"}`
	t.Run("log", func(t *testing.T) {
		code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: log, code: 7}, nil, nil)
		require.Equal(t, 1, code, stderr)
		requireRedacted(t, dir, stdout, stderr)
		require.Contains(t, stdout, want)
	})
	t.Run("argument", func(t *testing.T) {
		code, _, _, stderr := runRedaction(t, flateResult{}, []string{"--unknown-" + log}, nil)
		require.Equal(t, 2, code)
		require.NotContains(t, stderr, "CANARY")
		require.Contains(t, stderr, want)
	})
}

func TestRedactsURLUserinfo(t *testing.T) {
	const log = "postgres://app:CANARYPG@db.example:5432/x\nredis://:CANARYREDIS@host\nhttps://user:CANARYHTTPS@host/path?x=1\nhttps://token:CANARYUSER@host\nssh://git@host\nhttps://host:8443/path"
	const want = "postgres://app:[redacted]@db.example:5432/x\nredis://:[redacted]@host\nhttps://user:[redacted]@host/path?x=1\nhttps://token:[redacted]@host\nssh://git@host\nhttps://host:8443/path"
	t.Run("log", func(t *testing.T) {
		code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: log, code: 7}, nil, nil)
		require.Equal(t, 1, code, stderr)
		requireRedacted(t, dir, stdout, stderr)
		require.Contains(t, stdout, want)
	})
	t.Run("argument", func(t *testing.T) {
		code, _, _, stderr := runRedaction(t, flateResult{}, []string{log}, nil)
		require.Equal(t, 2, code)
		require.NotContains(t, stderr, "CANARY")
		require.Contains(t, stderr, strings.ReplaceAll(want, "\n", `\n`))
	})
	diff := redactDiff(t, map[string]any{
		"kind": "ConfigMap", "name": "urls",
		"old": map[string]any{"data": map[string]any{"connection": "old\n" + log}},
		"new": map[string]any{"data": map[string]any{"connection": "new\n" + log}},
	})
	for _, format := range []string{"markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, diff, []string{"-o", format}, nil)
			require.Zero(t, code, stderr)
			requireRedacted(t, dir, stdout, stderr)
			require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), strings.ReplaceAll(want, "\n", `\n`))
		})
	}
	t.Run("report URL", func(t *testing.T) {
		args := []string{"--max-comment-bytes", "6000", "--report-url", "https://app:CANARYREPORT@host/path?x=1"}
		code, dir, stdout, stderr := runOffline(t, longFencedDiff(t), args, nil)
		require.Zero(t, code, stderr)
		requireRedacted(t, dir, stdout, stderr)
		require.Contains(t, stdout, "[full report](<https://app:[redacted]@host/path?x=1>)")
	})
}

func TestRedactsEnvEntries(t *testing.T) {
	args := []string{"--redact-key", "internal_id"}
	manifest := func(side string) map[string]any {
		env := []any{
			map[string]any{"value": "CANARY" + side, "name": "DB_PASSWORD"},
			map[string]any{"name": "X_INTERNAL_ID", "value": "CANARYCUSTOM" + side},
			map[string]any{"name": "DB_TOKEN", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "reference", "key": "external-key"}}},
			map[string]any{"name": "MODE", "value": "safe-" + side},
		}
		return map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "app", "env": env}},
		}}}}
	}
	diff := redactDiff(t,
		map[string]any{"kind": "Deployment", "name": "updated", "old": manifest("old"), "new": manifest("new")},
		map[string]any{"kind": "Deployment", "name": "created", "status": "added", "new": manifest("created")},
		map[string]any{"kind": "Deployment", "name": "deleted", "status": "removed", "old": manifest("deleted")},
		map[string]any{"kind": "Deployment", "name": "added-template", "old": map[string]any{}, "new": manifest("added-template")},
	)
	for _, format := range []string{"markdown", "json"} {
		t.Run(format, func(t *testing.T) {
			code, dir, stdout, stderr := runOffline(t, diff, append(append([]string{}, args...), "-o", format), nil)
			require.Zero(t, code, stderr)
			requireRedacted(t, dir, stdout, stderr)
			changes := readFile(t, filepath.Join(dir, "changes.json"))
			for _, name := range []string{"DB_PASSWORD", "X_INTERNAL_ID"} {
				require.Contains(t, changes, `{"path":"spec.template.spec.containers[name=app].env[name=`+name+`].value","change":"changed","old":"[redacted]","new":"[redacted]"}`)
			}
			require.Contains(t, changes, `"old":"safe-old","new":"safe-new"`)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Contains(t, comment, "external-key")
			require.Contains(t, comment, "safe-created")
			require.Contains(t, comment, "safe-deleted")
		})
	}
	t.Run("log", func(t *testing.T) {
		log := strings.Join([]string{
			"env: {name: DB_PASSWORD, value: CANARY FLOW, mode: safe}",
			`env: {"name": "X_INTERNAL_ID", "mode": "safe", "value": "CANARY QUOTED"}`,
			"{name: DB_PASSWORD, auth: {token: CANARYNESTED}, value: CANARY SIBLING}",
			"- name: DB_PASSWORD\n  value: CANARY BLOCK",
			"  name: X_INTERNAL_ID\n  value: 'CANARY CUSTOM'",
			"- name: DB_TOKEN\n  valueFrom: external-reference",
			"- name: DB_PASSWORD\n    value: different-indent",
			"{name: DB_PASSWORD}, {name: MODE, value: public-flow}",
			"- name: MODE\n  value: public-block",
		}, "\n")
		code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: log, code: 7}, args, nil)
		require.Equal(t, 1, code, stderr)
		requireRedacted(t, dir, stdout, stderr)
		for _, line := range []string{
			"{name: DB_PASSWORD, value: [redacted], mode: safe}",
			`{"name": "X_INTERNAL_ID", "mode": "safe", "value": "[redacted]"}`,
			"- name: DB_PASSWORD\n  value: [redacted]",
			"- name: DB_TOKEN\n  valueFrom: external-reference",
			"value: different-indent", "value: public-flow", "value: public-block",
		} {
			require.Contains(t, stdout, line)
		}
	})
}

func TestRedactionKeepsURLPasswordReferences(t *testing.T) {
	const reference = `postgres://${POSTGRES_USER}:${POSTGRES_PASSWORD}@db:5432/app`
	code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: reference + "\npostgres://app:CANARYURL@db:5432/app", code: 7}, nil, nil)
	require.Equal(t, 1, code, stderr)
	requireRedacted(t, dir, stdout, stderr)
	require.Contains(t, readFile(t, filepath.Join(dir, "report-full.md")), reference)
}

func TestRedactionExemptsOnlyExactURLPasswordReferences(t *testing.T) {
	for _, tt := range []struct {
		name, log, want string
	}{
		{"braced reference", "https://u:${POSTGRES_PASSWORD}@h", "https://u:${POSTGRES_PASSWORD}@h"},
		{"braced short reference", "https://u:${X}@h", "https://u:${X}@h"},
		{"uppercase unbraced reference", "https://u:$POSTGRES_PASSWORD@h", "https://u:$POSTGRES_PASSWORD@h"},
		{"dollar then literal", "https://u:$ecretCANARY@h", "https://u:[redacted]@h"},
		{"braced reference then literal", "https://u:${X}CANARYliteral@h", "https://u:[redacted]@h"},
		{"unbraced reference then literal", "https://u:$POSTGRES_PASSWORD-CANARY@h", "https://u:[redacted]@h"},
		{"empty braced reference", "https://u:${}CANARY@h", "https://u:[redacted]@h"},
		{"bare dollar", "https://u:$@host/x", "https://u:[redacted]@host/x"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			code, dir, stdout, stderr := runRedaction(t, flateResult{stderr: tt.log, code: 7}, nil, nil)
			require.Equal(t, 1, code, stderr)
			requireRedacted(t, dir, stdout, stderr)
			require.Contains(t, readFile(t, filepath.Join(dir, "report-full.md")), tt.want)
		})
	}
}
