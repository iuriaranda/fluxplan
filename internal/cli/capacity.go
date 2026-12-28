package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	requests "k8s.io/component-helpers/resource"
	scheduling "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
	"k8s.io/klog/v2"
)

type capacityReport struct {
	Verdict string  `json:"verdict,omitempty"`
	Reason  string  `json:"reason,omitempty"`
	Final   amounts `json:"requests"`
	Pool    amounts `json:"allocatable"`
	Change  amounts `json:"change"`
	// Storage is set when the changes add or grow PersistentVolumeClaims.
	Storage *storageReport `json:"storage,omitempty"`
}
type amounts struct {
	CPU    resource.Quantity `json:"cpu"`
	Memory resource.Quantity `json:"memory"`
}

func resources(r core.ResourceList) amounts {
	return amounts{*r.Cpu(), *r.Memory()}
}

func (a amounts) scaled(n int64) amounts {
	b := amounts{a.CPU, a.Memory}
	b.CPU.Mul(n)
	b.Memory.Mul(n)
	return b
}

func (a *amounts) add(b amounts) {
	a.CPU.Add(b.CPU)
	a.Memory.Add(b.Memory)
}

func (a amounts) fits(b amounts) bool { return a.CPU.Cmp(b.CPU) <= 0 && a.Memory.Cmp(b.Memory) <= 0 }

func podRequests(p *core.Pod) amounts {
	// A render for a newly created namespace may not have API defaults yet.
	for _, containers := range [][]core.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for i := range containers {
			r := &containers[i].Resources
			defaultRequests(r)
		}
	}
	if p.Spec.Resources != nil {
		defaultRequests(p.Spec.Resources)
	}
	return resources(requests.PodRequests(p, requests.PodResourcesOptions{}))
}

func defaultRequests(r *core.ResourceRequirements) {
	for k, v := range r.Limits {
		if _, ok := r.Requests[k]; !ok {
			if r.Requests == nil {
				r.Requests = core.ResourceList{}
			}
			r.Requests[k] = v
		}
	}
}

func eligible(p *core.Pod, n *core.Node) bool {
	if n.Spec.Unschedulable || (p.Spec.NodeName != "" && p.Spec.NodeName != n.Name) {
		return false
	}
	match, err := nodeaffinity.GetRequiredNodeAffinity(p).Match(n)
	if err != nil || !match {
		return false
	}
	_, untolerated := scheduling.FindMatchingUntoleratedTaint(klog.Background(), n.Spec.Taints, p.Spec.Tolerations, func(t *core.Taint) bool {
		return t.Effect == core.TaintEffectNoSchedule || t.Effect == core.TaintEffectNoExecute
	}, false)
	return !untolerated
}

type capacityNode struct {
	node *core.Node
	free amounts
}
type placement struct {
	pod     *core.Pod
	request amounts
	count   int64
	node    string
}

func place(nodes []capacityNode, p placement) bool {
	for i := range nodes {
		if p.count == 0 {
			break
		}
		n := &nodes[i]
		if (p.node != "" && n.node.Name != p.node) || !eligible(p.pod, n.node) {
			continue
		}
		// Batch identical replicas, including zero-request pods and large scale-ups.
		lo, hi := int64(0), p.count
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if p.request.scaled(mid).fits(n.free) {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		n.free.add(p.request.scaled(-lo))
		p.count -= lo
	}
	return p.count == 0
}

type capacityKey struct{ kind, namespace, name string }

func podOwner(p *core.Pod, jobs map[capacityKey]string) capacityKey {
	k := capacityKey{"Pod", p.Namespace, p.Name}
	if ref := metav1.GetControllerOf(p); ref != nil {
		k.kind, k.name = ref.Kind, ref.Name
		if hash := p.Labels["pod-template-hash"]; ref.Kind == "ReplicaSet" && hash != "" && strings.HasSuffix(ref.Name, "-"+hash) {
			k.kind, k.name = "Deployment", strings.TrimSuffix(ref.Name, "-"+hash)
		}
		if parent := jobs[k]; parent != "" {
			k.kind, k.name = "CronJob", parent
		}
	}
	return k
}

func capacityKind(r change) bool {
	return isWorkload(r) || (r.Kind == "Pod" && r.APIVersion == "v1") || ((r.Kind == "Job" || r.Kind == "CronJob") && r.APIVersion == "batch/v1")
}

func checkCapacity(r *report) {
	api := r.Live.client
	if api == nil {
		return
	}
	if r.LiveDiff == nil || len(r.LiveDiff.Failed) > 0 {
		r.Capacity = &capacityReport{Reason: "live comparison incomplete"}
		return
	}
	ctx, cancel := context.WithTimeout(runContext(), liveDiffTimeout)
	defer cancel()
	jobs := slices.ContainsFunc(r.Changes, func(row change) bool { return row.Kind == "CronJob" })
	s, err := api.Capacity(ctx, cluster.CapacityNeeds{Jobs: jobs, Storage: needsStorage(r.Changes)})
	if err != nil {
		r.Capacity = &capacityReport{Reason: err.Error()}
		var denied *cluster.ListError
		if errors.As(err, &denied) && (denied.Kind == cluster.Forbidden || denied.Kind == cluster.Unauthorized) {
			r.Live.Status, r.Live.Reason = liveFailed, err.Error()
			if r.Status == "ok" {
				r.Status = "partial"
			}
		}
		return
	}
	r.Capacity = projectCapacity(s, r.Changes)
}

func decodePod(obj any, kind string) (*core.Pod, int64, error) {
	spec := field(obj, "spec")
	countKey := "replicas"
	suspended := false
	if kind == "CronJob" {
		suspended = field(spec, "suspend") == true
		spec = field(spec, "jobTemplate", "spec")
	}
	if kind == "Job" || kind == "CronJob" {
		countKey = "parallelism"
		suspended = suspended || field(spec, "suspend") == true
	}
	count := int64(1)
	if n := integer(field(spec, countKey)); n != nil {
		count = int64(*n)
	}
	if suspended {
		count = 0
	}
	if kind != "Pod" {
		spec = field(spec, "template", "spec")
	}
	var p core.Pod
	data, err := json.Marshal(spec)
	if err == nil {
		err = json.Unmarshal(data, &p.Spec)
	}
	return &p, count, err
}

// Track free space independently during rollout and after replacement. Both
// phases start with the same bound pods. Only pods replaced in a phase
// release their requests before that phase's placements.
type capacityPhase struct {
	nodes      []capacityNode
	released   map[*core.Pod]bool
	placements []placement
}

func (phase *capacityPhase) release(old []*core.Pod, indices map[string]int) {
	for _, pod := range old {
		if i, ok := indices[pod.Spec.NodeName]; ok {
			phase.nodes[i].free.add(podRequests(pod))
		}
		phase.released[pod] = true
	}
}

// ordered returns the placements with the most constrained pods first: fewest
// eligible nodes, then largest request, then name, so the result does not
// depend on the order of the changes.
func (phase *capacityPhase) ordered() []placement {
	eligibleNodes := func(p placement) int {
		n := 0
		for _, c := range phase.nodes {
			if (p.node == "" || c.node.Name == p.node) && eligible(p.pod, c.node) {
				n++
			}
		}
		return n
	}
	out := slices.Clone(phase.placements)
	slices.SortStableFunc(out, func(a, b placement) int {
		if c := cmp.Compare(eligibleNodes(a), eligibleNodes(b)); c != 0 {
			return c
		}
		if c := b.request.CPU.Cmp(a.request.CPU); c != 0 {
			return c
		}
		if c := b.request.Memory.Cmp(a.request.Memory); c != 0 {
			return c
		}
		if c := cmp.Compare(a.pod.Namespace, b.pod.Namespace); c != 0 {
			return c
		}
		return cmp.Compare(a.pod.Name, b.pod.Name)
	})
	return out
}

func (phase *capacityPhase) fits(pending []*core.Pod) bool {
	for _, pod := range pending {
		if !phase.released[pod] {
			place(phase.nodes, placement{pod, podRequests(pod), 1, ""})
		}
	}
	for _, p := range phase.ordered() {
		if !place(phase.nodes, p) {
			return false
		}
	}
	return true
}

type projection struct {
	report       capacityReport
	peak, steady capacityPhase
	indices      map[string]int
	owners       map[capacityKey][]*core.Pod
	pending      []*core.Pod
}

func projectCapacity(s cluster.CapacitySnapshot, rows []change) *capacityReport {
	q := projection{indices: map[string]int{}, owners: map[capacityKey][]*core.Pod{}}
	q.peak.released = map[*core.Pod]bool{}
	q.steady.released = map[*core.Pod]bool{}
	slices.SortFunc(s.Nodes, func(a, b core.Node) int { return cmp.Compare(a.Name, b.Name) })
	for i := range s.Nodes {
		n := &s.Nodes[i]
		if !slices.ContainsFunc(n.Status.Conditions, func(c core.NodeCondition) bool { return c.Type == core.NodeReady && c.Status == core.ConditionTrue }) {
			continue
		}
		alloc := resources(n.Status.Allocatable)
		q.report.Pool.add(alloc)
		q.indices[n.Name] = len(q.peak.nodes)
		q.peak.nodes = append(q.peak.nodes, capacityNode{n, alloc})
		q.steady.nodes = append(q.steady.nodes, capacityNode{n, alloc.scaled(1)})
	}
	jobs := map[capacityKey]string{}
	for _, job := range s.Jobs {
		if ref := metav1.GetControllerOf(&job); ref != nil && ref.Kind == "CronJob" {
			jobs[capacityKey{"Job", job.Namespace, job.Name}] = ref.Name
		}
	}
	for i := range s.Pods {
		q.observe(&s.Pods[i], jobs)
	}
	before := q.report.Final.scaled(1)
	for _, row := range rows {
		if capacityKind(row) {
			if err := q.apply(row); err != nil {
				return &capacityReport{Reason: "could not read workload requests"}
			}
		}
	}
	q.report.Change = q.report.Final.scaled(1)
	q.report.Change.add(before.scaled(-1))
	if err := q.checkStorage(s, rows); err != nil {
		return &capacityReport{Reason: "could not read PVC requests"}
	}
	q.report.Verdict = "fit"
	if !q.peak.fits(q.pending) || !q.steady.fits(q.pending) || (q.report.Storage != nil && len(q.report.Storage.Unsatisfied) > 0) {
		q.report.Verdict = "no fit"
	}
	return &q.report
}

func (q *projection) observe(p *core.Pod, jobs map[capacityKey]string) {
	if p.Status.Phase != core.PodRunning && p.Status.Phase != core.PodPending || p.Status.Reason == "Evicted" {
		return
	}
	i, bound := q.indices[p.Spec.NodeName]
	if !bound && p.Spec.NodeName != "" {
		return
	}
	request := podRequests(p)
	q.report.Final.add(request)
	k := podOwner(p, jobs)
	q.owners[k] = append(q.owners[k], p)
	if bound {
		q.peak.nodes[i].free.add(request.scaled(-1))
		q.steady.nodes[i].free.add(request.scaled(-1))
	} else {
		q.pending = append(q.pending, p)
	}
}

func (q *projection) apply(row change) error {
	ns := row.Namespace
	if ns == "" {
		ns = metav1.NamespaceDefault
	}
	old := q.owners[capacityKey{row.Kind, ns, row.Name}]
	if row.Action == deleted {
		for _, o := range old {
			q.report.Final.add(podRequests(o).scaled(-1))
		}
		return nil
	}
	pair := row.capacityPair
	if pair == nil {
		return nil
	}
	p, count, err := decodePod(pair.new, row.Kind)
	if err != nil {
		return err
	}
	req := podRequests(p)
	if row.Kind == "CronJob" && pair.old != nil {
		before, _, err := decodePod(pair.old, row.Kind)
		if err != nil {
			return err
		}
		prev := podRequests(before)
		if count == 0 || (prev.CPU.Equal(req.CPU) && prev.Memory.Equal(req.Memory)) {
			return nil
		}
	}
	if row.Kind == "Job" {
		for _, c := range items(field(pair.old, "status", "conditions")) {
			if field(c, "status") == "True" && (field(c, "type") == "Complete" || field(c, "type") == "Failed") {
				count = 0
			}
		}
	}
	var targets []string
	if row.Kind == "DaemonSet" {
		for _, n := range q.peak.nodes {
			if eligible(p, n.node) {
				targets = append(targets, n.node.Name)
			}
		}
		count = int64(len(targets))
	}
	q.report.Final.add(req.scaled(count))
	for _, o := range old {
		q.report.Final.add(podRequests(o).scaled(-1))
	}
	strategy := rolloutWorkload{Kind: row.Kind}
	strategy.describeStrategy(pair.new)
	rolling := len(old) > 0 && count > 0 && row.Action == changed && !reflect.DeepEqual(rolloutTemplate(pair.old), rolloutTemplate(pair.new))
	pl := placement{p, req, count, ""}
	if row.Kind == "DaemonSet" {
		q.daemonPlacements(pl, old, targets, strategy, rolling)
		return nil
	}
	if row.Kind == "Deployment" && rolling {
		surge := resolveLimit(strategy.MaxSurge, int(count), true)
		if strategy.Strategy == "Recreate" || surge > 0 {
			q.steady.release(old, q.indices)
			q.steady.placements = append(q.steady.placements, pl)
			if strategy.Strategy == "Recreate" {
				q.peak.release(old, q.indices)
			} else {
				pl.count = max(0, count-int64(len(old))) + surge
			}
			q.peak.placements = append(q.peak.placements, pl)
			return nil
		}
	}
	pl.count = max(0, count-int64(len(old)))
	q.both(pl)
	if rolling || row.Kind == "CronJob" {
		for _, o := range old[:min(count, int64(len(old)))] {
			replacement := placement{p, req, 1, ""}
			if i, ok := q.indices[o.Spec.NodeName]; ok && eligible(p, q.peak.nodes[i].node) {
				replacement.node = o.Spec.NodeName
				replacement.request = increase(req, podRequests(o))
				if replacement.request.CPU.IsZero() && replacement.request.Memory.IsZero() {
					continue
				}
			} else if o.Spec.NodeName == "" && sameRequests(req, podRequests(o)) {
				continue
			}
			q.both(replacement)
		}
	}
	return nil
}

func (q *projection) both(pl placement) {
	q.peak.placements = append(q.peak.placements, pl)
	q.steady.placements = append(q.steady.placements, pl)
}

func (q *projection) daemonPlacements(pl placement, old []*core.Pod, targets []string, strategy rolloutWorkload, rolling bool) {
	existing := map[string]*core.Pod{}
	for _, o := range old {
		existing[o.Spec.NodeName] = o
	}
	surge := resolveLimit(strategy.MaxSurge, len(targets), true)
	// A DaemonSet can start its first surge on any eligible existing node.
	slices.SortStableFunc(targets, func(a, b string) int {
		afit := pl.request.fits(q.peak.nodes[q.indices[a]].free)
		bfit := pl.request.fits(q.peak.nodes[q.indices[b]].free)
		if afit == bfit {
			return 0
		}
		if afit {
			return -1
		}
		return 1
	})
	for _, name := range targets {
		next := placement{pl.pod, pl.request, 1, name}
		o := existing[name]
		if o == nil {
			q.both(next)
			continue
		}
		if !rolling || strategy.Strategy != "RollingUpdate" {
			continue
		}
		increment := placement{pl.pod, increase(pl.request, podRequests(o)), 1, name}
		q.steady.placements = append(q.steady.placements, increment)
		if surge > 0 {
			q.peak.placements = append(q.peak.placements, next)
			surge--
		} else {
			q.peak.placements = append(q.peak.placements, increment)
		}
	}
}

func sameRequests(a, b amounts) bool {
	return a.CPU.Cmp(b.CPU) == 0 && a.Memory.Cmp(b.Memory) == 0
}

func increase(a, b amounts) amounts {
	d := a.scaled(1)
	d.add(b.scaled(-1))
	if d.CPU.Sign() < 0 {
		d.CPU = resource.Quantity{}
	}
	if d.Memory.Sign() < 0 {
		d.Memory = resource.Quantity{}
	}
	return d
}

func (r report) capacityMarkdown() string {
	const heading = "\n### Capacity\n\n"
	c := r.Capacity
	if c == nil {
		if r.Live.Status == liveOK || r.Live.Status == "" {
			return ""
		}
		reason := r.Live.Reason
		if reason == "" {
			reason = "offline mode"
		}
		return heading + "Skipped: " + plain(reason) + ".\n"
	}
	if c.Reason != "" {
		return heading + "Unavailable: " + plain(c.Reason) + ".\n"
	}
	verdict := c.Verdict
	if verdict == "no fit" {
		verdict = "⚠️ " + verdict
	}
	bar := func(a, b resource.Quantity) string {
		n := 0
		if b.Sign() > 0 {
			n = int(max(0., min(10., 10*a.AsApproximateFloat64()/b.AsApproximateFloat64())))
		}
		return strings.Repeat("█", n) + strings.Repeat("░", 10-n)
	}
	signed := func(q resource.Quantity, text string) string {
		if q.Sign() > 0 {
			return "+" + text
		}
		return text
	}
	usedPercent := func(used, pool resource.Quantity) int {
		if pool.Sign() <= 0 {
			return 0
		}
		return int(100 * used.AsApproximateFloat64() / pool.AsApproximateFloat64())
	}
	changePercent := func(change, pool resource.Quantity) string {
		if pool.Sign() <= 0 {
			return "+0.0%"
		}
		pct := 100 * change.AsApproximateFloat64() / pool.AsApproximateFloat64()
		return fmt.Sprintf("%+.1f%%", pct)
	}
	line := func(label, final, pool, change string, used, total, delta resource.Quantity) string {
		return fmt.Sprintf("%s  [%s] %3d%%\n     %s / %s (%s, %s)",
			label, bar(used, total), usedPercent(used, total), final, pool, signed(delta, change), changePercent(delta, total))
	}
	cpuFinal, cpuPool, cpuChange := formatCPUMilli(c.Final.CPU), formatCPUMilli(c.Pool.CPU), formatCPUMilli(c.Change.CPU)
	memFinal, memPool, memChange := formatMemoryMi(c.Final.Memory, c.Pool.Memory, c.Change.Memory)
	return fmt.Sprintf("%s**%s**\n\n```\n%s\n%s\n```\n%s", heading, verdict,
		line("CPU", cpuFinal, cpuPool, cpuChange, c.Final.CPU, c.Pool.CPU, c.Change.CPU),
		line("Mem", memFinal, memPool, memChange, c.Final.Memory, c.Pool.Memory, c.Change.Memory),
		c.Storage.markdown())
}

func formatCPUMilli(q resource.Quantity) string {
	return fmt.Sprintf("%dm", int64(math.Round(q.AsApproximateFloat64()*1000)))
}

func formatMemoryMi(used, pool, change resource.Quantity) (string, string, string) {
	values := []float64{memoryMebibytes(used), memoryMebibytes(pool), memoryMebibytes(change)}
	decimals := 0
	if memoryRoundingHidesDifference(values) {
		decimals = 1
	}
	return formatMi(values[0], decimals), formatMi(values[1], decimals), formatMi(values[2], decimals)
}

func memoryMebibytes(q resource.Quantity) float64 {
	return q.AsApproximateFloat64() / (1024 * 1024)
}

func formatMi(v float64, decimals int) string {
	if decimals == 0 {
		return fmt.Sprintf("%.0fMi", math.Round(v))
	}
	scale := math.Pow10(decimals)
	return fmt.Sprintf("%.*fMi", decimals, math.Round(v*scale)/scale)
}

func memoryRoundingHidesDifference(values []float64) bool {
	rounded := make([]float64, len(values))
	for i, v := range values {
		rounded[i] = math.Round(v)
		if math.Abs(v) > 1e-9 && rounded[i] == 0 {
			return true
		}
	}
	for i := 0; i < len(values); i++ {
		for j := i + 1; j < len(values); j++ {
			if math.Abs(values[i]-values[j]) > 1e-9 && rounded[i] == rounded[j] {
				return true
			}
		}
	}
	if len(values) >= 2 {
		used, pool := values[0], values[1]
		roundedUsed, roundedPool := rounded[0], rounded[1]
		if (used > pool) != (roundedUsed > roundedPool) || (used < pool) != (roundedUsed < roundedPool) {
			return true
		}
	}
	return false
}
