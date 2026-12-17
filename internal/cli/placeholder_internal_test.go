package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
	sigsyaml "sigs.k8s.io/yaml"
)

// The supply file holds key names for inputs that were hidden, so only its
// owner may read it.
func TestPlaceholderSupplyFileIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "supply.yaml")
	require.NoError(t, writePlaceholderSupply(path, []placeholderInput{{Kind: "Secret", Metadata: inputRef{"flux-system", "cluster-config"}, Keys: map[string]string{"HOST": "placeholder"}}}))
	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestPlaceholderKeyCount(t *testing.T) {
	var out strings.Builder
	writePlaceholderReport(&out, []placeholderRef{{"Secret", "ns", "none", 0}, {"Secret", "ns", "one", 1}, {"Secret", "ns", "two", 2}})
	require.Equal(t, "### Placeholder inputs\n\nThese inputs could not be read, so each key was rendered as \"placeholder\". Values behind a placeholder are not shown, and changes to them are not reported.\n\n"+
		"- Secret `ns/none` (0 keys)\n- Secret `ns/one` (1 key)\n- Secret `ns/two` (2 keys)\n\n", out.String())
}

// A "<<" key written as a plain scalar is a merge key to the YAML 1.1 readers
// that flate and kubeconform use. The encoder must quote it, so the supply
// file reads back with the key as written.
func TestPlaceholderSupplyKeepsAMergeLookingKeyAsAString(t *testing.T) {
	path := filepath.Join(t.TempDir(), "supply.yaml")
	require.NoError(t, writePlaceholderSupply(path, []placeholderInput{{Kind: "Secret", Metadata: inputRef{"flux-system", "cluster-config"}, Keys: map[string]string{"<<": "placeholder"}}}))
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(raw), "\"<<\": placeholder")

	var doc struct{ StringData map[string]string }
	require.NoError(t, sigsyaml.Unmarshal(raw, &doc), "sigs.k8s.io/yaml (YAML v2) treated the key as a merge")
	require.Equal(t, map[string]string{"<<": "placeholder"}, doc.StringData)

	var node yaml.Node
	require.NoError(t, yaml.Unmarshal(raw, &node))
	require.False(t, containsMergeKey(&node), "the supply file has a merge key")
}
