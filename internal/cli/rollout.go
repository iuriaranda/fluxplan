package cli

import (
	"cmp"
	"maps"
	"reflect"
	"slices"
	"strings"
)

const (
	rolloutCommentLimit = 20
	rolloutFullLimit    = 200
)

type workloadPair struct{ old, new any }

type rolloutReport struct {
	Summary   rolloutSummary    `json:"summary"`
	Workloads []rolloutWorkload `json:"workloads"`
}

type rolloutSummary struct {
	Rolls           int `json:"rolls"`
	New             int `json:"new"`
	Deleted         int `json:"deleted"`
	TemplateChanged int `json:"templateChanged"`
	Warnings        int `json:"warnings"`
}

type rolloutWorkload struct {
	Action         string           `json:"action"`
	Kind           string           `json:"kind"`
	Namespace      string           `json:"namespace"`
	Name           string           `json:"name"`
	Owner          string           `json:"owner,omitempty"`
	Strategy       string           `json:"strategy,omitempty"`
	Replicas       *int             `json:"replicas,omitempty"`
	MaxSurge       string           `json:"maxSurge,omitempty"`
	MaxUnavailable string           `json:"maxUnavailable,omitempty"`
	Partition      *int             `json:"partition,omitempty"`
	Warnings       []rolloutWarning `json:"warnings,omitempty"`
}

func isWorkload(row change) bool {
	if !strings.HasPrefix(row.APIVersion, "apps/") {
		return false
	}
	switch row.Kind {
	case "Deployment", "StatefulSet", "DaemonSet":
		return true
	default:
		return false
	}
}

func cloneObject(value any) any {
	switch value := value.(type) {
	case map[string]any:
		cloned := make(map[string]any, len(value))
		for key, child := range value {
			cloned[key] = cloneObject(child)
		}
		return cloned
	case []any:
		cloned := make([]any, len(value))
		for i, child := range value {
			cloned[i] = cloneObject(child)
		}
		return cloned
	default:
		return value
	}
}

func field(value any, path ...string) any {
	for _, key := range path {
		object, _ := value.(map[string]any)
		value = object[key]
	}
	return value
}

func hasRolloutTemplateChange(row change) bool {
	return row.Action == changed && row.workload != nil &&
		!reflect.DeepEqual(rolloutTemplate(row.workload.old), rolloutTemplate(row.workload.new))
}

func (r *report) analyzeRollout(index rolloutIndex) {
	rollout := &rolloutReport{Workloads: []rolloutWorkload{}}
	for _, rows := range [][]change{r.Changes, r.rolloutOnly} {
		for _, row := range rows {
			if row.workload == nil {
				continue
			}
			verdict := "rolls"
			switch row.Action {
			case created:
				verdict = "new"
				rollout.Summary.New++
			case changed:
				if !hasRolloutTemplateChange(row) {
					continue
				}
			case deleted:
				verdict = "deleted"
				rollout.Summary.Deleted++
			}
			workload := rolloutWorkload{Action: verdict, Kind: row.Kind, Namespace: row.Namespace, Name: row.Name}
			if row.Owner.Name != "" {
				workload.Owner = row.Owner.label()
			}
			object := row.workload.new
			if row.Action == deleted {
				object = row.workload.old
			}
			if verdict == "rolls" || row.Kind != "Deployment" {
				workload.describeStrategy(object)
			}
			if verdict == "rolls" {
				if workload.Strategy == "OnDelete" || workload.partitionHoldsAllPods() {
					workload.Action = "template-changed"
					rollout.Summary.TemplateChanged++
				} else {
					rollout.Summary.Rolls++
					workload.checkDowntime()
					workload.checkSurge(object, index)
				}
			}
			if row.Action != deleted {
				workload.checkHeldBack(row.Owner, object, index)
			}
			rollout.Summary.Warnings += len(workload.Warnings)
			rollout.Workloads = append(rollout.Workloads, workload)
		}
	}
	if len(rollout.Workloads) > 0 || r.RolloutWarning != "" {
		slices.SortStableFunc(rollout.Workloads, func(a, b rolloutWorkload) int {
			return cmp.Or(cmp.Compare(min(len(b.Warnings), 1), min(len(a.Warnings), 1)), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
		})
		rollout.Workloads = rollout.Workloads[:min(rolloutFullLimit, len(rollout.Workloads))]
		r.Rollout = rollout
	}
}

func rolloutTemplate(value any) any {
	template := field(value, "spec", "template")
	metadata, ok := field(template, "metadata").(map[string]any)
	if ok {
		template := maps.Clone(template.(map[string]any))
		metadata := maps.Clone(metadata)
		for _, key := range []string{"resourceVersion", "uid", "generation", "creationTimestamp", "managedFields"} {
			delete(metadata, key)
		}
		if len(metadata) == 0 {
			delete(template, "metadata")
		} else {
			template["metadata"] = metadata
		}
		return template
	}
	return template
}
