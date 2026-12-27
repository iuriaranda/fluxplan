package cli_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func kustomizationID(namespace, name string) string {
	return namespace + "_" + name + "_kustomize.toolkit.fluxcd.io_Kustomization"
}

func helmReleaseID(namespace, name string) string {
	return namespace + "_" + name + "_helm.toolkit.fluxcd.io_HelmRelease"
}

// withSpec adds fields to the spec of an inventory object.
func withSpec(obj object, spec object) object {
	for key, value := range spec {
		obj["spec"].(object)[key] = value
	}
	return obj
}

// withoutInventory is an owner whose status records no inventory.
func withoutInventory(obj object) object {
	delete(obj, "status")
	return obj
}

func annotatedLive(obj object, annotations object) object {
	obj["metadata"].(object)["annotations"] = annotations
	return obj
}

func deletedRows(run liveRun) []rowKey {
	var rows []rowKey
	for _, row := range rowsOf(run) {
		if row.action == "deleted" {
			rows = append(rows, row)
		}
	}
	return rows
}

const (
	appsOwner  = "Kustomization flux-system/apps"
	childOwner = "Kustomization flux-system/child"
)

func TestLiveDeletionsListTheObjectsOfARemovedKustomizationRecursively(t *testing.T) {
	inventories := []object{
		inventoryOf("Kustomization", "flux-system", "apps", kustomizationID("flux-system", "child")),
		withSpec(inventoryOf("Kustomization", "flux-system", "child",
			"fixture_db__ConfigMap", "fixture_db_apps_StatefulSet", kustomizationID("flux-system", "grand")), object{"prune": true}),
		withSpec(inventoryOf("Kustomization", "flux-system", "grand", "fixture_deep__ConfigMap"), object{"prune": true}),
	}
	want := []rowKey{
		{"deleted", "Kustomization", "flux-system", "child", "live", appsOwner},
		{"deleted", "ConfigMap", "fixture", "db", "live", childOwner},
		{"deleted", "StatefulSet", "fixture", "db", "live", childOwner},
		{"deleted", "Kustomization", "flux-system", "grand", "live", childOwner},
		{"deleted", "ConfigMap", "fixture", "deep", "live", "Kustomization flux-system/grand"},
	}
	baseDiff := `[{"changes":[` +
		`{"status":"removed","apiVersion":"v1","kind":"ConfigMap","namespace":"fixture","name":"db","parent":{"kind":"Kustomization","namespace":"flux-system","name":"child"},"old":{"data":{"mode":"base"}}},` +
		`{"status":"removed","apiVersion":"v1","kind":"ConfigMap","namespace":"fixture","name":"ghost","parent":{"kind":"Kustomization","namespace":"flux-system","name":"legacy"},"old":{"data":{"mode":"base"}}}]}]`

	for name, opts := range map[string]liveOptions{
		"without a base": {},
		"with a base":    {base: "main", diff: baseDiff},
	} {
		t.Run(name, func(t *testing.T) {
			api := newFakeAPI(t, nil)
			api.serveInventories(inventories...)
			opts.rendered = []object{owned(apps, ldConfigMap("fixture", "settings", "head"))}
			run := runLiveWith(t, api, opts)

			require.Zero(t, run.code, run.stderr)
			require.Equal(t, "ok", run.changes.Status)
			require.ElementsMatch(t, want, deletedRows(run),
				"the removed Kustomization's own inventory is listed once, from the cluster, and the base rows for it are not repeated")
			require.Contains(t, run.stdout, "StatefulSet `fixture/db`")
		})
	}
}

func TestLiveDeletionsKeepTheBaseRowsOfARemovedOwnerWithoutAnInventory(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(
		inventoryOf("Kustomization", "flux-system", "apps", kustomizationID("flux-system", "child")),
		withoutInventory(withSpec(inventoryOf("Kustomization", "flux-system", "child"), object{"prune": true})),
	)
	diff := `[{"changes":[{"status":"removed","apiVersion":"v1","kind":"ConfigMap","namespace":"fixture","name":"db",` +
		`"parent":{"kind":"Kustomization","namespace":"flux-system","name":"child"},"old":{"data":{"mode":"base"}}}]}]`
	run := runLiveWith(t, api, liveOptions{base: "main", diff: diff, rendered: []object{owned(apps, ldConfigMap("fixture", "settings", "head"))}})

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "partial", run.changes.Status)
	require.ElementsMatch(t, []rowKey{
		{"deleted", "Kustomization", "flux-system", "child", "live", appsOwner},
		{"deleted", "ConfigMap", "fixture", "db", "base", childOwner},
	}, deletedRows(run), "nothing else lists what the removed Kustomization applied, so the base comparison does")
	require.Len(t, run.changes.LiveDiff.NoInventory, 1)
	require.Equal(t, "child", run.changes.LiveDiff.NoInventory[0].Name)
}

func TestLiveDeletionsDoNotListWhatAProneOffOrSuspendedOwnerKeeps(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(
		inventoryOf("Kustomization", "flux-system", "apps",
			kustomizationID("flux-system", "keeps"), kustomizationID("flux-system", "paused"), helmReleaseID("fixture", "frozen")),
		withSpec(inventoryOf("Kustomization", "flux-system", "keeps", "fixture_a__ConfigMap"), object{"prune": false}),
		withSpec(inventoryOf("Kustomization", "flux-system", "paused", "fixture_b__ConfigMap"), object{"prune": true, "suspend": true}),
		withSpec(inventoryOf("HelmRelease", "fixture", "frozen", "fixture_c__ConfigMap"), object{"suspend": true}),
	)
	run := runLive(t, api, owned(apps, ldConfigMap("fixture", "settings", "head")))

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "ok", run.changes.Status, "an owner that keeps its objects is not a failure")
	require.ElementsMatch(t, []rowKey{
		{"deleted", "Kustomization", "flux-system", "keeps", "live", appsOwner},
		{"deleted", "Kustomization", "flux-system", "paused", "live", appsOwner},
		{"deleted", "HelmRelease", "fixture", "frozen", "live", appsOwner},
	}, deletedRows(run), "the removed owners go, and the objects they applied stay")
	type held struct{ name, reason string }
	var got []held
	for _, h := range run.changes.LiveDiff.HeldBack {
		got = append(got, held{h.Name, h.Reason})
	}
	require.ElementsMatch(t, []held{
		{"a", "Kustomization flux-system/keeps sets prune: false"},
		{"b", "Kustomization flux-system/paused is suspended"},
		{"c", "HelmRelease fixture/frozen is suspended"},
	}, got)
	require.Contains(t, run.stdout, "Not pruned: 3 objects that the head no longer renders stay in the cluster")
	require.Contains(t, run.stdout, "ConfigMap `fixture/a` (Kustomization flux-system/keeps sets prune: false)")
}

func TestLiveDeletionsHoldBackWhatTheHeadsOwnSpecKeeps(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(
		withSpec(inventoryOf("Kustomization", "flux-system", "apps", "fixture_gone__ConfigMap"), object{"prune": false}),
		withSpec(inventoryOf("Kustomization", "flux-system", "legacy", "fixture_old__ConfigMap"), object{"prune": true, "suspend": true}),
		withSpec(inventoryOf("HelmRelease", "fixture", "chart", "fixture_chart-old__ConfigMap"), object{"suspend": true}),
		withSpec(inventoryOf("Kustomization", "flux-system", "extra", "fixture_extra-old__ConfigMap"), object{"prune": false}),
	)
	// The head turns pruning on for extra, so its objects are pruned.
	extra := object{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
		"metadata": object{"name": "extra", "namespace": "flux-system"}, "spec": object{"prune": true}}
	legacy := object{"name": "legacy", "namespace": "flux-system"}
	run := runLive(t, api,
		owned(apps, ldConfigMap("fixture", "settings", "head")),
		owned(legacy, ldConfigMap("fixture", "other", "head")),
		helmOwned("chart", ldConfigMap("fixture", "chart-live", "head")),
		extra,
	)

	require.Zero(t, run.code, run.stderr)
	require.ElementsMatch(t, []string{"extra-old"}, func() []string {
		var names []string
		for _, row := range deletedRows(run) {
			names = append(names, row.name)
		}
		return names
	}(), "prune: false, a suspended Kustomization and a suspended HelmRelease keep their objects, and the head's spec wins over the cluster's")
	require.Len(t, run.changes.LiveDiff.HeldBack, 3)
}

func TestLiveDeletionsRemovedPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec object
		keep bool
	}{
		{"delete", object{"deletionPolicy": "Delete", "prune": false}, false},
		{"wait", object{"deletionPolicy": "WaitForTermination", "prune": false}, false},
		{"orphan", object{"deletionPolicy": "Orphan", "prune": true}, true},
		{"paused", object{"deletionPolicy": "Delete", "suspend": true}, true},
		{"default", object{"prune": false}, true},
		{"mirror", object{"deletionPolicy": "MirrorPrune", "prune": true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeAPI(t, nil)
			api.serveInventories(inventoryOf("Kustomization", "flux-system", "apps", kustomizationID("flux-system", "gone")),
				withSpec(inventoryOf("Kustomization", "flux-system", "gone", "fixture_child__ConfigMap"), tc.spec))
			run := runLive(t, api, owned(apps, ldConfigMap("fixture", "settings", "head")))
			require.Zero(t, run.code, run.stderr)
			want := []rowKey{{"deleted", "Kustomization", "flux-system", "gone", "live", appsOwner}}
			if tc.keep {
				require.Len(t, run.changes.LiveDiff.HeldBack, 1)
				require.Equal(t, "child", run.changes.LiveDiff.HeldBack[0].Name)
			} else {
				require.Empty(t, run.changes.LiveDiff.HeldBack)
				want = append(want, rowKey{"deleted", "ConfigMap", "fixture", "child", "live", "Kustomization flux-system/gone"})
			}
			require.ElementsMatch(t, want, deletedRows(run))
		})
	}
}

func TestLiveDeletionsHelmCRDs(t *testing.T) {
	crd := func(name string, annotations, labels object) object {
		return object{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": object{"name": name + ".example.test", "annotations": annotations, "labels": labels}}
	}
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/chart-cm":                    stored(ldConfigMap("fixture", "chart-cm", "x"), "2"),
		"customresourcedefinitions//foos.example.test":   crd("foos", object{}, object{}),
		"customresourcedefinitions//bars.example.test":   crd("bars", object{"meta.helm.sh/release-name": "chart"}, object{}),
		"customresourcedefinitions//labels.example.test": crd("labels", object{}, object{"app.kubernetes.io/managed-by": "Helm"}),
		"customresourcedefinitions//kept.example.test":   crd("kept", object{"helm.sh/resource-policy": "keep"}, object{"app.kubernetes.io/managed-by": "Helm"}),
	})
	api.serveInventories(
		inventoryOf("Kustomization", "flux-system", "apps", helmReleaseID("fixture", "gone-chart")),
		inventoryOf("HelmRelease", "fixture", "gone-chart", "fixture_chart-cm__ConfigMap",
			"_labels.example.test_apiextensions.k8s.io_CustomResourceDefinition",
			"_kept.example.test_apiextensions.k8s.io_CustomResourceDefinition",
			"_missing.example.test_apiextensions.k8s.io_CustomResourceDefinition",
			"_foos.example.test_apiextensions.k8s.io_CustomResourceDefinition"),
		inventoryOf("HelmRelease", "fixture", "chart", "fixture_live-cm__ConfigMap", "_bars.example.test_apiextensions.k8s.io_CustomResourceDefinition"),
	)
	run := runLiveWith(t, api, liveOptions{rendered: []object{
		owned(apps, ldConfigMap("fixture", "settings", "head")),
		helmOwned("chart", ldConfigMap("fixture", "live-cm", "head")),
	}})

	require.Zero(t, run.code, run.stderr)
	require.ElementsMatch(t, []rowKey{
		{"deleted", "HelmRelease", "fixture", "gone-chart", "live", appsOwner},
		{"deleted", "ConfigMap", "fixture", "chart-cm", "live", "HelmRelease fixture/gone-chart"},
		{"deleted", "CustomResourceDefinition", "", "bars.example.test", "live", "HelmRelease fixture/chart"},
		{"deleted", "CustomResourceDefinition", "", "labels.example.test", "live", "HelmRelease fixture/gone-chart"},
		{"deleted", "CustomResourceDefinition", "", "missing.example.test", "live", "HelmRelease fixture/gone-chart"},
	}, deletedRows(run))
	require.Equal(t, 2, run.changes.LiveDiff.OptOutUnchecked) // removed HelmRelease and unreadable CRD
	require.Len(t, run.changes.LiveDiff.HeldBack, 1)
	require.Equal(t, "kept.example.test", run.changes.LiveDiff.HeldBack[0].Name)
}

func TestLiveDeletionsFlagAnOwnerWithoutAnInventory(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(withoutInventory(inventoryOf("HelmRelease", "fixture", "chart")))
	labels := object{"helm.toolkit.fluxcd.io/name": "chart", "helm.toolkit.fluxcd.io/namespace": "fixture"}
	run := runLiveWith(t, api, liveOptions{
		rendered:    []object{helmOwned("chart", ldConfigMap("fixture", "chart-cm", "head"))},
		headSecrets: []object{secretObject("fixture", "from-chart", labels), secretObject("fixture", "plain", nil)},
	})

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "partial", run.changes.Status)
	require.Len(t, run.changes.LiveDiff.NoInventory, 1)
	require.Equal(t, "chart", run.changes.LiveDiff.NoInventory[0].Name)
	var secrets []rowKey
	for _, row := range rowsOf(run) {
		if row.kind == "Secret" {
			secrets = append(secrets, row)
		}
	}
	require.Equal(t, []rowKey{{"created", "Secret", "fixture", "plain", "live", " /"}}, secrets,
		"a Secret of an owner with no inventory is not shown as created: the inventory would have listed it")
	require.Contains(t, run.stdout, "⚠️ 1 owner has no inventory: `HelmRelease fixture/chart`. Its deletions are not shown.")
	require.Contains(t, run.stdout, "A HelmRelease records an inventory from Flux 2.8")
	require.Contains(t, run.stdout, "Deletions and Secret rows come from the Flux inventories, except for owners that have no inventory.")
	require.NotContains(t, run.stdout, "Deletions and Secret rows come from the Flux inventories.")
}

func TestLiveDeletionsKeepWhatAnObjectOptsOutOf(t *testing.T) {
	api := newFakeAPI(t, map[string]object{
		"configmaps/fixture/kept-a": stored(annotatedLive(ldConfigMap("fixture", "kept-a", "x"), object{"kustomize.toolkit.fluxcd.io/prune": "disabled"}), "4"),
		"configmaps/fixture/kept-b": stored(annotatedLive(ldConfigMap("fixture", "kept-b", "x"), object{"helm.sh/resource-policy": "keep"}), "5"),
		"configmaps/fixture/gone":   stored(ldConfigMap("fixture", "gone", "x"), "6"),
		"configmaps/fixture/policy": stored(annotatedLive(ldConfigMap("fixture", "policy", "x"), object{"helm.sh/resource-policy": "keep"}), "7"),
	})
	api.serveInventories(
		inventoryOf("Kustomization", "flux-system", "apps", "fixture_kept-a__ConfigMap", "fixture_gone__ConfigMap", "fixture_policy__ConfigMap", "fixture_old-secret__Secret"),
		inventoryOf("HelmRelease", "fixture", "chart", "fixture_kept-b__ConfigMap"),
	)
	run := runLiveWith(t, api, liveOptions{rendered: []object{
		owned(apps, ldConfigMap("fixture", "settings", "head")),
		helmOwned("chart", ldConfigMap("fixture", "chart-live", "head")),
	}})

	require.Zero(t, run.code, run.stderr)
	require.ElementsMatch(t, []rowKey{
		{"deleted", "ConfigMap", "fixture", "gone", "live", appsOwner},
		{"deleted", "ConfigMap", "fixture", "policy", "live", appsOwner},
		{"deleted", "Secret", "fixture", "old-secret", "live", appsOwner},
	}, deletedRows(run), "Kustomize honours its own marker, Helm's keep policy applies to a HelmRelease only")
	type held struct{ name, reason string }
	var got []held
	for _, h := range run.changes.LiveDiff.HeldBack {
		got = append(got, held{h.Name, h.Reason})
	}
	require.ElementsMatch(t, []held{
		{"kept-a", "the object has kustomize.toolkit.fluxcd.io/prune: disabled"},
		{"kept-b", "the object has helm.sh/resource-policy: keep"},
	}, got)
	require.Equal(t, 1, run.changes.LiveDiff.OptOutUnchecked, "a Secret is never read, so its opt-out is not checked")
	require.Contains(t, run.stdout, "Prune opt-outs were not checked on 1 deleted object")
	for _, request := range run.api.seen() {
		require.NotContains(t, request.path, "secrets")
	}
}

func TestLiveDeletionsSayWhenTheHeadRendersNoFluxOwner(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(inventoryOf("Kustomization", "flux-system", "apps", "fixture_gone__ConfigMap"))
	run := runLive(t, api, ldConfigMap("fixture", "plain", "head"))

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "ok", run.changes.Status)
	require.True(t, run.changes.LiveDiff.NoFluxOwner)
	require.False(t, run.changes.LiveDiff.DeletionsFromInventories, "no inventory was compared")
	require.Contains(t, run.stdout, "The head renders no Flux owner, so no inventory was compared. Deletions are not shown.")
	require.NotContains(t, run.stdout, "come from the Flux inventories")
	require.NotContains(t, run.stdout, "every object in the Flux inventories is still in the head")
}

func TestLiveDeletionsUseTheBaseWhenTheHeadRendersNoFluxOwner(t *testing.T) {
	api := newFakeAPI(t, nil)
	diff := `[{"changes":[{"status":"removed","apiVersion":"v1","kind":"ConfigMap","namespace":"fixture","name":"gone",` +
		`"parent":{"kind":"Kustomization","namespace":"flux-system","name":"legacy"},"old":{"data":{"mode":"base"}}}]}]`
	run := runLiveWith(t, api, liveOptions{base: "main", diff: diff, rendered: []object{ldConfigMap("fixture", "plain", "head")}})

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, []rowKey{{"deleted", "ConfigMap", "fixture", "gone", "base", "Kustomization flux-system/legacy"}}, deletedRows(run))
	require.Contains(t, run.stdout, "The head renders no Flux owner, so no inventory was compared. Deletions and Secret rows come from the offline comparison with base `main`.")
}

func TestLiveDeletionsFallBackWhenTheHeadSecretsAndCRDsCannotBeListed(t *testing.T) {
	api := newFakeAPI(t, nil)
	api.serveInventories(inventoryOf("Kustomization", "flux-system", "apps", "fixture_gone__ConfigMap"))
	run := runLiveWith(t, api, liveOptions{failHead: true, rendered: []object{owned(apps, ldConfigMap("fixture", "settings", "head"))}})

	require.Zero(t, run.code, run.stderr)
	require.Equal(t, "partial", run.changes.Status)
	require.False(t, run.changes.LiveDiff.DeletionsFromInventories)
	require.Equal(t, "the head's Secrets and CRDs could not be listed: flate exited with status 3", run.changes.LiveDiff.DeletionsUnavailable)
	require.Empty(t, deletedRows(run), "without the head's Secrets and CRDs the inventories would misreport them")
}

func TestLiveDeletionsListAnObjectOnceWhenTwoInventoriesHoldIt(t *testing.T) {
	api := newFakeAPI(t, nil)
	other := object{"name": "other", "namespace": "flux-system"}
	api.serveInventories(
		inventoryOf("Kustomization", "flux-system", "apps", "fixture_shared__ConfigMap"),
		inventoryOf("Kustomization", "flux-system", "other", "fixture_shared__ConfigMap"),
	)
	run := runLive(t, api, owned(apps, ldConfigMap("fixture", "a", "head")), owned(other, ldConfigMap("fixture", "b", "head")))

	require.Zero(t, run.code, run.stderr)
	require.Len(t, deletedRows(run), 1)
	require.Contains(t, run.stdout, "**2 created / 0 changed / 1 deleted**")
}

func TestLiveDeletionsMatchResourceScope(t *testing.T) {
	owner := object{"namespace": "flux-system", "name": "tailscale-config"}
	const label = "Kustomization flux-system/tailscale-config"
	for _, rendered := range []bool{true, false} {
		name := "removed Connector"
		if rendered {
			name = "rendered Connector"
		}
		t.Run(name, func(t *testing.T) {
			api := newFakeAPI(t, nil)
			api.serveInventories(inventoryOf("Kustomization", "flux-system", "tailscale-config",
				"_ts-home-cidr_tailscale.com_Connector", "tailscale_settings__ConfigMap",
				"other_settings__ConfigMap", "_settings__ConfigMap"))
			objects := []object{owned(owner, ldConfigMap("tailscale", "settings", "head"))}
			want := []rowKey{
				{"deleted", "ConfigMap", "other", "settings", "live", label},
				{"deleted", "ConfigMap", "", "settings", "live", label},
			}
			if rendered {
				objects = append(objects, owned(owner, object{"apiVersion": "tailscale.com/v1alpha1", "kind": "Connector",
					"metadata": object{"namespace": "tailscale", "name": "ts-home-cidr"}}))
			} else {
				want = append(want, rowKey{"deleted", "Connector", "", "ts-home-cidr", "live", label})
			}
			run := runLiveWith(t, api, liveOptions{rendered: objects})
			require.Zero(t, run.code, run.stderr)
			require.ElementsMatch(t, want, deletedRows(run))
		})
	}
}
