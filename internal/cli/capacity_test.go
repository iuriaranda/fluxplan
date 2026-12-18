package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

// CPU and memory inputs and expectations from flux-ci-actions' test_capacity.py at b4c5b68.
func TestReferenceCapacity(t *testing.T) {
	data, err := os.ReadFile("testdata/capacity.jsonl")
	require.NoError(t, err)
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var tc struct {
			Name, CPU, Memory, Verdict string
			Snapshot                   cluster.CapacitySnapshot
			Changes                    []struct{ Current, Desired map[string]any }
		}
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		require.NoError(t, dec.Decode(&tc))
		t.Run(tc.Name, func(t *testing.T) {
			var rows []change
			for _, ch := range tc.Changes {
				doc := ch.Desired
				kind := doc["kind"].(string)
				version := "apps/v1"
				if kind == "Job" || kind == "CronJob" {
					version = "batch/v1"
				}
				row := change{Kind: kind, APIVersion: version, Namespace: "apps", Name: field(doc, "metadata", "name").(string), Action: created, capacityPair: &workloadPair{new: doc}}
				if ch.Current != nil {
					row.Action = changed
					row.capacityPair.old = ch.Current
				}
				rows = append(rows, row)
			}
			got := projectCapacity(tc.Snapshot, rows)
			require.Equal(t, tc.Verdict, got.Verdict)
			require.True(t, got.Final.CPU.Equal(resource.MustParse(tc.CPU)), got.Final.CPU.String())
			require.True(t, got.Final.Memory.Equal(resource.MustParse(tc.Memory)), got.Final.Memory.String())
		})
	}
}

func TestCapacityPodRequests(t *testing.T) {
	for _, tc := range []struct{ name, spec, cpu, memory string }{
		{"init sidecar and overhead", `{"containers":[{"resources":{"requests":{"cpu":"500m","memory":"300Mi"}}}],"initContainers":[{"resources":{"requests":{"cpu":"600m","memory":"100Mi"}}},{"restartPolicy":"Always","resources":{"requests":{"cpu":"100m","memory":"100Mi"}}},{"resources":{"requests":{"cpu":"550m","memory":"80Mi"}}}],"overhead":{"cpu":"50m","memory":"20Mi"}}`, "700m", "420Mi"},
		{"limits default per resource", `{"containers":[{"resources":{"requests":{"cpu":"50m"},"limits":{"cpu":"200m","memory":"256Mi"}}}],"initContainers":null,"overhead":null}`, "50m", "256Mi"},
		{"pod level override", `{"resources":{"limits":{"memory":"1Gi"}},"containers":[{"resources":{"requests":{"cpu":"250m","memory":"64Mi"}}}]}`, "250m", "1Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p core.Pod
			require.NoError(t, json.Unmarshal([]byte(tc.spec), &p.Spec))
			a := podRequests(&p)
			require.True(t, a.CPU.Equal(resource.MustParse(tc.cpu)))
			require.True(t, a.Memory.Equal(resource.MustParse(tc.memory)))
		})
	}
}

func TestCapacityPlacementAndReport(t *testing.T) {
	for _, tc := range []struct {
		name         string
		selector     map[string]string
		cordon       bool
		cpu, verdict string
	}{
		{"fits", nil, false, "750m", "fit"},
		{"selector excludes both", map[string]string{"zone": "absent"}, false, "750m", "no fit"},
		{"both nodes cordoned", nil, true, "750m", "no fit"},
		{"CPU fragmented across nodes", nil, false, "1500m", "no fit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var snapshot cluster.CapacitySnapshot
			for _, name := range []string{"first", "second"} {
				var node core.Node
				node.Name = name
				node.Spec.Unschedulable = tc.cordon
				node.Status.Allocatable = core.ResourceList{core.ResourceCPU: resource.MustParse("1"), core.ResourceMemory: resource.MustParse("1Gi")}
				node.Status.Conditions = []core.NodeCondition{{Type: core.NodeReady, Status: core.ConditionTrue}}
				snapshot.Nodes = append(snapshot.Nodes, node)
			}
			spec := map[string]any{"nodeSelector": tc.selector, "containers": []any{map[string]any{"resources": map[string]any{"requests": map[string]string{"cpu": tc.cpu, "memory": "512Mi"}}}}}
			row := change{Kind: "Pod", APIVersion: "v1", Name: "worker", Action: created, capacityPair: &workloadPair{new: map[string]any{"spec": spec}}}
			c := projectCapacity(snapshot, []change{row})
			require.Equal(t, tc.verdict, c.Verdict)
			md := (report{Capacity: c}).capacityMarkdown()
			require.Contains(t, md, "Final requests: CPU "+tc.cpu+" / 2, memory 512Mi / 2Gi.")
			require.Contains(t, md, "Change: +"+tc.cpu+" CPU, +512Mi memory.")
			if tc.verdict == "fit" {
				require.Contains(t, md, "**fit**")
				require.Contains(t, md, "CPU `███░░░░░░░`")
			} else {
				require.Contains(t, md, "⚠️ no fit")
			}
		})
	}
}

func capacityNodeNamed(name string, labels map[string]string, cpu string) core.Node {
	var node core.Node
	node.Name = name
	node.Labels = labels
	node.Status.Allocatable = core.ResourceList{core.ResourceCPU: resource.MustParse(cpu), core.ResourceMemory: resource.MustParse("1Gi")}
	node.Status.Conditions = []core.NodeCondition{{Type: core.NodeReady, Status: core.ConditionTrue}}
	return node
}

func capacityWorkload(kind, name string, replicas int, selector map[string]string, cpu string, annotation string) map[string]any {
	meta := map[string]any{"name": name, "namespace": "apps"}
	template := map[string]any{"spec": map[string]any{
		"nodeSelector": selector,
		"containers":   []any{map[string]any{"resources": map[string]any{"requests": map[string]string{"cpu": cpu}}}},
	}}
	if annotation != "" {
		template["metadata"] = map[string]any{"annotations": map[string]string{"rev": annotation}}
	}
	return map[string]any{"kind": kind, "metadata": meta, "spec": map[string]any{"replicas": replicas, "template": template}}
}

func TestCapacityPlacementDoesNotDependOnChangeOrder(t *testing.T) {
	pinned := capacityWorkload("Deployment", "pinned", 1, map[string]string{"z": "1"}, "1", "")
	unpinned := capacityWorkload("Deployment", "unpinned", 1, nil, "1", "")
	for _, tc := range []struct {
		name  string
		order []map[string]any
	}{
		{"unpinned first", []map[string]any{unpinned, pinned}},
		{"pinned first", []map[string]any{pinned, unpinned}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := cluster.CapacitySnapshot{Nodes: []core.Node{
				capacityNodeNamed("a", map[string]string{"z": "1"}, "1"),
				capacityNodeNamed("b", nil, "1"),
			}}
			var rows []change
			for _, doc := range tc.order {
				rows = append(rows, change{Kind: "Deployment", APIVersion: "apps/v1", Namespace: "apps", Name: field(doc, "metadata", "name").(string), Action: created, capacityPair: &workloadPair{new: doc}})
			}
			require.Equal(t, "fit", projectCapacity(snapshot, rows).Verdict)
		})
	}
}

func TestCapacityPendingPodIsNotCountedTwiceOnRollout(t *testing.T) {
	var pending core.Pod
	pending.Name, pending.Namespace = "db-0", "apps"
	pending.OwnerReferences = []metav1.OwnerReference{{Kind: "StatefulSet", Name: "db", Controller: ptr.To(true)}}
	pending.Status.Phase = core.PodPending
	pending.Spec.Containers = []core.Container{{Resources: core.ResourceRequirements{Requests: core.ResourceList{core.ResourceCPU: resource.MustParse("500m")}}}}
	snapshot := cluster.CapacitySnapshot{
		Nodes: []core.Node{capacityNodeNamed("only", nil, "700m")},
		Pods:  []core.Pod{pending},
	}
	row := change{
		Kind: "StatefulSet", APIVersion: "apps/v1", Namespace: "apps", Name: "db", Action: changed,
		capacityPair: &workloadPair{
			old: capacityWorkload("StatefulSet", "db", 1, nil, "500m", "1"),
			new: capacityWorkload("StatefulSet", "db", 1, nil, "500m", "2"),
		},
	}
	require.Equal(t, "fit", projectCapacity(snapshot, []change{row}).Verdict)
}
