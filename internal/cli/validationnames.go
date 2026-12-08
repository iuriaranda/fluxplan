package cli

import (
	"strings"

	"github.com/yannh/kubeconform/pkg/resource"
	"go.yaml.in/yaml/v3"
)

const maxMergeDepth = 100

// kubeconformResources returns the resources kubeconform validates for one
// rendered document: the items of a List, or the document itself.
func kubeconformResources(raw []byte) []resource.Resource {
	return (&resource.Resource{Bytes: raw}).Resources()
}

// mappingKeyName returns the string a mapping key stands for, following
// aliases and decoding !!binary keys the way the YAML-to-JSON conversion does.
func mappingKeyName(key *yaml.Node) (string, bool) {
	for depth := 0; key != nil && key.Kind == yaml.AliasNode && depth < maxMergeDepth; depth++ {
		key = key.Alias
	}
	if key == nil || key.Kind != yaml.ScalarNode {
		return "", false
	}
	if key.ShortTag() == "!!binary" {
		var decoded []byte
		if err := key.Decode(&decoded); err != nil {
			return "", false
		}
		return string(decoded), true
	}
	return key.Value, true
}

// hasVariantIdentityKey reports whether a mapping, including mappings merged
// into it with "<<", has a key that matches "kind" or "apiVersion"
// case-insensitively (with Unicode folding, as encoding/json does) but is not
// spelled exactly that way. kubeconform can read such a key instead of the
// exact one.
func hasVariantIdentityKey(node *yaml.Node) bool {
	return scanIdentityKeys(node, 0)
}

func scanIdentityKeys(node *yaml.Node, depth int) bool {
	if node == nil || depth > maxMergeDepth {
		return depth > maxMergeDepth
	}
	if node.Kind == yaml.AliasNode {
		return scanIdentityKeys(node.Alias, depth+1)
	}
	if node.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		if key.ShortTag() == "!!merge" {
			if value.Kind == yaml.SequenceNode {
				for _, merged := range value.Content {
					if scanIdentityKeys(merged, depth+1) {
						return true
					}
				}
			} else if scanIdentityKeys(value, depth+1) {
				return true
			}
			continue
		}
		name, ok := mappingKeyName(key)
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
