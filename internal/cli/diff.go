package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
)

// diffReadError describes why flate's diff output could not be read with a
// fixed reason. Decoder errors quote characters of the input, which may hold
// rendered values, so Reason never repeats them.
type diffReadError struct {
	Reason string
	err    error
}

func (e *diffReadError) Error() string { return e.Reason }
func (e *diffReadError) Unwrap() error { return e.err }

const (
	reasonEmpty      = "empty diff"
	reasonShape      = "expected a diff object or array"
	reasonInvalid    = "invalid diff JSON"
	reasonStatus     = "unknown diff status"
	reasonChanges    = "the changes field is not a list"
	reasonSuppressed = "the suppressed field is not a list"
)

type action string

const (
	created action = "created"
	changed action = "changed"
	deleted action = "deleted"
)

type owner struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	// Approximate marks a HelmRelease whose live diff cannot be exact.
	Approximate bool `json:"approximate,omitempty"`
}

func (o owner) label() string {
	return strings.TrimSpace(o.Kind + " " + resourceName(o.Namespace, o.Name))
}

// heading is the owner as the summary and the drill-down show it.
func (o owner) heading() string {
	if o.Approximate {
		return o.label() + " (approximate)"
	}
	return o.label()
}

type withheld struct {
	Parent owner  `json:"parent"`
	Side   string `json:"side"`
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

type flateChange struct {
	Parent     owner
	APIVersion string
	Kind       string
	Namespace  string
	Name       string
	Status     string
	Old        any
	New        any
}

type flateDiff struct {
	Changes    []flateChange
	Suppressed []withheld
}

// Where a row comes from: the live diff against the cluster, or the
// comparison with the base revision.
const (
	sourceLive = "live"
	sourceBase = "base"
)

type change struct {
	Source      string `json:"source"`
	Action      action `json:"action"`
	APIVersion  string `json:"apiVersion"`
	Kind        string `json:"kind"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	Owner       owner  `json:"owner"`
	WhatChanged string `json:"whatChanged"`
	Edits       []edit `json:"edits"`
	manifest    any
	workload    *workloadPair
	// identityOnly is a row known by identity alone, as an inventory entry is.
	identityOnly bool

	// Live manifests used for capacity, including standalone Pods and batch workloads.
	capacityPair *workloadPair
}

type report struct {
	Status     string     `json:"status"`
	Live       liveCheck  `json:"live"`
	Base       string     `json:"base"`
	Changes    []change   `json:"changes"`
	Suppressed []withheld `json:"suppressed"`

	Capacity       *capacityReport   `json:"capacity,omitempty"`
	Placeholders   []placeholderRef  `json:"placeholders,omitempty"`
	Rollout        *rolloutReport    `json:"rollout,omitempty"`
	RolloutWarning string            `json:"rolloutWarning,omitempty"`
	Drain          *drainReport      `json:"drainSafety,omitempty"`
	SecretWarning  string            `json:"secretWarning,omitempty"`
	Validation     *validationReport `json:"validation,omitempty"`
	LiveDiff       *liveDiffReport   `json:"liveDiff,omitempty"`

	// LiveDiffWarning says why the live diff could not be computed.
	LiveDiffWarning string `json:"liveDiffWarning,omitempty"`

	// Rows filtered from the displayed diff can still have rollout findings.
	rolloutOnly []change
	pdbLosses   []pdbLoss

	// liveSectionWritten records that renderReport already wrote the
	// "Live checks" section, so a failed-render report can add it once.
	liveSectionWritten bool
}

func readDiff(raw []byte, r *report) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return &diffReadError{Reason: reasonEmpty}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	docs := []flateDiff{{}}
	switch raw[0] {
	case '[':
		if err := decoder.Decode(&docs); err != nil {
			return &diffReadError{Reason: fieldReason(err), err: err}
		}
	case '{':
		if err := decoder.Decode(&docs[0]); err != nil {
			return &diffReadError{Reason: fieldReason(err), err: err}
		}
	default:
		return &diffReadError{Reason: reasonShape}
	}
	if !json.Valid(raw) {
		return &diffReadError{Reason: reasonInvalid}
	}
	for _, doc := range docs {
		for _, item := range doc.Changes {
			if item.Kind == "Secret" && item.APIVersion == "v1" {
				continue
			}
			row := change{
				Source:     sourceBase,
				APIVersion: item.APIVersion, Kind: item.Kind, Namespace: item.Namespace, Name: item.Name,
				Owner: item.Parent, Edits: []edit{},
			}
			if row.Owner.Kind == "" {
				row.Owner.Kind = "Kustomization"
			}
			if item.Kind == "PodDisruptionBudget" {
				old := field(item.Old, "spec", "selector")
				if old != nil && (item.Status == "removed" || !reflect.DeepEqual(old, field(item.New, "spec", "selector"))) {
					data, err := json.Marshal(old)
					var selector labelSelector
					if err == nil && json.Unmarshal(data, &selector) == nil {
						r.pdbLosses = append(r.pdbLosses, pdbLoss{item.Namespace, selector, item.Status == "removed"})
					}
				}
			}
			if isWorkload(row) {
				row.workload = &workloadPair{cloneObject(item.Old), cloneObject(item.New)}
			}
			switch item.Status {
			case "added":
				row.Action, row.WhatChanged, row.manifest = created, "added", strip(item.New)
			case "removed":
				row.Action, row.WhatChanged, row.manifest = deleted, "removed", strip(item.Old)
			case "changed", "":
				row.Action = changed
				row.Edits = edits(strip(item.Old), strip(item.New), "")
				if len(row.Edits) == 0 {
					if row.workload != nil {
						r.rolloutOnly = append(r.rolloutOnly, row)
					}
					continue
				}
				row.WhatChanged = hint(row.Edits)
			default:
				return &diffReadError{Reason: reasonStatus}
			}
			r.Changes = append(r.Changes, row)
		}
		r.Suppressed = append(r.Suppressed, doc.Suppressed...)
	}
	sortChanges(r)
	return nil
}

func sortChanges(r *report) {
	order := map[action]int{changed: 0, created: 1, deleted: 2}
	slices.SortStableFunc(r.Changes, func(a, b change) int {
		return cmp.Or(
			cmp.Compare(ownerRank(a.Owner), ownerRank(b.Owner)),
			cmp.Compare(a.Owner.label(), b.Owner.label()),
			cmp.Compare(order[a.Action], order[b.Action]),
			cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name),
		)
	})
}

func resourceName(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}

func ownerRank(o owner) int {
	if o.Kind == "Kustomization" {
		return 0
	}
	return 1
}

// fieldReason names the list field a type error points at, from the decoder's
// field path rather than the input. Any other decoder error is reported as
// invalid JSON.
func fieldReason(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		field := typeErr.Field
		if at := strings.LastIndex(field, "."); at >= 0 {
			field = field[at+1:]
		}
		switch field {
		case "changes":
			return reasonChanges
		case "suppressed":
			return reasonSuppressed
		}
	}
	return reasonInvalid
}
