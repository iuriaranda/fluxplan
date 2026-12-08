package cli

import (
	"cmp"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
)

type edit struct {
	Path   string `json:"path"`
	Change string `json:"change"`
	Old    any    `json:"old"`
	New    any    `json:"new"`

	valueNames [2]string // Sibling names on the old and new sides of a value edit.
}

func strip(value any) any {
	switch value := value.(type) {
	case []any:
		for i, item := range value {
			value[i] = strip(item)
		}
	case map[string]any:
		for key, item := range value {
			switch key {
			case "resourceVersion", "uid", "generation", "creationTimestamp", "managedFields":
				delete(value, key)
				continue
			case "annotations", "labels":
				if attrs, ok := item.(map[string]any); ok {
					for name := range attrs {
						if noisy(name) {
							delete(attrs, name)
						}
					}
					if len(attrs) == 0 {
						delete(value, key)
						continue
					}
				}
			}
			value[key] = strip(item)
		}
	}
	return value
}

func noisy(key string) bool {
	switch key {
	case "helm.sh/chart", "checksum", "app.kubernetes.io/version", "app.kubernetes.io/managed-by",
		"heritage", "chart", "kubectl.kubernetes.io/default-container":
		return true
	}
	return strings.HasPrefix(key, "checksum/") || strings.HasPrefix(key, "checksum.")
}

func edits(before, after any, path string) []edit {
	if reflect.DeepEqual(before, after) {
		return nil
	}
	oldMap, oldOK := before.(map[string]any)
	newMap, newOK := after.(map[string]any)
	if oldOK && newOK {
		prefix := path
		if prefix != "" {
			prefix += "."
		}
		result := mapEdits(oldMap, newMap, func(key string) string { return prefix + key })
		for i := range result {
			if result[i].Path == prefix+"value" {
				result[i].valueNames[0], _ = oldMap["name"].(string)
				result[i].valueNames[1], _ = newMap["name"].(string)
			}
		}
		return result
	}
	if oldNamed, newNamed := namedItems(before), namedItems(after); oldNamed != nil && newNamed != nil {
		return mapEdits(oldNamed, newNamed, func(name string) string { return path + "[name=" + name + "]" })
	}
	if path == "" {
		path = "(root)"
	}
	return []edit{{Path: path, Change: "changed", Old: before, New: after}}
}

func namedItems(value any) map[string]any {
	items, ok := value.([]any)
	if !ok || len(items) == 0 {
		return nil
	}
	named := make(map[string]any, len(items))
	for _, item := range items {
		fields, _ := item.(map[string]any)
		name, _ := fields["name"].(string)
		if name == "" {
			return nil
		}
		named[name] = item
	}
	return named
}

func mapEdits(oldItems, newItems map[string]any, path func(string) string) []edit {
	keys := slices.AppendSeq(slices.Collect(maps.Keys(oldItems)), maps.Keys(newItems))
	slices.Sort(keys)
	var result []edit
	for _, key := range slices.Compact(keys) {
		before, oldOK := oldItems[key]
		after, newOK := newItems[key]
		switch {
		case !oldOK:
			result = append(result, edit{Path: path(key), Change: "added", New: after})
		case !newOK:
			result = append(result, edit{Path: path(key), Change: "removed", Old: before})
		default:
			result = append(result, edits(before, after, path(key))...)
		}
	}
	return result
}

func hint(changes []edit) string {
	var labels []string
	for _, e := range changes {
		label := hintLabel(e)
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	slices.SortFunc(labels, func(a, b string) int {
		return cmp.Or(cmp.Compare(hintRank(a), hintRank(b)), strings.Compare(a, b))
	})
	if len(labels) > 4 {
		return fmt.Sprintf("%s, +%d more", strings.Join(labels[:4], ", "), len(labels)-4)
	}
	return strings.Join(labels, ", ")
}

func hintLabel(e edit) string {
	path := e.Path
	switch {
	case strings.Contains(path, "chart.spec.version"):
		return "chart version"
	case strings.HasSuffix(path, ".image"):
		return shortPath(path)
	case path == "spec.replicas":
		return path
	case strings.HasSuffix(path, ".replicaCount"):
		return "replicaCount"
	case strings.HasPrefix(path, "metadata.labels"):
		return "labels"
	case strings.HasPrefix(path, "metadata.annotations"):
		return "annotations"
	case strings.Contains(path, ".env"):
		return "env"
	case strings.Contains(path, ".resources"):
		return "resources"
	case e.Change != "changed" && strings.HasSuffix(path, "]") && strings.Contains(path, "[name="):
		i := strings.LastIndex(path, "[name=")
		label := e.Change + " " + path[i+6:len(path)-1]
		if path[:i] == "containers" || strings.HasSuffix(path[:i], ".containers") {
			label += " container"
		}
		return label
	default:
		return shortPath(path)
	}
}

func hintRank(label string) int {
	switch {
	case label == "chart version":
		return 0
	case strings.HasSuffix(label, " image"):
		return 1
	case strings.Contains(label, "replica"):
		return 2
	case strings.HasPrefix(label, "added ") || strings.HasPrefix(label, "removed "):
		return 3
	case label == "env":
		return 4
	case label == "resources":
		return 5
	case label == "labels" || label == "annotations":
		return 9
	default:
		return 6
	}
}

func shortPath(path string) string {
	switch {
	case strings.HasSuffix(path, "chart.spec.version"):
		return "chart version"
	case strings.HasSuffix(path, ".image"):
		if i := strings.LastIndex(path, "[name="); i >= 0 {
			name, _, _ := strings.Cut(path[i+6:], "]")
			return name + " image"
		}
		return "image"
	case strings.HasSuffix(path, ".replicaCount"):
		return "replicaCount"
	case path == "spec.replicas":
		return path
	}
	for _, prefix := range []string{"spec.template.spec.", "spec.values.", "spec."} {
		if trimmed, ok := strings.CutPrefix(path, prefix); ok {
			return trimmed
		}
	}
	return path
}
