package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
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
}

func (o owner) label() string {
	return strings.TrimSpace(o.Kind + " " + resourceName(o.Namespace, o.Name))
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

type change struct {
	Action      action `json:"action"`
	APIVersion  string `json:"apiVersion"`
	Kind        string `json:"kind"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	Owner       owner  `json:"owner"`
	WhatChanged string `json:"whatChanged"`
	Edits       []edit `json:"edits"`
	manifest    any
}

type report struct {
	Status     string     `json:"status"`
	Base       string     `json:"base"`
	Changes    []change   `json:"changes"`
	Suppressed []withheld `json:"suppressed"`
}

func readDiff(raw []byte, r *report) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return errors.New("empty diff")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	docs := []flateDiff{{}}
	switch raw[0] {
	case '[':
		if err := decoder.Decode(&docs); err != nil {
			return err
		}
	case '{':
		if err := decoder.Decode(&docs[0]); err != nil {
			return err
		}
	default:
		return errors.New("expected a diff object or array")
	}
	if !json.Valid(raw) {
		return errors.New("invalid diff JSON")
	}
	for _, doc := range docs {
		for _, item := range doc.Changes {
			if item.Kind == "Secret" && item.APIVersion == "v1" {
				continue
			}
			row := change{
				APIVersion: item.APIVersion, Kind: item.Kind, Namespace: item.Namespace, Name: item.Name,
				Owner: item.Parent, Edits: []edit{},
			}
			if row.Owner.Kind == "" {
				row.Owner.Kind = "Kustomization"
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
					continue
				}
				row.WhatChanged = hint(row.Edits)
			default:
				return errors.New("unknown diff status")
			}
			r.Changes = append(r.Changes, row)
		}
		r.Suppressed = append(r.Suppressed, doc.Suppressed...)
	}
	order := map[action]int{changed: 0, created: 1, deleted: 2}
	slices.SortStableFunc(r.Changes, func(a, b change) int {
		return cmp.Or(
			cmp.Compare(ownerRank(a.Owner), ownerRank(b.Owner)),
			cmp.Compare(a.Owner.label(), b.Owner.label()),
			cmp.Compare(order[a.Action], order[b.Action]),
			cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name),
		)
	})
	return nil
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
