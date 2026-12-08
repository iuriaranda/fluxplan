package cli_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestRolloutReference(t *testing.T) {
	const null = "null"
	const before = `{"spec":{"replicas":2,"template":{"metadata":{"labels":{"app":"api"}},"spec":{"containers":[{"name":"api","image":"api:1","readinessProbe":{}}]}}}}`
	const after = `{"spec":{"replicas":2,"template":{"metadata":{"labels":{"app":"api"}},"spec":{"containers":[{"name":"api","image":"api:2","readinessProbe":{}}]}}}}`
	for _, tc := range []struct{ name, status, old, new, want string }{
		{"template changed", "changed", before, after, "rolls"},
		{"replicas only", "changed", before, strings.Replace(before, `"replicas":2`, `"replicas":3`, 1), ""},
		{"unchanged", "changed", before, before, ""},
		{"checksum", "changed", before, strings.Replace(before, `"labels":`, `"annotations":{"checksum/config":"abc"},"labels":`, 1), "rolls"},
		{"bookkeeping", "changed", before, strings.Replace(before, `"labels":`, `"creationTimestamp":null,"managedFields":[{"manager":"controller"}],"labels":`, 1), ""},
		{"deleted", "removed", before, null, "deleted"},
		{"new", "added", null, before, "new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output, dir := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", tc.status, tc.old, tc.new)), flateResult{stdout: "[]"})
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			if tc.want == "" {
				require.Nil(t, output.Rollout)
				require.NotContains(t, comment, "### Rollout impact")
				return
			}
			require.Contains(t, comment, "### Rollout impact")
			require.NotNil(t, output.Rollout)
			require.Len(t, output.Rollout.Workloads, 1)
			require.Equal(t, tc.want, output.Rollout.Workloads[0].Action)
		})
	}
}

func rolloutRow(kind, name, status, old, next string) string {
	return `{"apiVersion":"apps/v1","kind":"` + kind + `","namespace":"apps","name":"` + name + `","status":"` + status + `","parent":{"kind":"Kustomization","namespace":"flux-system","name":"apps"},"old":` + old + `,"new":` + next + `}`
}

func rolloutDiff(rows string) string { return `{"changes":[` + rows + `]}` }

func TestRolloutStrategy(t *testing.T) {
	for _, tc := range []struct {
		name, kind, spec, action, strategy, surge, unavailable string
		replicas, partition                                    *int
		warnings                                               []string
	}{
		{name: "deployment_unavailable", kind: "Deployment", spec: `"replicas":4,"strategy":{"rollingUpdate":{"maxUnavailable":"100%"}},`, action: "rolls", strategy: "RollingUpdate", replicas: rolloutInt(4), surge: "25%", unavailable: "100%", warnings: []string{"downtime-unavailable"}},
		{name: "statefulset_single", kind: "StatefulSet", spec: `"replicas":1,`, action: "rolls", strategy: "RollingUpdate", replicas: rolloutInt(1), warnings: []string{"downtime-statefulset"}},
		{name: "statefulset_partition", kind: "StatefulSet", spec: `"replicas":2,"updateStrategy":{"rollingUpdate":{"partition":0}},`, action: "rolls", strategy: "RollingUpdate", replicas: rolloutInt(2), partition: rolloutInt(0)},
		{name: "daemonset_default", kind: "DaemonSet", action: "rolls", strategy: "RollingUpdate", surge: "0", unavailable: "1"},
		{name: "daemonset_on_delete", kind: "DaemonSet", spec: `"updateStrategy":{"type":"OnDelete"},`, action: "template-changed", strategy: "OnDelete"},
		{name: "deployment_default_strategy", kind: "Deployment", action: "rolls", strategy: "RollingUpdate", surge: "25%", unavailable: "25%"},
		{name: "deployment_default_three", kind: "Deployment", spec: `"replicas":3,`, action: "rolls", strategy: "RollingUpdate", replicas: rolloutInt(3), surge: "25%", unavailable: "25%"},
		{name: "deployment_25_percent", kind: "Deployment", spec: `"replicas":4,`, action: "rolls", strategy: "RollingUpdate", replicas: rolloutInt(4), surge: "25%", unavailable: "25%"},
		{name: "deployment_scaled_to_zero", kind: "Deployment", spec: `"replicas":0,"strategy":{"type":"Recreate"},`, action: "rolls", strategy: "Recreate", replicas: rolloutInt(0)},
		{name: "deployment_zero_fenceposts", kind: "Deployment", spec: `"replicas":1,"strategy":{"rollingUpdate":{"maxSurge":0,"maxUnavailable":"25%"}},`, action: "rolls", strategy: "RollingUpdate", replicas: rolloutInt(1), surge: "0", unavailable: "25%", warnings: []string{"downtime-unavailable"}},
		{name: "daemonset_explicit", kind: "DaemonSet", spec: `"updateStrategy":{"rollingUpdate":{"maxSurge":"25%","maxUnavailable":0}},`, action: "rolls", strategy: "RollingUpdate", surge: "25%", unavailable: "0"},
		{name: "statefulset_on_delete", kind: "StatefulSet", spec: `"replicas":1,"updateStrategy":{"type":"OnDelete"},`, action: "template-changed", strategy: "OnDelete", replicas: rolloutInt(1)},
		{name: "deployment_recreate", kind: "Deployment", spec: `"strategy":{"type":"Recreate"},`, action: "rolls", strategy: "Recreate", warnings: []string{"downtime-recreate"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := rolloutTemplates(tc.spec, `"containers":[{"name":"api","readinessProbe":{}}]`)
			got, dir := runRollout(t, rolloutDiff(rolloutRow(tc.kind, "api", "changed", old, next)), flateResult{stdout: "[]"})
			require.Len(t, got.Rollout.Workloads, 1)
			workload := got.Rollout.Workloads[0]
			require.Equal(t, tc.action, workload.Action)
			require.Equal(t, tc.strategy, workload.Strategy)
			require.Equal(t, tc.replicas, workload.Replicas)
			require.Equal(t, tc.surge, workload.MaxSurge)
			require.Equal(t, tc.unavailable, workload.MaxUnavailable)
			require.Equal(t, tc.partition, workload.Partition)
			require.Equal(t, tc.warnings, workload.codes())
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			switch tc.name {
			case "daemonset_default":
				require.Contains(t, comment, "rolls (RollingUpdate, maxSurge 0, maxUnavailable 1)")
			case "statefulset_partition":
				require.Contains(t, comment, "rolls (RollingUpdate, partition 0)")
			case "statefulset_on_delete", "daemonset_on_delete":
				require.Contains(t, comment, "template changed, OnDelete (pods update only when deleted)")
				require.Equal(t, 1, got.Rollout.Summary["templateChanged"])
				require.Zero(t, got.Rollout.Summary["rolls"])
			}
		})
	}
}

func rolloutInt(value int) *int { return &value }

func rolloutTemplates(spec, pod string) (string, string) {
	const prefix = `{"spec":{`
	const template = `"template":{"metadata":{"labels":{"app":"api"},"annotations":{"checksum/config":"VERSION"}},"spec":{`
	old := prefix + spec + template + pod + `}}}}`
	return strings.Replace(old, "VERSION", "before", 1), strings.Replace(old, "VERSION", "after", 1)
}

type rolloutOutput struct {
	Status, RolloutWarning string
	Rollout                *struct {
		Summary   map[string]int
		Workloads []rolloutTestWorkload
	}
}

func (w rolloutTestWorkload) codes() []string {
	var codes []string
	for _, warning := range w.Warnings {
		codes = append(codes, warning.Code)
	}
	return codes
}

type rolloutTestWorkload struct {
	Action, Kind, Namespace, Name, Owner, Strategy, MaxSurge, MaxUnavailable string
	Replicas, Partition                                                      *int
	Warnings                                                                 []struct{ Code, Message string }
}

func runRollout(t *testing.T, diff string, lookup flateResult, args ...string) (rolloutOutput, string) {
	t.Helper()
	repo := fixtureRepo(t)
	fake := fakeFlateWithBase(t, repo, flateResult{}, flateResult{stdout: diff}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"}, baseFlateResults{rollout: lookup})
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	require.Zero(t, cli.Run(append([]string{"--path", repo, "--base", "main", "--flate", fake.path, "--output-dir", dir, "-o", "json"}, args...), nil, &stdout, &stderr), stderr.String())
	require.Empty(t, stderr.String())
	changes := readFile(t, filepath.Join(dir, "changes.json"))
	require.Equal(t, changes, stdout.String())
	var got rolloutOutput
	require.NoError(t, json.Unmarshal([]byte(changes), &got))
	return got, dir
}

func TestRolloutLookupFailure(t *testing.T) {
	old, next := rolloutTemplates(`"strategy":{"type":"Recreate"},`, `"containers":[{"name":"api"}]`)
	got, dir := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[]", stderr: "private-renderer-diagnostics", code: 17})
	require.Equal(t, "partial", got.Status)
	require.Equal(t, "Rollout checks could not read PersistentVolumeClaims and Flux owners: flate exited with status 17.", got.RolloutWarning)
	require.Equal(t, []string{"downtime-recreate"}, got.Rollout.Workloads[0].codes())
	for _, file := range []string{"comment.md", "report-full.md", "changes.json"} {
		output := readFile(t, filepath.Join(dir, file))
		require.Contains(t, output, got.RolloutWarning)
		require.NotContains(t, output, "private-renderer-diagnostics")
	}
}

func TestRolloutSurge(t *testing.T) {
	const volume = `"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"data"}}],`
	const rwo = `[{"kind":"PersistentVolumeClaim","metadata":{"name":"data","namespace":"apps"},"spec":{"accessModes":["ReadWriteOnce"]}}]`
	const hostPort = `"initContainers":[{"name":"init","ports":[{"containerPort":8080,"hostPort":80}]}],`
	const affinity = `"affinity":{"podAntiAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"topologyKey":"kubernetes.io/hostname","labelSelector":SELECTOR}]}},`

	for _, tc := range []struct {
		name, kind, strategy, extraPod, lookup string
		warnings                               []string
	}{
		{name: "pvc_rwo", extraPod: volume, lookup: rwo, warnings: []string{"surge-pvc"}},
		{name: "anti_affinity_labels", extraPod: strings.Replace(affinity, "SELECTOR", `{"matchLabels":{"app":"api"}}`, 1), warnings: []string{"surge-antiaffinity"}},
		{name: "pvc_rwop", extraPod: volume, lookup: strings.Replace(rwo, "ReadWriteOnce", "ReadWriteOncePod", 1), warnings: []string{"surge-pvc"}},
		{name: "pvc_rwx", extraPod: volume, lookup: strings.Replace(rwo, "ReadWriteOnce", "ReadWriteMany", 1)},
		{name: "pvc_missing", extraPod: volume},
		{name: "pvc_other_namespace", extraPod: volume, lookup: strings.Replace(rwo, `"apps"`, `"other"`, 1)},
		{name: "anti_affinity_expressions", extraPod: strings.Replace(affinity, "SELECTOR", `{"matchExpressions":[{"key":"app","operator":"Exists"},{"key":"app","operator":"In","values":["api"]}]}`, 1), warnings: []string{"surge-antiaffinity"}},
		{name: "anti_affinity_empty_selector", extraPod: strings.Replace(affinity, "SELECTOR", `{}`, 1), warnings: []string{"surge-antiaffinity"}},
		{name: "anti_affinity_other_pods", extraPod: strings.Replace(affinity, "SELECTOR", `{"matchLabels":{"app":"web"}}`, 1)},
		{name: "anti_affinity_no_selector", extraPod: strings.Replace(affinity, "SELECTOR", `null`, 1)},
		{name: "no_max_surge", strategy: `"replicas":2,"strategy":{"rollingUpdate":{"maxSurge":0}},`, extraPod: volume + hostPort, lookup: rwo},
		{name: "downtime_instead_of_surge", strategy: `"replicas":1,"strategy":{"rollingUpdate":{"maxUnavailable":"100%"}},`, extraPod: volume + hostPort, lookup: rwo, warnings: []string{"downtime-unavailable"}},
		{name: "recreate", strategy: `"strategy":{"type":"Recreate"},`, extraPod: volume + hostPort, lookup: rwo, warnings: []string{"downtime-recreate"}},
		{name: "statefulset", kind: "StatefulSet", strategy: `"replicas":2,"volumeClaimTemplates":[{"metadata":{"name":"data"},"spec":{"accessModes":["ReadWriteOnce"]}}],`, extraPod: volume + hostPort, lookup: rwo},
		{name: "daemonset_default", kind: "DaemonSet", extraPod: volume + hostPort, lookup: rwo},
		{name: "daemonset_surge", kind: "DaemonSet", strategy: `"updateStrategy":{"rollingUpdate":{"maxSurge":"10%","maxUnavailable":0}},`, extraPod: hostPort, warnings: []string{"surge-hostport"}},
		{name: "scaled_to_zero", strategy: `"replicas":0,`, extraPod: volume + hostPort, lookup: rwo},
		{name: "host_port", extraPod: `"initContainers":[{"name":"init","ports":[{"containerPort":8080,"hostPort":80}]}],`, warnings: []string{"surge-hostport"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind := tc.kind
			if kind == "" {
				kind = "Deployment"
			}
			old, next := rolloutTemplates(tc.strategy, tc.extraPod+`"containers":[{"name":"api","readinessProbe":{}},{"name":"sidecar","readinessProbe":{}}]`)
			lookup := tc.lookup
			if lookup == "" {
				lookup = "[]"
			}
			got, _ := runRollout(t, rolloutDiff(rolloutRow(kind, "api", "changed", old, next)), flateResult{stdout: lookup})
			workload := got.Rollout.Workloads[0]
			require.Equal(t, tc.warnings, workload.codes())
			switch tc.name {
			case "host_port":
				require.Equal(t, "A surge pod may not start: container port 8080 uses a hostPort.", workload.Warnings[0].Message)
			case "pvc_rwop":
				require.Equal(t, "A surge pod may not start: it needs the ReadWriteOncePod volume `data`, which the old pod still holds.", workload.Warnings[0].Message)
			}
		})
	}
}

func TestRolloutReadiness(t *testing.T) {
	const pod = `"containers":[{"name":"api"},{"name":"proxy","readinessProbe":{}},{"name":"sidecar"}]`
	for _, tc := range []struct {
		name, strategy string
		want           []string
	}{
		{"surge", "", []string{"No readiness probe on containers `api`, `sidecar`: the old pod can stop before the new one serves traffic."}},
		{"no_surge", `"replicas":2,"strategy":{"rollingUpdate":{"maxSurge":0}},`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := rolloutTemplates(tc.strategy, pod)
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[]"})
			var messages []string
			for _, w := range got.Rollout.Workloads[0].Warnings {
				require.Equal(t, "no-readiness", w.Code)
				messages = append(messages, w.Message)
			}
			require.Equal(t, tc.want, messages)
		})
	}
}

func TestRolloutHeldBack(t *testing.T) {
	const suspended = `{"kind":"Kustomization","metadata":{"namespace":"flux-system","name":"apps"},"spec":{"suspend":true}}`
	const linked = `{"kind":"Kustomization","metadata":{"namespace":"flux-system","name":"apps","labels":{"helm.toolkit.fluxcd.io/name":"chart","helm.toolkit.fluxcd.io/namespace":"apps"}}}`
	const helm = `{"kind":"HelmRelease","metadata":{"namespace":"apps","name":"chart"},"spec":{"suspend":true}}`
	for _, tc := range []struct{ name, status, lookup, metadata, warning string }{
		{"chain", "changed", linked + "," + helm, "", "held-back-suspended"},
		{"disabled_label", "added", "", `"metadata":{"labels":{"kustomize.toolkit.fluxcd.io/reconcile":"disabled"}},`, "held-back-disabled"},
		{"direct", "changed", suspended, "", "held-back-suspended"},
		{"direct_helm", "changed", helm, "", "held-back-suspended"},
		{"disabled_annotation", "changed", "", `"metadata":{"annotations":{"kustomize.toolkit.fluxcd.io/reconcile":"disabled"}},`, "held-back-disabled"},
		{"deleted", "removed", suspended, "", "held-back-suspended"},
		{"cycle", "changed", linked + "," + strings.Replace(helm, `"name":"chart"},"spec":{"suspend":true}`, `"name":"chart","labels":{"kustomize.toolkit.fluxcd.io/name":"apps","kustomize.toolkit.fluxcd.io/namespace":"flux-system"}}`, 1), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
			if tc.metadata != "" {
				next = "{" + tc.metadata + next[1:]
			}
			row := rolloutRow("Deployment", "api", tc.status, old, next)
			if tc.name == "direct_helm" {
				row = strings.Replace(row, `"kind":"Kustomization","namespace":"flux-system","name":"apps"`, `"kind":"HelmRelease","namespace":"apps","name":"chart"`, 1)
			}
			got, _ := runRollout(t, rolloutDiff(row), flateResult{stdout: "[" + tc.lookup + "]"})
			var codes []string
			if tc.warning != "" {
				codes = []string{tc.warning}
			}
			require.Equal(t, codes, got.Rollout.Workloads[0].codes())
		})
	}
}

func TestRolloutCommentBudget(t *testing.T) {
	got, dir := runRollout(t, manyRollouts(60), flateResult{stdout: "[]"}, "--max-comment-bytes", "128")
	require.Equal(t, 60, got.Rollout.Summary["rolls"])
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	require.Contains(t, comment, "### Rollout impact\n\n60 will roll")
	require.Contains(t, comment, "The Details section was omitted to keep the comment short.")
	require.Greater(t, len(comment), 128, "the table alone is over the budget")
	require.Contains(t, comment, "All 60 workloads are in the full report.")
	require.Zero(t, strings.Count(comment, "- 🔄 Deployment"), "when the counts do not fit, no entries are listed")
	require.Equal(t, 60, strings.Count(full, "- 🔄 Deployment"))
	require.Contains(t, full, "- 🔄 Deployment `apps/api-000` rolls (RollingUpdate, maxSurge 25%, maxUnavailable 25%)")
	require.NotContains(t, comment, "### Details")
}

func manyRollouts(count int) string {
	old, next := rolloutTemplates(`"replicas":1,`, `"containers":[{"name":"api","image":"example:before","readinessProbe":{}}]`)
	next = strings.Replace(next, "example:before", "example:after", 1)
	rows := make([]string, 0, count)
	for i := count - 1; i >= 0; i-- {
		rows = append(rows, rolloutRow("Deployment", fmt.Sprintf("api-%03d", i), "changed", old, next))
	}
	return rolloutDiff(strings.Join(rows, ","))
}

func TestRolloutFullCap(t *testing.T) {
	got, dir := runRollout(t, manyRollouts(205), flateResult{stdout: "[]"})
	require.Equal(t, 205, got.Rollout.Summary["rolls"])
	require.Equal(t, 200, len(got.Rollout.Workloads))
	require.Equal(t, "api-000", got.Rollout.Workloads[0].Name)
	require.Equal(t, "api-199", got.Rollout.Workloads[199].Name)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	require.Contains(t, comment, "and 180 more in the full report")
	require.Equal(t, 200, strings.Count(full, "- 🔄 Deployment"))
	for _, output := range []string{comment, full} {
		require.Contains(t, output, "5 workloads omitted by the 200-workload report limit.")
	}
}

func TestRolloutLookupsAndSupply(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  CLUSTER_HOST: ignored\n")
	blocked := flateResult{stderr: blockedClusterConfig, code: 1}
	old, next := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
	for _, tc := range []struct {
		name, diff string
		flags      []string
		calls      int
	}{
		{"workload", rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), []string{"--base", "main"}, 1},
		{"replicas only", rolloutDiff(rolloutRow("Deployment", "api", "changed", old, strings.Replace(old, `"spec":{`, `"spec":{"replicas":3,`, 1))), []string{"--base", "main"}, 0},
		{"deleted only", rolloutDiff(rolloutRow("Deployment", "api", "removed", old, "null")), []string{"--base", "main"}, 1},
		{"new", rolloutDiff(rolloutRow("Deployment", "api", "added", "null", next)), []string{"--base", "main"}, 1},
		{"on delete", rolloutDiff(rolloutRow("DaemonSet", "api", "changed", strings.Replace(old, `"spec":{`, `"spec":{"updateStrategy":{"type":"OnDelete"},`, 1), strings.Replace(next, `"spec":{`, `"spec":{"updateStrategy":{"type":"OnDelete"},`, 1))), []string{"--base", "main"}, 1},
		{"without workload", rolloutDiff(strings.Replace(rolloutRow("Deployment", "api", "changed", old, next), `"apps/v1"`, `"other/v1"`, 1)), []string{"--base", "main"}, 0},
		{"without base", rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakeFlateWithBase(t, repo, blocked, flateResult{stdout: tc.diff}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"}, baseFlateResults{rollout: flateResult{stdout: "[]"}}, flateResult{})
			code, outputs := runPlaceholder(t, repo, fake, tc.flags...)
			require.Zero(t, code, outputs[0])
			argv := readFile(t, fake.argv)
			lookup := "build\n-p\n" + repo + "\n--only-kinds=PersistentVolumeClaim,Kustomization,HelmRelease\n-o\njson\n--no-progress\n"
			require.Equal(t, tc.calls, strings.Count(argv, lookup))
			if tc.calls > 0 {
				_, supplies, found := strings.Cut(argv, "--supply\n")
				require.True(t, found)
				supply, _, _ := strings.Cut(supplies, "\n")
				require.Contains(t, argv, lookup+"--supply\n"+supply+"\n")
			} else {
				require.NotContains(t, argv, "--only-kinds=PersistentVolumeClaim")
			}
		})
	}
}

func TestRolloutReferencedObjectsAreQuiet(t *testing.T) {
	const deployment = `{"spec":{"template":{"spec":{"containers":[{"name":"api","envFrom":[{"configMapRef":{"name":"settings"}},{"secretRef":{"name":"credentials"}}]}]}}}}`
	const config = `{"apiVersion":"v1","kind":"ConfigMap","namespace":"apps","name":"settings","status":"changed","old":{"data":{"key":"before"}},"new":{"data":{"key":"after"}}}`
	const secret = `{"apiVersion":"v1","kind":"Secret","namespace":"apps","name":"credentials","status":"changed","old":{"data":{"key":"before"}},"new":{"data":{"key":"after"}}}`
	got, dir := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", deployment, deployment)+","+config+","+secret), flateResult{stdout: "[]"})
	require.Nil(t, got.Rollout)
	require.NotContains(t, readFile(t, filepath.Join(dir, "comment.md")), "### Rollout impact")
}

func TestRolloutPublicReports(t *testing.T) {
	const pod = `"containers":[{"name":"api","image":"rollout-image-canary","env":[{"name":"CANARY","value":"rollout-env-canary"}]}]`
	old, next := rolloutTemplates(`"replicas":1,`, pod)
	_, dir := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[]"})
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	changes := readFile(t, filepath.Join(dir, "changes.json"))
	require.Equal(t, comment, full)
	require.Contains(t, comment, "### Rollout impact\n\n1 will roll · 1 warning\n\n")
	require.Contains(t, comment, "Rollout warnings do not fail the run.")
	require.Less(t, strings.Index(comment, "### Rollout impact"), strings.Index(comment, "### Live checks"))
	require.JSONEq(t, `{"status":"ok","base":"main","changes":[],"suppressed":[],"rollout":{"summary":{"rolls":1,"new":0,"deleted":0,"templateChanged":0,"warnings":1},"workloads":[{"action":"rolls","kind":"Deployment","namespace":"apps","name":"api","owner":"Kustomization flux-system/apps","strategy":"RollingUpdate","replicas":1,"maxSurge":"25%","maxUnavailable":"25%","warnings":[{"code":"no-readiness","message":"No readiness probe on container \u0060api\u0060: the old pod can stop before the new one serves traffic."}]}]},"validation":{"checked":0,"invalid":0,"skipped":0},"live":{"status":"offline","reason":"no kubeconfig configured"}}`, changes)
	for _, output := range []string{comment, full, changes} {
		require.NotContains(t, output, "rollout-env-canary")
		require.NotContains(t, output, "rollout-image-canary")
		require.NotContains(t, output, "checksum/config")
	}
}

func TestRolloutCommentListsWarningsFirst(t *testing.T) {
	old, next := rolloutTemplates(`"replicas":1,`, `"containers":[{"name":"api","image":"example:before","readinessProbe":{}}]`)
	next = strings.Replace(next, "example:before", "example:after", 1)
	recreateOld, recreateNext := rolloutTemplates(`"replicas":1,"strategy":{"type":"Recreate"},`, `"containers":[{"name":"api","image":"example:before","readinessProbe":{}}]`)
	recreateNext = strings.Replace(recreateNext, "example:before", "example:after", 1)
	rows := []string{rolloutRow("Deployment", "zz-recreate", "changed", recreateOld, recreateNext)}
	for i := range 30 {
		rows = append(rows, rolloutRow("Deployment", fmt.Sprintf("api-%03d", i), "changed", old, next))
	}
	got, dir := runRollout(t, rolloutDiff(strings.Join(rows, ",")), flateResult{stdout: "[]"})
	require.Equal(t, 1, got.Rollout.Summary["warnings"])
	require.Equal(t, "zz-recreate", got.Rollout.Workloads[0].Name)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "`apps/zz-recreate` rolls (Recreate)\n  - ⚠️ Downtime expected")
	require.Equal(t, 20, strings.Count(comment, "- 🔄 Deployment"))
}

func TestRolloutRedactsCredentialLookingNames(t *testing.T) {
	old, next := rolloutTemplates("", `"containers":[{"name":"token=CANARYTC","image":"example:before"}]`)
	next = strings.Replace(next, "example:before", "example:after", 1)
	_, dir := runRollout(t, rolloutDiff(rolloutRow("Deployment", "password=CANARYPW", "changed", old, next)), flateResult{stdout: "[]"})
	for _, file := range []string{"comment.md", "report-full.md", "changes.json"} {
		output := readFile(t, filepath.Join(dir, file))
		require.NotContains(t, output, "CANARY", file)
	}
	require.Contains(t, readFile(t, filepath.Join(dir, "changes.json")), `"code":"no-readiness"`)
}
