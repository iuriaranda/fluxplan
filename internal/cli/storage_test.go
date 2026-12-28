package cli

import (
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
	core "k8s.io/api/core/v1"
	storage "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func pvc(name, size, class string, modes ...string) map[string]any {
	spec := map[string]any{"resources": map[string]any{"requests": map[string]string{"storage": size}}}
	if class != "" {
		spec["storageClassName"] = class
	}
	if len(modes) > 0 {
		spec["accessModes"] = modes
	}
	return map[string]any{"kind": "PersistentVolumeClaim", "metadata": map[string]any{"name": name, "namespace": "apps"}, "spec": spec}
}

func pvcRow(old, doc map[string]any) change {
	row := change{Kind: "PersistentVolumeClaim", APIVersion: "v1", Namespace: "apps", Name: field(doc, "metadata", "name").(string), Action: created, capacityPair: &workloadPair{old: old, new: doc}}
	if old != nil {
		row.Action = changed
	}
	return row
}

func volume(name, size, class string, mutate ...func(*core.PersistentVolume)) core.PersistentVolume {
	pv := core.PersistentVolume{}
	pv.Name = name
	pv.Spec.Capacity = core.ResourceList{core.ResourceStorage: resource.MustParse(size)}
	pv.Spec.StorageClassName = class
	pv.Spec.AccessModes = []core.PersistentVolumeAccessMode{core.ReadWriteOnce}
	pv.Status.Phase = core.VolumeAvailable
	for _, m := range mutate {
		m(&pv)
	}
	return pv
}

func class(name, provisioner string, expandable bool) storage.StorageClass {
	var sc storage.StorageClass
	sc.Name, sc.Provisioner = name, provisioner
	sc.AllowVolumeExpansion = ptr.To(expandable)
	return sc
}

func csiCapacity(class, total, maxVolume string, topology *metav1.LabelSelector) storage.CSIStorageCapacity {
	var c storage.CSIStorageCapacity
	c.Name, c.Namespace, c.StorageClassName, c.NodeTopology = "c-"+class+total+maxVolume, "kube-system", class, topology
	if total != "" {
		c.Capacity = ptr.To(resource.MustParse(total))
	}
	if maxVolume != "" {
		c.MaximumVolumeSize = ptr.To(resource.MustParse(maxVolume))
	}
	return c
}

func liveClaim(name, size, class, volumeName string) core.PersistentVolumeClaim {
	var c core.PersistentVolumeClaim
	c.Name, c.Namespace = name, "apps"
	c.Spec.VolumeName = volumeName
	c.Spec.StorageClassName = ptr.To(class)
	c.Spec.Resources.Requests = core.ResourceList{core.ResourceStorage: resource.MustParse(size)}
	return c
}

func TestStorageFit(t *testing.T) {
	anywhere := &metav1.LabelSelector{}
	zoneA := &metav1.LabelSelector{MatchLabels: map[string]string{"zone": "a"}}
	zoneB := &metav1.LabelSelector{MatchLabels: map[string]string{"zone": "b"}}
	csi := "csi.example.com"
	for _, tc := range []struct {
		name    string
		rows    []change
		mutate  func(*cluster.CapacitySnapshot)
		verdict string
		claim   string
		reason  string
	}{
		{"a matching volume fits", []change{pvcRow(nil, pvc("data", "10Gi", "manual"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual")}
			}, "fit", "", ""},
		{"larger than any volume", []change{pvcRow(nil, pvc("data", "30Gi", "manual"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual")}
				s.StorageClasses = []storage.StorageClass{class("manual", noProvisioner, false)}
			}, "no fit", "apps/data", `no available PersistentVolume of StorageClass "manual" matches`},
		{"a bound volume is not available", []change{pvcRow(nil, pvc("data", "10Gi", "manual"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual", func(pv *core.PersistentVolume) { pv.Status.Phase = core.VolumeBound })}
			}, "no fit", "apps/data", "does not exist"},
		{"a volume reserved for another claim is skipped", []change{pvcRow(nil, pvc("data", "10Gi", "manual"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual", func(pv *core.PersistentVolume) {
					pv.Spec.ClaimRef = &core.ObjectReference{Namespace: "apps", Name: "other"}
				})}
			}, "no fit", "apps/data", ""},
		{"a volume reserved for this claim matches", []change{pvcRow(nil, pvc("data", "10Gi", "manual"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual", func(pv *core.PersistentVolume) {
					pv.Spec.ClaimRef = &core.ObjectReference{Namespace: "apps", Name: "data"}
				})}
			}, "fit", "", ""},
		{"another storage class does not match", []change{pvcRow(nil, pvc("data", "10Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual")}
			}, "no fit", "apps/data", `StorageClass "fast" does not exist`},
		{"access modes must be offered", []change{pvcRow(nil, pvc("data", "10Gi", "manual", "ReadWriteMany"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual")}
			}, "no fit", "apps/data", ""},
		{"a claim without a class uses the default class", []change{pvcRow(nil, pvc("data", "10Gi", ""))},
			func(s *cluster.CapacitySnapshot) {
				sc := class("std", csi, false)
				sc.Annotations = map[string]string{defaultClassAnnotation: "true"}
				s.StorageClasses = []storage.StorageClass{sc}
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "std")}
			}, "fit", "", ""},
		{"a claim without a class and no default class", []change{pvcRow(nil, pvc("data", "10Gi", ""))},
			nil, "no fit", "apps/data", "no StorageClass"},
		{"one volume serves one claim", []change{pvcRow(nil, pvc("a", "10Gi", "manual")), pvcRow(nil, pvc("b", "10Gi", "manual"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual")}
				s.StorageClasses = []storage.StorageClass{class("manual", noProvisioner, false)}
			}, "no fit", "apps/b", ""},
		{"a dynamic class with no capacity report is trusted", []change{pvcRow(nil, pvc("data", "500Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
			},
			"fit", "", ""},
		{"reported CSI capacity is used", []change{pvcRow(nil, pvc("data", "50Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
				s.CSIStorageCapacities = []storage.CSIStorageCapacity{csiCapacity("fast", "100Gi", "", anywhere)}
			}, "fit", "", ""},
		{"a claim larger than reported CSI capacity", []change{pvcRow(nil, pvc("data", "150Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
				s.CSIStorageCapacities = []storage.CSIStorageCapacity{csiCapacity("fast", "100Gi", "", anywhere)}
			}, "no fit", "apps/data", "at most 100Gi"},
		{"the maximum volume size bounds one claim", []change{pvcRow(nil, pvc("data", "60Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
				s.CSIStorageCapacities = []storage.CSIStorageCapacity{csiCapacity("fast", "100Gi", "50Gi", anywhere)}
			}, "no fit", "apps/data", "at most 50Gi"},
		{"claims share reported capacity", []change{pvcRow(nil, pvc("a", "60Gi", "fast")), pvcRow(nil, pvc("b", "60Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
				s.CSIStorageCapacities = []storage.CSIStorageCapacity{csiCapacity("fast", "100Gi", "", anywhere)}
			}, "no fit", "apps/b", ""},
		{"capacity of another topology is ignored", []change{pvcRow(nil, pvc("data", "10Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
				s.CSIStorageCapacities = []storage.CSIStorageCapacity{csiCapacity("fast", "100Gi", "", zoneB)}
			}, "no fit", "apps/data", "not available on any Ready node"},
		{"capacity of a Ready node's topology is used", []change{pvcRow(nil, pvc("data", "10Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
				s.CSIStorageCapacities = []storage.CSIStorageCapacity{csiCapacity("fast", "100Gi", "", zoneB), csiCapacity("fast", "20Gi", "", zoneA)}
			}, "fit", "", ""},
		{"capacity of another class is ignored", []change{pvcRow(nil, pvc("data", "10Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
				s.CSIStorageCapacities = []storage.CSIStorageCapacity{csiCapacity("slow", "1Gi", "", anywhere)}
			}, "fit", "", ""},
		{"a selector rules out provisioning", []change{pvcRow(nil, func() map[string]any {
			d := pvc("data", "10Gi", "fast")
			d["spec"].(map[string]any)["selector"] = map[string]any{"matchLabels": map[string]string{"tier": "gold"}}
			return d
		}())},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
			},
			"no fit", "apps/data", "matches"},
		{"a volume that no Ready node can reach", []change{pvcRow(nil, pvc("data", "10Gi", "manual"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual", func(pv *core.PersistentVolume) {
					pv.Spec.NodeAffinity = &core.VolumeNodeAffinity{Required: &core.NodeSelector{NodeSelectorTerms: []core.NodeSelectorTerm{{MatchExpressions: []core.NodeSelectorRequirement{{Key: "zone", Operator: core.NodeSelectorOpIn, Values: []string{"c"}}}}}}}
				})}
			}, "no fit", "apps/data", ""},
		{"a resized claim needs an expandable class", []change{pvcRow(pvc("data", "10Gi", "fast"), pvc("data", "20Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, false)}
				s.PersistentVolumeClaims = []core.PersistentVolumeClaim{liveClaim("data", "10Gi", "fast", "pv-1")}
			}, "no fit", "apps/data", "does not allow volume expansion"},
		{"a resized claim in an expandable class fits", []change{pvcRow(pvc("data", "10Gi", "fast"), pvc("data", "20Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.StorageClasses = []storage.StorageClass{class("fast", csi, true)}
				s.PersistentVolumeClaims = []core.PersistentVolumeClaim{liveClaim("data", "10Gi", "fast", "pv-1")}
			}, "fit", "", ""},
		{"a shrunk claim is not checked", []change{pvcRow(pvc("data", "20Gi", "fast"), pvc("data", "10Gi", "fast"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumeClaims = []core.PersistentVolumeClaim{liveClaim("data", "20Gi", "fast", "pv-1")}
			}, "fit", "", ""},
		{"a pending claim that changes is checked as new", []change{pvcRow(pvc("data", "10Gi", "manual"), pvc("data", "30Gi", "manual"))},
			func(s *cluster.CapacitySnapshot) {
				s.PersistentVolumeClaims = []core.PersistentVolumeClaim{liveClaim("data", "10Gi", "manual", "")}
				s.PersistentVolumes = []core.PersistentVolume{volume("pv1", "20Gi", "manual")}
			}, "no fit", "apps/data", ""},
		{"a deleted claim is ignored", []change{{Kind: "PersistentVolumeClaim", APIVersion: "v1", Namespace: "apps", Name: "data", Action: deleted}},
			nil, "fit", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := cluster.CapacitySnapshot{Nodes: []core.Node{capacityNodeNamed("a", map[string]string{"zone": "a"}, "1")}}
			if tc.mutate != nil {
				tc.mutate(&snapshot)
			}
			got := projectCapacity(snapshot, tc.rows)
			require.Equal(t, tc.verdict, got.Verdict, got.Reason)
			if tc.claim == "" {
				if got.Storage != nil {
					require.Empty(t, got.Storage.Unsatisfied)
				}
				return
			}
			require.Len(t, got.Storage.Unsatisfied, 1)
			c := got.Storage.Unsatisfied[0]
			require.Equal(t, tc.claim, c.Namespace+"/"+c.Name)
			require.Contains(t, c.Reason, tc.reason)
			md := (report{Capacity: got}).capacityMarkdown()
			require.Contains(t, md, "PVC "+tc.claim)
			require.Contains(t, md, "⚠️ no fit")
		})
	}
}

func statefulSetWithClaims(replicas int) map[string]any {
	doc := capacityWorkload("StatefulSet", "db", replicas, nil, "100m", "")
	doc["spec"].(map[string]any)["replicas"] = int64(replicas)
	doc["spec"].(map[string]any)["volumeClaimTemplates"] = []any{pvc("data", "40Gi", "manual")}
	delete(doc["spec"].(map[string]any)["volumeClaimTemplates"].([]any)[0].(map[string]any), "kind")
	return doc
}

func TestStorageFitStatefulSetClaimTemplates(t *testing.T) {
	row := change{Kind: "StatefulSet", APIVersion: "apps/v1", Namespace: "apps", Name: "db", Action: created, capacityPair: &workloadPair{new: statefulSetWithClaims(3)}}
	snapshot := cluster.CapacitySnapshot{
		Nodes:             []core.Node{capacityNodeNamed("a", nil, "1")},
		PersistentVolumes: []core.PersistentVolume{volume("pv1", "50Gi", "manual"), volume("pv2", "50Gi", "manual")},
	}
	got := projectCapacity(snapshot, []change{row})
	require.Equal(t, "no fit", got.Verdict)
	require.Equal(t, 3, got.Storage.Checked)
	require.Len(t, got.Storage.Unsatisfied, 1)
	require.Equal(t, "data-db-2", got.Storage.Unsatisfied[0].Name)

	snapshot.PersistentVolumeClaims = []core.PersistentVolumeClaim{liveClaim("data-db-2", "40Gi", "manual", "pv3")}
	got = projectCapacity(snapshot, []change{row})
	require.Equal(t, "fit", got.Verdict, "a claim that exists live is not new")
	require.Equal(t, 2, got.Storage.Checked)
}

func TestStorageNotReportedWithoutClaimChanges(t *testing.T) {
	snapshot := cluster.CapacitySnapshot{Nodes: []core.Node{capacityNodeNamed("a", nil, "1")}}
	got := projectCapacity(snapshot, []change{{Kind: "Deployment", APIVersion: "apps/v1", Namespace: "apps", Name: "web", Action: created, capacityPair: &workloadPair{new: capacityWorkload("Deployment", "web", 1, nil, "100m", "")}}})
	require.Nil(t, got.Storage)
	require.NotContains(t, (report{Capacity: got}).capacityMarkdown(), "Storage")
}

func TestStorageMarkdown(t *testing.T) {
	snapshot := cluster.CapacitySnapshot{
		Nodes:             []core.Node{capacityNodeNamed("a", nil, "1")},
		PersistentVolumes: []core.PersistentVolume{volume("pv1", "20Gi", "manual")},
	}
	got := projectCapacity(snapshot, []change{pvcRow(nil, pvc("data", "10Gi", "manual"))})
	require.Contains(t, (report{Capacity: got}).capacityMarkdown(), "Storage: 1 PVC fit.")
}

func TestStorageMarkdownUsesOneUnitOnMixedComparison(t *testing.T) {
	anywhere := &metav1.LabelSelector{}
	snapshot := cluster.CapacitySnapshot{
		Nodes:                []core.Node{capacityNodeNamed("a", nil, "1")},
		StorageClasses:       []storage.StorageClass{class("fast", "csi.example.com", false)},
		CSIStorageCapacities: []storage.CSIStorageCapacity{csiCapacity("fast", "512Mi", "", anywhere)},
	}
	got := projectCapacity(snapshot, []change{pvcRow(nil, pvc("data", "10Gi", "fast"))})
	md := (report{Capacity: got}).capacityMarkdown()
	require.Contains(t, md, "PVC apps/data requests 10240Mi: CSI storage capacity for StorageClass fast has at most 512Mi available.")
	require.NotContains(t, md, "requests 10Gi")
}

func TestStorageOfflineIsSkipped(t *testing.T) {
	r := report{Live: liveCheck{Status: liveOffline, Reason: "offline mode selected"}}
	require.Contains(t, r.capacityMarkdown(), "Skipped: offline mode selected")
}
