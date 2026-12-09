package cli

import (
	"regexp"
	"slices"
	"strings"

	"github.com/yannh/kubeconform/pkg/resource"
	"go.yaml.in/yaml/v4"
)

// kubeconformResources returns the resources kubeconform validates for one
// rendered document: the items of a List, or the document itself.
func kubeconformResources(raw []byte) []resource.Resource {
	return (&resource.Resource{Bytes: raw}).Resources()
}

// mappingKeyName returns the string a mapping key stands for, following
// aliases and decoding !!binary keys the way the YAML-to-JSON conversion does.
func mappingKeyName(key *yaml.Node) (string, bool) {
	if key != nil && key.Kind == yaml.AliasNode {
		// An anchor is never an alias, so one step reaches the scalar.
		key = key.Alias
	}
	if key == nil || key.Kind != yaml.ScalarNode {
		return "", false
	}
	if key.ShortTag() == "!!binary" {
		// Node.Decode only base64-decodes a !!binary scalar into a string.
		var decoded string
		if err := key.Decode(&decoded); err != nil {
			return "", false
		}
		return decoded, true
	}
	return key.Value, true
}

// containsMergeKey reports whether any mapping in the tree has a key that
// yaml tags !!merge. It does not follow aliases, so it takes linear time and
// still sees every merge key, because an anchored node is visited where it is
// written. A quoted "<<" is a !!str and is not a merge key.
// isMergeKey reports whether a mapping key is a merge key as kubeconform's
// yaml v3 reader sees it. yaml v4 tags a plain << with !!merge as v3 does, but
// it keeps the non-specific tag of "! <<" and reads the key as a string, while
// v3 still merges it.
func isMergeKey(key *yaml.Node) bool {
	if key == nil || key.Kind != yaml.ScalarNode {
		return false
	}
	if key.ShortTag() == "!!merge" {
		return true
	}
	return key.Tag == "!" && key.Style == 0 && key.Value == "<<"
}

func containsMergeKey(node *yaml.Node) bool {
	if node == nil || node.Kind == yaml.AliasNode {
		return false
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if isMergeKey(node.Content[i]) {
				return true
			}
		}
	}
	return slices.ContainsFunc(node.Content, containsMergeKey)
}

// hasVariantIdentityKey reports whether a mapping has a key that matches "kind"
// or "apiVersion" case-insensitively (with Unicode folding, as encoding/json
// does) but is not spelled exactly that way. kubeconform can read such a key
// instead of the exact one. Merge keys are rejected before this check runs, so
// it only reads the keys written in the mapping itself.
func hasVariantIdentityKey(node *yaml.Node) bool {
	if node == nil || node.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		name, ok := mappingKeyName(node.Content[i])
		if !ok {
			// A non-scalar key cannot be a JSON object key; kubeconform fails to parse it.
			continue
		}
		if name != "kind" && strings.EqualFold(name, "kind") {
			return true
		}
		if name != "apiVersion" && strings.EqualFold(name, "apiVersion") {
			return true
		}
	}
	return false
}

// kubeconformIdentity returns the kind and apiVersion kubeconform uses for a
// resource. FromStream computes Signature() before validation, which caches it,
// so later lookups return the same case-insensitive reading.
func kubeconformIdentity(raw []byte) (kind, apiVersion string, err error) {
	signature, err := (&resource.Resource{Bytes: raw}).Signature()
	return signature.Kind, signature.Version, err
}

// plainObjectName matches a Kubernetes object name or namespace that is safe
// to repeat in the report: a DNS subdomain.
var plainObjectName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// exactMappingValue returns the value of the one key spelled exactly key in a
// mapping. found is false when the key is missing or appears more than once
// with different values.
func exactMappingValue(node *yaml.Node, key string) (*yaml.Node, bool) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, false
	}
	var found *yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := node.Content[i]
		if k.Kind != yaml.ScalarNode || k.ShortTag() == "!!binary" || k.Value != key {
			continue
		}
		value := node.Content[i+1]
		if found != nil && (found.Kind != value.Kind || found.Value != value.Value || found.Tag != value.Tag) {
			return nil, false
		}
		found = value
	}
	return found, found != nil
}

func exactScalar(node *yaml.Node, key string) string {
	value, ok := exactMappingValue(node, key)
	if !ok || value.Kind != yaml.ScalarNode || value.ShortTag() == "!!binary" {
		return ""
	}
	return value.Value
}

// safeResourceIdentity returns the kind, namespace and name of a rendered
// document, leaving out any part that is not a plain name.
func safeResourceIdentity(doc *yaml.Node) validationError {
	var identity validationError
	if kind := exactScalar(doc, "kind"); plainKind.MatchString(kind) {
		identity.Kind = kind
	}
	if metadata, ok := exactMappingValue(doc, "metadata"); ok {
		if name := exactScalar(metadata, "name"); len(name) <= 253 && plainObjectName.MatchString(name) {
			identity.Name = name
		}
		if namespace := exactScalar(metadata, "namespace"); len(namespace) <= 63 && plainObjectName.MatchString(namespace) {
			identity.Namespace = namespace
		}
	}
	return identity
}
