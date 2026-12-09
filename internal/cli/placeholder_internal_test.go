package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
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
