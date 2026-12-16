package cli_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRolloutWarningBudget(t *testing.T) {
	for _, tc := range []struct {
		name, suffix string
		budget       int
		args         []string
	}{
		{name: "25 deployments with 60 containers", budget: 60000},
		{name: "long names", suffix: strings.Repeat("x", 240), budget: 2400, args: []string{"--max-comment-bytes", "2400"}},
		{name: "all omitted", suffix: strings.Repeat("x", 240), budget: 650, args: []string{"--max-comment-bytes", "650"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var containers, rows []string
			for i := range 60 {
				containers = append(containers, fmt.Sprintf(`{"name":"container-%02d-%s"}`, i, strings.Repeat("x", 48)))
			}
			old, next := rolloutTemplates("", `"containers":[`+strings.Join(containers, ",")+`]`)
			for i := range 25 {
				rows = append(rows, rolloutRow("Deployment", fmt.Sprintf("api-%02d%s", i, tc.suffix), "changed", old, next))
			}
			got, dir := runRollout(t, rolloutDiff(strings.Join(rows, ",")), flateResult{stdout: "[]"}, tc.args...)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			full := readFile(t, filepath.Join(dir, "report-full.md"))
			require.LessOrEqual(t, len(comment), tc.budget, "posted comment bytes")
			require.Equal(t, 25, got.Rollout.Summary["warnings"])
			require.Contains(t, comment, "25 will roll · 25 warnings")
			require.Equal(t, 25, strings.Count(full, "No readiness probe on containers"))
			require.Contains(t, full, fmt.Sprintf("No readiness probe on containers `container-00-%[1]s`, `container-01-%[1]s`, `container-02-%[1]s` and 57 more: the old pod can stop before the new one serves traffic.", strings.Repeat("x", 48)))
			for i, workload := range got.Rollout.Workloads {
				require.Equal(t, []string{"no-readiness"}, workload.codes())
				require.Equal(t, 1, strings.Count(full, fmt.Sprintf("`apps/api-%02d%s`", i, tc.suffix)))
			}
			shown := strings.Count(comment, "- 🔄 Deployment")
			switch tc.name {
			case "25 deployments with 60 containers":
				require.Equal(t, 20, shown)
			case "long names":
				require.Positive(t, shown)
				require.Less(t, shown, 20)
				require.Contains(t, comment, "`apps/api-00"+tc.suffix+"`")
			case "all omitted":
				require.Zero(t, shown)
				require.Contains(t, comment, "All 25 workloads are in the full report.")
				return
			}
			require.Contains(t, comment, fmt.Sprintf("and %d more in the full report", 25-shown))
		})
	}
}

func TestRolloutCollapsesSurgeWarnings(t *testing.T) {
	const pod = `"containers":[{"name":"api","readinessProbe":{},"ports":[{"hostPort":81,"containerPort":8081},{"hostPort":82},{"hostPort":83},{"hostPort":84},{"hostPort":85},{"hostPort":86}]}],
"volumes":[{"persistentVolumeClaim":{"claimName":"a"}},{"persistentVolumeClaim":{"claimName":"a"}},{"persistentVolumeClaim":{"claimName":"b"}},{"persistentVolumeClaim":{"claimName":"c"}},{"persistentVolumeClaim":{"claimName":"d"}}]`
	for _, otherMode := range []string{"ReadWriteOnce", "ReadWriteOncePod"} {
		t.Run(otherMode, func(t *testing.T) {
			var claims []string
			for _, name := range []string{"a", "b", "c", "d"} {
				mode := "ReadWriteOnce"
				if name == "d" {
					mode = otherMode
				}
				claims = append(claims, fmt.Sprintf(`{"kind":"PersistentVolumeClaim","metadata":{"namespace":"apps","name":%q},"spec":{"accessModes":[%q]}}`, name, mode))
			}
			old, next := rolloutTemplates("", pod)
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[" + strings.Join(claims, ",") + "]"})
			workload := got.Rollout.Workloads[0]
			require.Equal(t, []string{"surge-pvc", "surge-hostport"}, workload.codes())
			volumes := "ReadWriteOnce volumes"
			if otherMode == "ReadWriteOncePod" {
				volumes = "exclusive volumes"
			}
			require.Contains(t, workload.Warnings[0].Message, "the "+volumes+" `a`, `b`, `c` and 1 more")
			require.Contains(t, workload.Warnings[1].Message, "8081, 82, 83, 84, 85 and 1 more")
		})
	}
}

func TestRolloutLookupRestrictEgress(t *testing.T) {
	old, next := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
	for _, restricted := range []bool{false, true} {
		t.Run(fmt.Sprint(restricted), func(t *testing.T) {
			repo := fixtureRepo(t)
			diff := rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next))
			fake := fakeFlateWithBase(t, repo, flateResult{}, flateResult{stdout: diff}, flateResult{stdout: "[]"}, flateResult{stdout: "[]"}, baseFlateResults{rollout: flateResult{stdout: "[]"}})
			args := []string{"--base", "main"}
			if restricted {
				args = append(args, "--restrict-egress")
			}
			code, output := runPlaceholder(t, repo, fake, args...)
			require.Zero(t, code, output[0])
			argv := readFile(t, fake.argv)
			lookup := "build\n-p\n" + repo + "\n--only-kinds=PersistentVolumeClaim,Kustomization,HelmRelease,PodDisruptionBudget\n-o\njson\n--no-progress\n"
			_, tail, found := strings.Cut(argv, lookup)
			require.True(t, found)
			require.Equal(t, restricted, strings.HasPrefix(tail, "--restrict-egress\n"))
		})
	}
}

func TestRolloutOwnerFromWorkloadLabels(t *testing.T) {
	for _, tc := range []struct{ kind, prefix string }{
		{"Kustomization", "kustomize.toolkit.fluxcd.io"},
		{"HelmRelease", "helm.toolkit.fluxcd.io"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			old, next := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
			next = fmt.Sprintf(`{"metadata":{"labels":{"%s/name":"suspended","%s/namespace":"owners"}},%s`, tc.prefix, tc.prefix, next[1:])
			lookup := fmt.Sprintf(`[{"kind":"Kustomization","metadata":{"name":"apps","namespace":"flux-system"}},{"kind":%q,"metadata":{"name":"suspended","namespace":"owners"},"spec":{"suspend":true}}]`, tc.kind)
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: lookup})
			workload := got.Rollout.Workloads[0]
			require.Equal(t, "Kustomization flux-system/apps", workload.Owner)
			require.Equal(t, []string{"held-back-suspended"}, workload.codes())
			require.Contains(t, workload.Warnings[0].Message, tc.kind+" `owners/suspended` is suspended")
		})
	}
}

func TestRolloutPostedSummaryWhenFullReportExceedsBudget(t *testing.T) {
	diff := manyRollouts(60)
	// 9,000 bytes holds the table and a partial entry list but not the details.
	_, baseline := runRollout(t, diff, flateResult{stdout: "[]"}, "--max-comment-bytes", "9000")
	summary, _, _ := strings.Cut(readFile(t, filepath.Join(baseline, "comment.md")), "\n_The Details section")
	full := readFile(t, filepath.Join(baseline, "report-full.md"))
	_, dir := runRollout(t, diff, flateResult{stdout: "[]"}, "--max-comment-bytes", fmt.Sprint(len(summary)))
	require.Greater(t, len(full), len(summary))
	require.Equal(t, summary, readFile(t, filepath.Join(dir, "comment.md")))
	require.Contains(t, summary, "### Rollout impact\n\n60 will roll")
	require.Contains(t, summary, "more in the full report")
	require.NotContains(t, summary, "### Details")
	require.Equal(t, full, readFile(t, filepath.Join(dir, "report-full.md")))
}

func TestRolloutSummaryFitsWithoutDiffDetails(t *testing.T) {
	// The full report with all 60 entries overflows, and the 20-entry
	// comment fits only after trimming the rollout list.
	old, next := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
	var rows []string
	for i := range 60 {
		rows = append(rows, rolloutRow("Deployment", fmt.Sprintf("api-%02d", i), "changed", old, next))
	}
	_, dir := runRollout(t, rolloutDiff(strings.Join(rows, ",")), flateResult{stdout: "[]"}, "--max-comment-bytes", "1000")
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.LessOrEqual(t, len(comment), 1000)
	require.Contains(t, comment, "### Rollout impact\n\n60 will roll")
	require.Contains(t, comment, "more in the full report")
	require.NotContains(t, comment, "summary exceeds")
}

func TestRolloutPostedReportFitsExactly(t *testing.T) {
	diff := manyRollouts(60)
	_, baseline := runRollout(t, diff, flateResult{stdout: "[]"})
	comment := readFile(t, filepath.Join(baseline, "comment.md"))
	full := readFile(t, filepath.Join(baseline, "report-full.md"))
	require.Greater(t, len(full), len(comment))
	require.Contains(t, comment, "### Rollout impact\n\n60 will roll")
	require.Contains(t, comment, "### Details")
	_, exact := runRollout(t, diff, flateResult{stdout: "[]"}, "--max-comment-bytes", fmt.Sprint(len(comment)))
	require.Equal(t, comment, readFile(t, filepath.Join(exact, "comment.md")))
}

func TestRolloutAntiAffinityTopologyAndNamespaces(t *testing.T) {
	for _, tc := range []struct{ name, key, namespaceFields, message string }{
		{"hostname", "kubernetes.io/hostname", "", "keeps it off the old pod's node, so it needs another eligible node."},
		{"zone", "topology.kubernetes.io/zone", "", "with topology key `topology.kubernetes.io/zone` keeps it out of the old pod's topology domain, so it needs another eligible domain."},
		{"matching namespace", "kubernetes.io/hostname", `,"namespaces":["other","apps"]`, "needs another eligible node."},
		{"other namespace", "kubernetes.io/hostname", `,"namespaces":["other"]`, ""},
		{"empty namespace list", "kubernetes.io/hostname", `,"namespaces":[]`, "needs another eligible node."},
		{"all namespaces", "kubernetes.io/hostname", `,"namespaceSelector":{}`, "needs another eligible node."},
		{"other namespace plus all namespaces", "kubernetes.io/hostname", `,"namespaces":["other"],"namespaceSelector":{}`, "needs another eligible node."},
		{"matching namespace plus all namespaces", "kubernetes.io/hostname", `,"namespaces":["apps"],"namespaceSelector":{}`, "needs another eligible node."},
		{"other namespace plus unknown selector", "kubernetes.io/hostname", `,"namespaces":["other"],"namespaceSelector":{"matchLabels":{"team":"apps"}}`, ""},
		{"selector that is not a mapping", "kubernetes.io/hostname", `,"namespaceSelector":"all"`, ""},
		{"unknown namespaces", "kubernetes.io/hostname", `,"namespaceSelector":{"matchLabels":{"team":"apps"}}`, ""},
		{"unknown selector with matching namespace", "kubernetes.io/hostname", `,"namespaces":["apps"],"namespaceSelector":{"matchLabels":{"team":"apps"}}`, "needs another eligible node."},
		{"unknown selector with matching namespace among others", "kubernetes.io/hostname", `,"namespaces":["other","apps"],"namespaceSelector":{"matchExpressions":[{"key":"team","operator":"Exists"}]}`, "needs another eligible node."},
		{"unknown selector with other namespace and an expression", "kubernetes.io/hostname", `,"namespaces":["other"],"namespaceSelector":{"matchExpressions":[{"key":"team","operator":"Exists"}]}`, ""},
		{"empty matchLabels", "kubernetes.io/hostname", `,"namespaceSelector":{"matchLabels":{}}`, "needs another eligible node."},
		{"empty matchExpressions", "kubernetes.io/hostname", `,"namespaceSelector":{"matchExpressions":[]}`, "needs another eligible node."},
		{"both empty", "kubernetes.io/hostname", `,"namespaceSelector":{"matchLabels":{},"matchExpressions":[]}`, "needs another eligible node."},
		{"other namespace plus empty matchLabels", "kubernetes.io/hostname", `,"namespaces":["other"],"namespaceSelector":{"matchLabels":{}}`, "needs another eligible node."},
		{"other namespace plus empty matchExpressions", "kubernetes.io/hostname", `,"namespaces":["other"],"namespaceSelector":{"matchExpressions":[]}`, "needs another eligible node."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := fmt.Sprintf(`"containers":[{"name":"api","readinessProbe":{}}],"affinity":{"podAntiAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"labelSelector":{"matchLabels":{"app":"api"}},"topologyKey":%q%s}]}}`, tc.key, tc.namespaceFields)
			old, next := rolloutTemplates("", pod)
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[]"})
			workload := got.Rollout.Workloads[0]
			if tc.message == "" {
				require.Empty(t, workload.Warnings)
				return
			}
			require.Equal(t, []string{"surge-antiaffinity"}, workload.codes())
			require.Contains(t, workload.Warnings[0].Message, tc.message)
		})
	}
}

func TestDaemonSetSurgePVCUsesSameNode(t *testing.T) {
	const spec = `"updateStrategy":{"rollingUpdate":{"maxSurge":1,"maxUnavailable":0}},`
	const pod = `"containers":[{"name":"api","ports":[{"hostPort":80}]}],"volumes":[{"persistentVolumeClaim":{"claimName":"data"}}]`
	for _, tc := range []struct {
		mode string
		want []string
	}{
		{"ReadWriteOnce", []string{"surge-hostport", "no-readiness"}},
		{"ReadWriteOncePod", []string{"surge-pvc", "surge-hostport", "no-readiness"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			old, next := rolloutTemplates(spec, pod)
			lookup := fmt.Sprintf(`[{"kind":"PersistentVolumeClaim","metadata":{"name":"data","namespace":"apps"},"spec":{"accessModes":[%q]}}]`, tc.mode)
			got, _ := runRollout(t, rolloutDiff(rolloutRow("DaemonSet", "api", "changed", old, next)), flateResult{stdout: lookup})
			require.Equal(t, tc.want, got.Rollout.Workloads[0].codes())
		})
	}
}

func TestStatefulSetPartitionHoldsEntireRollout(t *testing.T) {
	for _, tc := range []struct {
		replicas, partition int
		wantRoll            bool
	}{
		{1, 1, false},
		{2, 3, false},
		{2, 1, true},
		{1, 0, true},
	} {
		t.Run(fmt.Sprintf("%d replicas partition %d", tc.replicas, tc.partition), func(t *testing.T) {
			spec := fmt.Sprintf(`"replicas":%d,"updateStrategy":{"rollingUpdate":{"partition":%d}},`, tc.replicas, tc.partition)
			old, next := rolloutTemplates(spec, `"containers":[{"name":"api"}]`)
			got, dir := runRollout(t, rolloutDiff(rolloutRow("StatefulSet", "db", "changed", old, next)), flateResult{stdout: "[]"})
			workload := got.Rollout.Workloads[0]
			require.Equal(t, rolloutInt(tc.partition), workload.Partition)
			require.Equal(t, "RollingUpdate", workload.Strategy)
			if tc.wantRoll {
				require.Equal(t, "rolls", workload.Action)
				require.Equal(t, 1, got.Rollout.Summary["rolls"])
				if tc.replicas == 1 {
					require.Equal(t, []string{"downtime-statefulset"}, workload.codes())
				}
				return
			}
			require.Equal(t, "template-changed", workload.Action)
			require.Zero(t, got.Rollout.Summary["rolls"])
			require.Equal(t, 1, got.Rollout.Summary["templateChanged"])
			require.Empty(t, workload.Warnings)
			unit := "pods"
			if tc.replicas == 1 {
				unit = "pod"
			}
			require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), fmt.Sprintf("template changed, partition %d keeps all %d %s on the old template", tc.partition, tc.replicas, unit))
		})
	}
}

func TestRolloutReplicasUnknownOffline(t *testing.T) {
	const pod = `"containers":[{"name":"api","ports":[{"hostPort":80}]}]`
	for _, tc := range []struct {
		name, kind, spec, limits string
		codes                    []string
	}{
		{"integer maxUnavailable", "Deployment", `"strategy":{"rollingUpdate":{"maxUnavailable":1}},`, "maxSurge 25%, maxUnavailable 1", []string{"surge-hostport", "no-readiness"}},
		{"percentages", "Deployment", `"strategy":{"rollingUpdate":{"maxSurge":"10%","maxUnavailable":"100%"}},`, "maxSurge 10%, maxUnavailable 100%", []string{"surge-hostport", "no-readiness"}},
		{"integer surge", "Deployment", `"strategy":{"rollingUpdate":{"maxSurge":1,"maxUnavailable":1}},`, "maxSurge 1, maxUnavailable 1", []string{"surge-hostport", "no-readiness"}},
		{"no surge", "Deployment", `"strategy":{"rollingUpdate":{"maxSurge":0,"maxUnavailable":1}},`, "maxSurge 0, maxUnavailable 1", nil},
		{"recreate", "Deployment", `"strategy":{"type":"Recreate"},`, "Recreate", []string{"downtime-recreate"}},
		{"partition", "StatefulSet", `"updateStrategy":{"rollingUpdate":{"partition":1}},`, "partition 1", nil},
		{"statefulset", "StatefulSet", "", "RollingUpdate", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := rolloutTemplates(tc.spec, pod)
			got, dir := runRollout(t, rolloutDiff(rolloutRow(tc.kind, "api", "changed", old, next)), flateResult{stdout: "[]"})
			workload := got.Rollout.Workloads[0]
			require.Equal(t, "rolls", workload.Action)
			require.Nil(t, workload.Replicas)
			require.Equal(t, tc.codes, workload.codes())
			require.NotContains(t, readFile(t, filepath.Join(dir, "changes.json")), `"replicas":`)
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Contains(t, comment, tc.limits)
			require.Contains(t, comment, "replicas unknown offline")
		})
	}
}

func TestRolloutFollowsSuppressedEntries(t *testing.T) {
	old, next := rolloutTemplates("", `"containers":[{"name":"api","image":"example:before","readinessProbe":{}}]`)
	next = strings.Replace(next, "example:before", "example:after", 1)
	diff := `{"suppressed":[{"parent":{"kind":"HelmRelease","name":"held","namespace":"apps"},"side":"new","count":2,"reason":"suspended on current"}],"changes":[` +
		rolloutRow("Deployment", "api", "changed", old, next) + ` ]}`
	_, dir := runRollout(t, diff, flateResult{stdout: "[]"})
	for _, file := range []string{"comment.md", "report-full.md"} {
		report := readFile(t, filepath.Join(dir, file))
		table := strings.Index(report, "| 🟡 changed | Deployment")
		withheld := strings.Index(report, "2 entries withheld for HelmRelease apps/held")
		rollout := strings.Index(report, "### Rollout impact")
		require.NotEqual(t, -1, table)
		require.NotEqual(t, -1, withheld)
		require.NotEqual(t, -1, rollout)
		require.Less(t, table, withheld)
		require.Less(t, withheld, rollout)
	}
}

func TestOnDeleteStatefulSetReplicasUnknownOffline(t *testing.T) {
	old, next := rolloutTemplates(`"updateStrategy":{"type":"OnDelete"},`, `"containers":[{"name":"api"}]`)
	got, dir := runRollout(t, rolloutDiff(rolloutRow("StatefulSet", "db", "changed", old, next)), flateResult{stdout: "[]"})
	workload := got.Rollout.Workloads[0]
	require.Nil(t, workload.Replicas)
	require.Empty(t, workload.Warnings)
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "1 template change")
	require.Contains(t, comment, "template changed, OnDelete (pods update only when deleted), replicas unknown offline")
}
