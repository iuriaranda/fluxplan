package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	core "k8s.io/api/core/v1"
	storage "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
)

const (
	defaultClassAnnotation = "storageclass.kubernetes.io/is-default-class"
	noProvisioner          = "kubernetes.io/no-provisioner"
)

// unsatisfiedClaim is a PersistentVolumeClaim that no volume or provisioner can satisfy.
type unsatisfiedClaim struct {
	Namespace string            `json:"namespace"`
	Name      string            `json:"name"`
	Request   resource.Quantity `json:"request"`
	Reason    string            `json:"reason"`
}

type storageReport struct {
	Checked     int                `json:"checked"`
	Unsatisfied []unsatisfiedClaim `json:"unsatisfied,omitempty"`
}

func storageKind(r change) bool {
	return r.Kind == "PersistentVolumeClaim" && r.APIVersion == "v1"
}

// needsStorage reports whether the changes can add or grow a claim, so that
// the storage objects are read only when they matter.
func needsStorage(rows []change) bool {
	return slices.ContainsFunc(rows, func(r change) bool {
		if r.Action == deleted || r.capacityPair == nil {
			return false
		}
		return storageKind(r) || (r.Kind == "StatefulSet" && len(items(field(r.capacityPair.new, "spec", "volumeClaimTemplates"))) > 0)
	})
}

// claimNeed is a claim the changes create or grow. A resize carries the
// growth in request and the live claim's class.
type claimNeed struct {
	claim  core.PersistentVolumeClaim
	resize bool
}

func (n claimNeed) request() resource.Quantity {
	return n.claim.Spec.Resources.Requests[core.ResourceStorage]
}

func decodeClaim(obj any) (core.PersistentVolumeClaim, error) {
	var c core.PersistentVolumeClaim
	data, err := json.Marshal(obj)
	if err == nil {
		err = json.Unmarshal(data, &c)
	}
	return c, err
}

func claimKey(namespace, name string) string { return namespace + "/" + name }

// claimNeeds lists the claims that the changed PVCs and StatefulSet volume
// claim templates add or grow. A claim that already exists live is not new
// unless its request grows and it is bound, which is a resize.
func claimNeeds(rows []change, live map[string]*core.PersistentVolumeClaim) ([]claimNeed, error) {
	var needs []claimNeed
	for _, row := range rows {
		if row.Action == deleted || row.capacityPair == nil {
			continue
		}
		ns := row.Namespace
		if ns == "" {
			ns = metav1.NamespaceDefault
		}
		pair := row.capacityPair
		switch {
		case storageKind(row):
			c, err := decodeClaim(pair.new)
			if err != nil {
				return nil, err
			}
			c.Namespace = ns
			need := claimNeed{claim: c}
			if pair.old != nil {
				before, err := decodeClaim(pair.old)
				if err != nil {
					return nil, err
				}
				was, now := before.Spec.Resources.Requests[core.ResourceStorage], c.Spec.Resources.Requests[core.ResourceStorage]
				existing := live[claimKey(ns, c.Name)]
				switch {
				case existing != nil && existing.Spec.VolumeName != "":
					if now.Cmp(was) <= 0 {
						continue
					}
					c.Spec.StorageClassName = existing.Spec.StorageClassName
					need = claimNeed{claim: c, resize: true}
				case existing == nil:
					// Not live yet, so it is a new claim.
				case now.Cmp(was) == 0 && fieldsEqual(before.Spec, c.Spec):
					continue
				}
			}
			needs = append(needs, need)
		case row.Kind == "StatefulSet":
			templates := items(field(pair.new, "spec", "volumeClaimTemplates"))
			if len(templates) == 0 {
				continue
			}
			_, replicas, err := decodePod(pair.new, "StatefulSet")
			if err != nil {
				return nil, err
			}
			for _, tmpl := range templates {
				c, err := decodeClaim(tmpl)
				if err != nil {
					return nil, err
				}
				for i := range replicas {
					name := fmt.Sprintf("%s-%s-%d", c.Name, row.Name, i)
					if live[claimKey(ns, name)] != nil {
						continue
					}
					claim := *c.DeepCopy()
					claim.Name, claim.Namespace = name, ns
					needs = append(needs, claimNeed{claim: claim})
				}
			}
		}
	}
	return needs, nil
}

func fieldsEqual(a, b core.PersistentVolumeClaimSpec) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// capacityPool is what a CSI driver reports for one storage class and topology.
type capacityPool struct {
	// total is nil when the driver reports only a maximum volume size.
	total *resource.Quantity
	// largest bounds one volume.
	largest *resource.Quantity
}

func (p capacityPool) fits(r resource.Quantity) bool {
	return (p.total == nil || p.total.Cmp(r) >= 0) && (p.largest == nil || p.largest.Cmp(r) >= 0)
}

func (p capacityPool) bound() resource.Quantity {
	switch {
	case p.total == nil:
		return *p.largest
	case p.largest == nil || p.total.Cmp(*p.largest) < 0:
		return *p.total
	}
	return *p.largest
}

type storageState struct {
	classes map[string]*storage.StorageClass
	// defaultClass is the class a claim without one gets.
	defaultClass string
	volumes      []core.PersistentVolume
	used         map[string]bool
	reported     map[string]bool
	pools        map[string][]*capacityPool
	nodes        []*core.Node
}

func newStorageState(s cluster.CapacitySnapshot, nodes []*core.Node) *storageState {
	st := &storageState{classes: map[string]*storage.StorageClass{}, used: map[string]bool{}, reported: map[string]bool{}, pools: map[string][]*capacityPool{}, nodes: nodes}
	for i := range s.StorageClasses {
		c := &s.StorageClasses[i]
		st.classes[c.Name] = c
	}
	for _, name := range sortedKeys(st.classes) {
		if st.classes[name].Annotations[defaultClassAnnotation] == "true" {
			st.defaultClass = name
			break
		}
	}
	st.volumes = slices.Clone(s.PersistentVolumes)
	slices.SortStableFunc(st.volumes, func(a, b core.PersistentVolume) int {
		ca, cb := a.Spec.Capacity[core.ResourceStorage], b.Spec.Capacity[core.ResourceStorage]
		if d := ca.Cmp(cb); d != 0 {
			return d
		}
		return cmp.Compare(a.Name, b.Name)
	})
	for i := range s.CSIStorageCapacities {
		c := &s.CSIStorageCapacities[i]
		st.reported[c.StorageClassName] = true
		if c.Capacity == nil && c.MaximumVolumeSize == nil {
			continue
		}
		if !st.topologyHasNode(c.NodeTopology) {
			continue
		}
		pool := &capacityPool{total: c.Capacity, largest: c.MaximumVolumeSize}
		if pool.total != nil {
			total := *pool.total
			pool.total = &total
		}
		st.pools[c.StorageClassName] = append(st.pools[c.StorageClassName], pool)
	}
	return st
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// topologyHasNode reports whether a Ready node is in the reported topology.
// A capacity object without a topology selector matches no node.
func (st *storageState) topologyHasNode(sel *metav1.LabelSelector) bool {
	if sel == nil {
		return false
	}
	selector, err := metav1.LabelSelectorAsSelector(sel)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(st.nodes, func(n *core.Node) bool { return selector.Matches(labels.Set(n.Labels)) })
}

func (st *storageState) className(c *core.PersistentVolumeClaim) string {
	if c.Spec.StorageClassName != nil {
		return *c.Spec.StorageClassName
	}
	return st.defaultClass
}

func (st *storageState) matchVolume(c *core.PersistentVolumeClaim, class string, request resource.Quantity) bool {
	mode := func(m *core.PersistentVolumeMode) core.PersistentVolumeMode {
		if m == nil {
			return core.PersistentVolumeFilesystem
		}
		return *m
	}
	var selector labels.Selector
	if c.Spec.Selector != nil {
		var err error
		if selector, err = metav1.LabelSelectorAsSelector(c.Spec.Selector); err != nil {
			return false
		}
	}
	for i := range st.volumes {
		pv := &st.volumes[i]
		capacity := pv.Spec.Capacity[core.ResourceStorage]
		switch {
		case st.used[pv.Name], pv.Status.Phase != core.VolumeAvailable && pv.Status.Phase != "":
		case c.Spec.VolumeName != "" && c.Spec.VolumeName != pv.Name:
		case pv.Spec.ClaimRef != nil && (pv.Spec.ClaimRef.Namespace != c.Namespace || pv.Spec.ClaimRef.Name != c.Name):
		case pv.Spec.StorageClassName != class, capacity.Cmp(request) < 0:
		case mode(pv.Spec.VolumeMode) != mode(c.Spec.VolumeMode):
		case !containsModes(pv.Spec.AccessModes, c.Spec.AccessModes):
		case selector != nil && !selector.Matches(labels.Set(pv.Labels)):
		case !st.volumeReachable(pv):
		default:
			st.used[pv.Name] = true
			return true
		}
	}
	return false
}

func containsModes(have, want []core.PersistentVolumeAccessMode) bool {
	for _, m := range want {
		if !slices.Contains(have, m) {
			return false
		}
	}
	return true
}

func (st *storageState) volumeReachable(pv *core.PersistentVolume) bool {
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return true
	}
	selector, err := nodeaffinity.NewNodeSelector(pv.Spec.NodeAffinity.Required)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(st.nodes, selector.Match)
}

// provision reserves request from a CSI driver's reported capacity. A class
// that no CSIStorageCapacity names is not reported, and the driver is trusted.
func (st *storageState) provision(class string, request resource.Quantity) (string, bool) {
	if !st.reported[class] {
		return "", true
	}
	var largest *resource.Quantity
	for _, pool := range st.pools[class] {
		if pool.fits(request) {
			if pool.total != nil {
				pool.total.Sub(request)
			}
			return "", true
		}
		if b := pool.bound(); largest == nil || b.Cmp(*largest) > 0 {
			largest = &b
		}
	}
	if largest == nil {
		return fmt.Sprintf("CSI storage capacity for StorageClass %s is not available on any Ready node", class), false
	}
	return fmt.Sprintf("CSI storage capacity for StorageClass %s has at most %s available", class, largest.String()), false
}

func (st *storageState) check(need claimNeed) (string, bool) {
	c := &need.claim
	request := need.request()
	if need.resize {
		class := st.className(c)
		sc := st.classes[class]
		if sc == nil || sc.AllowVolumeExpansion == nil || !*sc.AllowVolumeExpansion {
			return fmt.Sprintf("StorageClass %q does not allow volume expansion", class), false
		}
		return "", true
	}
	class := st.className(c)
	if st.matchVolume(c, class, request) {
		return "", true
	}
	sc := st.classes[class]
	switch {
	case class == "":
		return "no available PersistentVolume matches and the claim has no StorageClass", false
	case sc == nil:
		return fmt.Sprintf("no available PersistentVolume matches and StorageClass %q does not exist", class), false
	case sc.Provisioner == noProvisioner || c.Spec.Selector != nil || c.Spec.VolumeName != "":
		return fmt.Sprintf("no available PersistentVolume of StorageClass %q matches", class), false
	}
	return st.provision(class, request)
}

func (q *projection) checkStorage(s cluster.CapacitySnapshot, rows []change) error {
	if !needsStorage(rows) {
		return nil
	}
	live := map[string]*core.PersistentVolumeClaim{}
	for i := range s.PersistentVolumeClaims {
		c := &s.PersistentVolumeClaims[i]
		live[claimKey(c.Namespace, c.Name)] = c
	}
	needs, err := claimNeeds(rows, live)
	if err != nil || len(needs) == 0 {
		return err
	}
	var ready []*core.Node
	for _, n := range q.peak.nodes {
		ready = append(ready, n.node)
	}
	st := newStorageState(s, ready)
	// Largest first, so a big claim is not left with the leftovers.
	slices.SortStableFunc(needs, func(a, b claimNeed) int {
		ra, rb := a.request(), b.request()
		if c := rb.Cmp(ra); c != 0 {
			return c
		}
		return cmp.Compare(claimKey(a.claim.Namespace, a.claim.Name), claimKey(b.claim.Namespace, b.claim.Name))
	})
	q.report.Storage = &storageReport{Checked: len(needs)}
	for _, need := range needs {
		if reason, ok := st.check(need); !ok {
			q.report.Storage.Unsatisfied = append(q.report.Storage.Unsatisfied, unsatisfiedClaim{need.claim.Namespace, need.claim.Name, need.request(), reason})
		}
	}
	return nil
}

func (r *storageReport) markdown() string {
	if r == nil {
		return ""
	}
	if len(r.Unsatisfied) == 0 {
		return fmt.Sprintf("\nStorage: %d PVC%s fit.\n", r.Checked, plural(r.Checked))
	}
	var b strings.Builder
	b.WriteString("\nStorage:\n")
	for _, c := range r.Unsatisfied {
		request, reason := formatStorageComparison(c.Request, c.Reason)
		fmt.Fprintf(&b, "- ⚠️ PVC %s requests %s: %s.\n", plain(claimKey(c.Namespace, c.Name)), request, plain(reason))
	}
	return b.String()
}

// formatStorageComparison keeps a claim request and a reported capacity on one
// unit when the canonical Kubernetes strings would mix suffixes.
func formatStorageComparison(request resource.Quantity, reason string) (string, string) {
	const marker = " has at most "
	i := strings.Index(reason, marker)
	if i < 0 {
		return request.String(), reason
	}
	rest := reason[i+len(marker):]
	const suffix = " available"
	if !strings.HasSuffix(rest, suffix) {
		return request.String(), reason
	}
	available, err := resource.ParseQuantity(strings.TrimSuffix(rest, suffix))
	if err != nil || quantitySuffix(request.String()) == quantitySuffix(available.String()) {
		return request.String(), reason
	}
	reqText, availText, _ := formatMemoryMi(request, available, available)
	return reqText, reason[:i+len(marker)] + availText + suffix
}

func quantitySuffix(s string) string {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		i++
	}
	return s[i:]
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
