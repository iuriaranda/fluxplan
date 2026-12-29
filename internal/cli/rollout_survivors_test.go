package cli_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRolloutPercentSurgeRoundsUp(t *testing.T) {
	for _, tc := range []struct {
		name, spec string
		want       []string
	}{
		{"1 percent of one replica is one pod", `"replicas":1,"strategy":{"rollingUpdate":{"maxSurge":"1%","maxUnavailable":0}},`, []string{"no-readiness"}},
		{"99 percent of one replica is one pod", `"replicas":1,"strategy":{"rollingUpdate":{"maxSurge":"99%","maxUnavailable":0}},`, []string{"no-readiness"}},
		{"0 percent never surges", `"replicas":4,"strategy":{"rollingUpdate":{"maxSurge":"0%","maxUnavailable":"25%"}},`, nil},
		{"zero never surges", `"replicas":4,"strategy":{"rollingUpdate":{"maxSurge":0,"maxUnavailable":"25%"}},`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := rolloutTemplates(tc.spec, `"containers":[{"name":"api"}]`)
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[]"})
			require.Equal(t, tc.want, got.Rollout.Workloads[0].codes())
		})
	}
}

func TestRolloutHostPortZeroIsNotAHostPort(t *testing.T) {
	for _, tc := range []struct {
		name, pod string
		want      []string
	}{
		{"zero in a container", `"containers":[{"name":"api","readinessProbe":{},"ports":[{"containerPort":80,"hostPort":0}]}]`, nil},
		{"zero in an init container", `"containers":[{"name":"api","readinessProbe":{}}],"initContainers":[{"name":"init","ports":[{"containerPort":81,"hostPort":0}]}]`, nil},
		{"no hostPort", `"containers":[{"name":"api","readinessProbe":{},"ports":[{"containerPort":80}]}]`, nil},
		{"positive in a container", `"containers":[{"name":"api","readinessProbe":{},"ports":[{"containerPort":80,"hostPort":8080}]}]`, []string{"surge-hostport"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, next := rolloutTemplates("", tc.pod)
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[]"})
			require.Equal(t, tc.want, got.Rollout.Workloads[0].codes())
		})
	}
}

func TestRolloutTwoMatchingAntiAffinityTermsWarnOnce(t *testing.T) {
	const term = `{"labelSelector":{"matchLabels":{"app":"api"}},"topologyKey":%q}`
	terms := fmt.Sprintf(term, "kubernetes.io/hostname") + "," + fmt.Sprintf(term, "topology.kubernetes.io/zone")
	pod := `"containers":[{"name":"api","readinessProbe":{}}],"affinity":{"podAntiAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[` + terms + `]}}`
	old, next := rolloutTemplates("", pod)
	got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[]"})
	workload := got.Rollout.Workloads[0]
	require.Equal(t, []string{"surge-antiaffinity"}, workload.codes())
	require.Contains(t, workload.Warnings[0].Message, "keeps it off the old pod's node")
	require.Equal(t, 1, got.Rollout.Summary["warnings"])
}

func withObjectMetadata(object, metadata string) string {
	return strings.Replace(object, `{"spec":`, `{"metadata":`+metadata+`,"spec":`, 1)
}

// Flux does not prune while a Kustomization is suspended, and the disabled
// reconcile label stops pruning too, so a deleted workload can stay running.
func TestRolloutDeletedWorkloadsCanBeHeldBack(t *testing.T) {
	old, next := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
	disabledLabel := withObjectMetadata(old, `{"labels":{"kustomize.toolkit.fluxcd.io/reconcile":"disabled"}}`)
	disabledAnnotation := withObjectMetadata(old, `{"annotations":{"kustomize.toolkit.fluxcd.io/reconcile":"disabled"}}`)
	const suspended = `[{"kind":"Kustomization","metadata":{"name":"apps","namespace":"flux-system"},"spec":{"suspend":true}}]`

	t.Run("only deletions still read the owners", func(t *testing.T) {
		got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "gone", "removed", old, "null")), flateResult{stdout: suspended})
		require.Len(t, got.Rollout.Workloads, 1)
		workload := got.Rollout.Workloads[0]
		require.Equal(t, "deleted", workload.Action)
		require.Equal(t, []string{"held-back-suspended"}, workload.codes())
		require.Equal(t, "Held back: Kustomization `flux-system/apps` is suspended, so Flux will not delete this workload.", workload.Warnings[0].Message)
		require.Equal(t, 1, got.Rollout.Summary["warnings"])
	})

	t.Run("disabled label and annotation", func(t *testing.T) {
		for name, object := range map[string]string{"label": disabledLabel, "annotation": disabledAnnotation} {
			t.Run(name, func(t *testing.T) {
				got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "gone", "removed", object, "null")), flateResult{stdout: "[]"})
				workload := got.Rollout.Workloads[0]
				require.Equal(t, []string{"held-back-disabled"}, workload.codes())
				require.Equal(t, "Held back: reconcile is disabled on this workload, so Flux will not delete it.", workload.Warnings[0].Message)
			})
		}
	})

	t.Run("a changed workload keeps the apply wording", func(t *testing.T) {
		got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: suspended})
		workload := got.Rollout.Workloads[0]
		require.Equal(t, []string{"held-back-suspended"}, workload.codes())
		require.Contains(t, workload.Warnings[0].Message, "so Flux will not apply this change.")
	})

	t.Run("a deletion under an active owner has no warning", func(t *testing.T) {
		lookup := `[{"kind":"Kustomization","metadata":{"name":"apps","namespace":"flux-system"},"spec":{"suspend":false}}]`
		got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "gone", "removed", old, "null")), flateResult{stdout: lookup})
		require.Empty(t, got.Rollout.Workloads[0].Warnings)
		require.Zero(t, got.Rollout.Summary["warnings"])
	})

	t.Run("deleted and changed together", func(t *testing.T) {
		got, _ := runRollout(t, rolloutDiff(strings.Join([]string{
			rolloutRow("Deployment", "gone", "removed", disabledLabel, "null"),
			rolloutRow("Deployment", "api", "changed", old, next),
		}, ",")), flateResult{stdout: suspended})
		byName := map[string]rolloutTestWorkload{}
		for _, workload := range got.Rollout.Workloads {
			byName[workload.Name] = workload
		}
		require.Equal(t, []string{"held-back-disabled", "held-back-suspended"}, byName["gone"].codes())
		require.Equal(t, []string{"held-back-suspended"}, byName["api"].codes())
		require.Equal(t, 3, got.Rollout.Summary["warnings"])
	})
}

// Flux does not prune an object that carries prune: disabled, and it does not
// prune anything for a Kustomization that sets spec.prune to false. A deleted
// workload then keeps running after the change merges.
func TestRolloutDeletedWorkloadsThatFluxWillNotPrune(t *testing.T) {
	old, next := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
	const prefix = "kustomize.toolkit.fluxcd.io/"
	label := withObjectMetadata(old, `{"labels":{"`+prefix+`prune":"disabled"}}`)
	annotation := withObjectMetadata(old, `{"annotations":{"`+prefix+`prune":"disabled"}}`)
	owner := func(prune string) string {
		return `[{"kind":"Kustomization","metadata":{"name":"apps","namespace":"flux-system"},"spec":{` + prune + `}}]`
	}
	const message = "so this workload will keep running after the change merges."

	for name, object := range map[string]string{"label": label, "annotation": annotation} {
		t.Run("prune disabled by "+name, func(t *testing.T) {
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "gone", "removed", object, "null")), flateResult{stdout: "[]"})
			workload := got.Rollout.Workloads[0]
			require.Equal(t, []string{"prune-disabled"}, workload.codes())
			require.Equal(t, "Not pruned: prune is disabled on this workload, "+message, workload.Warnings[0].Message)
			require.Equal(t, 1, got.Rollout.Summary["warnings"])
		})
	}

	t.Run("owning Kustomization with prune false", func(t *testing.T) {
		got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "gone", "removed", old, "null")), flateResult{stdout: owner(`"prune":false`)})
		workload := got.Rollout.Workloads[0]
		require.Equal(t, []string{"prune-disabled-owner"}, workload.codes())
		require.Equal(t, "Not pruned: Kustomization `flux-system/apps` sets prune: false, "+message, workload.Warnings[0].Message)
	})

	t.Run("owner found through the Flux labels", func(t *testing.T) {
		labelled := withObjectMetadata(old, `{"labels":{"`+prefix+`name":"apps","`+prefix+`namespace":"flux-system"}}`)
		row := strings.Replace(rolloutRow("Deployment", "gone", "removed", labelled, "null"), `"parent":{"kind":"Kustomization","namespace":"flux-system","name":"apps"}`, `"parent":{"kind":"Kustomization","namespace":"flux-system","name":"other"}`, 1)
		got, _ := runRollout(t, rolloutDiff(row), flateResult{stdout: owner(`"prune":false`)})
		require.Equal(t, []string{"prune-disabled-owner"}, got.Rollout.Workloads[0].codes())
	})

	t.Run("quiet cases", func(t *testing.T) {
		for name, tc := range map[string]struct{ object, lookup string }{
			"prune true":             {old, owner(`"prune":true`)},
			"prune unset":            {old, owner(`"interval":"1m"`)},
			"prune enabled label":    {withObjectMetadata(old, `{"labels":{"`+prefix+`prune":"enabled"}}`), "[]"},
			"owner not in the index": {old, "[]"},
		} {
			t.Run(name, func(t *testing.T) {
				got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "gone", "removed", tc.object, "null")), flateResult{stdout: tc.lookup})
				require.Empty(t, got.Rollout.Workloads[0].Warnings)
			})
		}
	})

	t.Run("a workload that is not deleted is not warned", func(t *testing.T) {
		changed := withObjectMetadata(next, `{"labels":{"`+prefix+`prune":"disabled"}}`)
		got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, changed)), flateResult{stdout: owner(`"prune":false`)})
		require.Empty(t, got.Rollout.Workloads[0].Warnings)
	})

	t.Run("a deleted workload in a HelmRelease is not warned for the Kustomization", func(t *testing.T) {
		row := strings.Replace(rolloutRow("Deployment", "gone", "removed", old, "null"), `"kind":"Kustomization","namespace":"flux-system","name":"apps"`, `"kind":"HelmRelease","namespace":"flux-system","name":"chart"`, 1)
		lookup := `[{"kind":"Kustomization","metadata":{"name":"apps","namespace":"flux-system"},"spec":{"prune":false}},{"kind":"HelmRelease","metadata":{"name":"chart","namespace":"flux-system"},"spec":{"prune":false}}]`
		got, _ := runRollout(t, rolloutDiff(row), flateResult{stdout: lookup})
		require.Empty(t, got.Rollout.Workloads[0].Warnings)
		// The Helm labels name a HelmRelease, which is not a Kustomization either.
		labelled := withObjectMetadata(old, `{"labels":{"helm.toolkit.fluxcd.io/name":"chart","helm.toolkit.fluxcd.io/namespace":"flux-system"}}`)
		row = strings.Replace(rolloutRow("Deployment", "gone", "removed", labelled, "null"), `"kind":"Kustomization","namespace":"flux-system","name":"apps"`, `"kind":"HelmRelease","namespace":"flux-system","name":"chart"`, 1)
		got, _ = runRollout(t, rolloutDiff(row), flateResult{stdout: lookup})
		require.Empty(t, got.Rollout.Workloads[0].Warnings)
	})
}

func TestRolloutWarnedWorkloadsSortBeforeQuietOnesThenByName(t *testing.T) {
	// A count sort would put zeta, with two warnings, before alpha, with one.
	// The report only splits workloads with warnings from those without.
	quiet, _ := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
	_, quietNext := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
	recreate, recreateNext := rolloutTemplates(`"strategy":{"type":"Recreate"},`, `"containers":[{"name":"api","readinessProbe":{}}]`)
	twoWarnings := withObjectMetadata(recreateNext, `{"labels":{"kustomize.toolkit.fluxcd.io/reconcile":"disabled"}}`)
	got, _ := runRollout(t, rolloutDiff(strings.Join([]string{
		rolloutRow("Deployment", "aaa", "changed", quiet, quietNext),
		rolloutRow("Deployment", "zeta", "changed", recreate, twoWarnings),
		rolloutRow("Deployment", "alpha", "changed", recreate, recreateNext),
	}, ",")), flateResult{stdout: "[]"})
	var order []string
	counts := map[string]int{}
	for _, workload := range got.Rollout.Workloads {
		order = append(order, workload.Name)
		counts[workload.Name] = len(workload.Warnings)
	}
	require.Equal(t, map[string]int{"aaa": 0, "alpha": 1, "zeta": 2}, counts)
	require.Equal(t, []string{"alpha", "zeta", "aaa"}, order)
}

func TestRolloutNewAndDeletedWorkloadsShowTheirStrategy(t *testing.T) {
	stateful, _ := rolloutTemplates(`"replicas":3,`, `"containers":[{"name":"db","readinessProbe":{}}]`)
	onDelete, _ := rolloutTemplates(`"replicas":2,"updateStrategy":{"type":"OnDelete"},`, `"containers":[{"name":"db","readinessProbe":{}}]`)
	daemon, _ := rolloutTemplates("", `"containers":[{"name":"agent","readinessProbe":{}}]`)
	deployment, _ := rolloutTemplates(`"replicas":2,`, `"containers":[{"name":"web","readinessProbe":{}}]`)
	got, dir := runRollout(t, rolloutDiff(strings.Join([]string{
		rolloutRow("StatefulSet", "db", "added", "null", stateful),
		rolloutRow("StatefulSet", "old-db", "removed", onDelete, "null"),
		rolloutRow("DaemonSet", "agent", "added", "null", daemon),
		rolloutRow("DaemonSet", "old-agent", "removed", daemon, "null"),
		rolloutRow("Deployment", "web", "added", "null", deployment),
		rolloutRow("Deployment", "old-web", "removed", deployment, "null"),
	}, ",")), flateResult{stdout: "[]"})
	byName := map[string]rolloutTestWorkload{}
	for _, workload := range got.Rollout.Workloads {
		byName[workload.Name] = workload
	}
	require.Len(t, byName, 6)
	require.Equal(t, rolloutTestWorkload{Action: "new", Kind: "StatefulSet", Namespace: "apps", Name: "db", Owner: "Kustomization flux-system/apps", Strategy: "RollingUpdate", Replicas: rolloutInt(3)}, byName["db"])
	require.Equal(t, rolloutTestWorkload{Action: "deleted", Kind: "StatefulSet", Namespace: "apps", Name: "old-db", Owner: "Kustomization flux-system/apps", Strategy: "OnDelete", Replicas: rolloutInt(2)}, byName["old-db"])
	require.Equal(t, rolloutTestWorkload{Action: "new", Kind: "DaemonSet", Namespace: "apps", Name: "agent", Owner: "Kustomization flux-system/apps", Strategy: "RollingUpdate", MaxSurge: "0", MaxUnavailable: "1"}, byName["agent"])
	require.Equal(t, "RollingUpdate", byName["old-agent"].Strategy)
	require.Equal(t, rolloutTestWorkload{Action: "new", Kind: "Deployment", Namespace: "apps", Name: "web", Owner: "Kustomization flux-system/apps"}, byName["web"])
	require.Equal(t, rolloutTestWorkload{Action: "deleted", Kind: "Deployment", Namespace: "apps", Name: "old-web", Owner: "Kustomization flux-system/apps"}, byName["old-web"])
	comment := readFile(t, filepath.Join(dir, "comment.md"))
	require.Contains(t, comment, "🆕 StatefulSet `apps/db` new (RollingUpdate)\n")
	require.Contains(t, comment, "🗑️ StatefulSet `apps/old-db` deleted (OnDelete)\n")
	require.Contains(t, comment, "🆕 DaemonSet `apps/agent` new (RollingUpdate, maxSurge 0, maxUnavailable 1)\n")
	require.Contains(t, comment, "🆕 Deployment `apps/web` new\n")
	require.Contains(t, comment, "🗑️ Deployment `apps/old-web` deleted\n")
}

func TestRolloutFluxOwnerLabelsFallBackToTheNamespaceOfTheLabeledObject(t *testing.T) {
	old, next := rolloutTemplates("", `"containers":[{"name":"api","readinessProbe":{}}]`)
	for _, tc := range []struct {
		name, labels, lookup, suspended string
	}{
		{
			name:   "workload label without namespace uses the workload namespace",
			labels: `{"kustomize.toolkit.fluxcd.io/name":"direct"}`,
			lookup: `[{"kind":"Kustomization","metadata":{"name":"apps","namespace":"flux-system"}},
				{"kind":"Kustomization","metadata":{"name":"direct","namespace":"apps"},"spec":{"suspend":true}},
				{"kind":"Kustomization","metadata":{"name":"direct","namespace":"flux-system"}}]`,
			suspended: "`apps/direct`",
		},
		{
			name:   "owner label without namespace uses the owner namespace",
			labels: `{}`,
			lookup: `[{"kind":"Kustomization","metadata":{"name":"apps","namespace":"flux-system","labels":{"kustomize.toolkit.fluxcd.io/name":"parent"}}},
				{"kind":"Kustomization","metadata":{"name":"parent","namespace":"flux-system"},"spec":{"suspend":true}},
				{"kind":"Kustomization","metadata":{"name":"parent","namespace":"apps"}}]`,
			suspended: "`flux-system/parent`",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", withObjectMetadata(old, `{"labels":`+tc.labels+`}`), withObjectMetadata(next, `{"labels":`+tc.labels+`}`))), flateResult{stdout: tc.lookup})
			workload := got.Rollout.Workloads[0]
			require.Equal(t, []string{"held-back-suspended"}, workload.codes())
			require.Contains(t, workload.Warnings[0].Message, "Kustomization "+tc.suspended+" is suspended")
		})
	}
}

func TestRolloutTemplateMetadataThatIsEmptyOnOneSideIsNotAChange(t *testing.T) {
	const pod = `"spec":{"containers":[{"name":"api","readinessProbe":{}}]}`
	bare := `{"spec":{"template":{` + pod + `}}}`
	bookkeeping := `{"spec":{"template":{"metadata":{"creationTimestamp":null,"managedFields":[]},` + pod + `}}}`
	labeled := `{"spec":{"template":{"metadata":{"labels":{"app":"api"}},` + pod + `}}}`
	for _, tc := range []struct {
		name, old, new string
		rolls          bool
	}{
		{"metadata appears with only bookkeeping", bare, bookkeeping, false},
		{"metadata disappears with only bookkeeping", bookkeeping, bare, false},
		{"labels appear", bare, labeled, true},
		{"labels disappear", labeled, bare, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", tc.old, tc.new)), flateResult{stdout: "[]"})
			if tc.rolls {
				require.Equal(t, 1, got.Rollout.Summary["rolls"])
			} else {
				require.Nil(t, got.Rollout)
			}
		})
	}
}

func TestRolloutCountLabelsAreSingularOnlyForOne(t *testing.T) {
	old, next := rolloutTemplates(`"replicas":1,"updateStrategy":{"type":"OnDelete"},`, `"containers":[{"name":"db","readinessProbe":{}}]`)
	for _, tc := range []struct {
		count int
		want  string
	}{
		{1, "### Rollout impact\n\n1 template change\n\n"},
		{2, "### Rollout impact\n\n2 template changes\n\n"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			var rows []string
			for i := range tc.count {
				rows = append(rows, rolloutRow("StatefulSet", fmt.Sprintf("db-%d", i), "changed", old, next))
			}
			_, dir := runRollout(t, rolloutDiff(strings.Join(rows, ",")), flateResult{stdout: "[]"})
			require.Contains(t, readFile(t, filepath.Join(dir, "comment.md")), tc.want)
		})
	}
}

func TestRolloutFooterFollowsWarningsAndLookupFailures(t *testing.T) {
	const footer = "Rollout warnings do not fail the run."
	clean, cleanNext := rolloutTemplates(`"replicas":3,`, `"containers":[{"name":"api","readinessProbe":{}}]`)
	warned, warnedNext := rolloutTemplates(`"replicas":3,`, `"containers":[{"name":"api"}]`)
	for _, tc := range []struct {
		name, old, new string
		lookup         flateResult
		footer         bool
		warnings       int
	}{
		{"nothing to warn about", clean, cleanNext, flateResult{stdout: "[]"}, false, 0},
		{"only a lookup warning", clean, cleanNext, flateResult{stdout: "[]", code: 17}, true, 0},
		{"only workload warnings", warned, warnedNext, flateResult{stdout: "[]"}, true, 1},
		{"both", warned, warnedNext, flateResult{stdout: "[]", code: 17}, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, dir := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", tc.old, tc.new)), tc.lookup)
			require.Equal(t, tc.warnings, got.Rollout.Summary["warnings"])
			comment := readFile(t, filepath.Join(dir, "comment.md"))
			require.Equal(t, tc.footer, strings.Contains(comment, footer))
			require.Equal(t, tc.lookup.code != 0, strings.Contains(comment, "Rollout checks could not read"))
		})
	}
}

func TestRolloutIntegersAreNonNegativeInt32(t *testing.T) {
	for _, tc := range []struct {
		replicas string
		want     *int
	}{
		{"0", rolloutInt(0)},
		{"-1", nil},
		{"2147483647", rolloutInt(2147483647)},
		{"2147483648", nil},
		{"1.5", nil},
		{`"3"`, nil},
	} {
		t.Run(tc.replicas, func(t *testing.T) {
			old, next := rolloutTemplates(`"replicas":`+tc.replicas+`,`, `"containers":[{"name":"api","readinessProbe":{}}]`)
			got, _ := runRollout(t, rolloutDiff(rolloutRow("Deployment", "api", "changed", old, next)), flateResult{stdout: "[]"})
			require.Equal(t, tc.want, got.Rollout.Workloads[0].Replicas)
		})
	}
}

func TestRolloutFullReportLimitNote(t *testing.T) {
	for _, tc := range []struct {
		count int
		note  string
	}{
		{200, ""},
		{201, "1 workloads omitted by the 200-workload report limit."},
	} {
		t.Run(fmt.Sprint(tc.count), func(t *testing.T) {
			got, dir := runRollout(t, manyRollouts(tc.count), flateResult{stdout: "[]"})
			require.Len(t, got.Rollout.Workloads, 200)
			for _, name := range []string{"comment.md", "report-full.md"} {
				require.Equal(t, tc.note != "", strings.Contains(readFile(t, filepath.Join(dir, name)), "workloads omitted by the 200-workload report limit."), name)
				if tc.note != "" {
					require.Contains(t, readFile(t, filepath.Join(dir, name)), tc.note)
				}
			}
		})
	}
}

// The entries that fit the comment are the most that fit, to the byte.
func TestRolloutCommentListsTheMostEntriesThatFitToTheByte(t *testing.T) {
	diff := manyRollouts(60)
	_, dir := runRollout(t, diff, flateResult{stdout: "[]"})
	full := readFile(t, filepath.Join(dir, "report-full.md"))
	rolloutAt, capacityAt, detailsAt := strings.Index(full, "\n### Rollout impact"), strings.Index(full, "\n### Capacity"), strings.Index(full, "\n### Details")
	require.Positive(t, rolloutAt)
	// Everything in the posted comment except the rollout section.
	rest := rolloutAt + detailsAt - capacityAt
	const header = "\n### Rollout impact\n\n60 will roll\n\n"
	const entry = "- 🔄 Deployment `apps/api-000` rolls (RollingUpdate, maxSurge 25%, maxUnavailable 25%)\n"
	section := func(entries int) int {
		if entries == 0 {
			return len(header) + len("\nAll 60 workloads are in the full report.\n")
		}
		return len(header) + entries*len(entry) + len(fmt.Sprintf("\nand %d more in the full report\n", 60-entries))
	}
	for _, entries := range []int{1, 2, 10, 19, 20} {
		for _, delta := range []int{0, -1} {
			want := entries
			if delta < 0 {
				want--
			}
			t.Run(fmt.Sprintf("%d entries, %+d bytes", entries, delta), func(t *testing.T) {
				_, dir := runRollout(t, diff, flateResult{stdout: "[]"}, "--max-comment-bytes", fmt.Sprint(rest+section(entries)+delta))
				comment := readFile(t, filepath.Join(dir, "comment.md"))
				require.Equal(t, want, strings.Count(comment, "- 🔄 Deployment"))
				require.Contains(t, comment, "### Rollout impact\n\n60 will roll")
			})
		}
	}
}
