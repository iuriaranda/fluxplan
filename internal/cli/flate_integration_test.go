//go:build flate

package cli

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFlateStripAttrDefaults(t *testing.T) {
	binary := os.Getenv("FLATE_BIN")
	if binary == "" {
		binary = "flate"
	}
	cmd := exec.CommandContext(t.Context(), binary, "diff", "--help")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{}
	help, err := cmd.Output()
	require.NoError(t, err)
	const review = "a flate upgrade changed its defaults; diffStripAttrs in flate.go must be reviewed"
	match := regexp.MustCompile(`(?m)^\s*--strip-attr\s+[^\n]*\(default \[([^\]]*)\]\)`).FindStringSubmatch(string(help))
	require.Len(t, match, 2, review)
	defaults := strings.Split(match[1], ",")
	require.ElementsMatch(t, []string{"helm.sh/chart", "checksum/", "app.kubernetes.io/version", "chart"}, defaults, review)
	require.ElementsMatch(t, slices.DeleteFunc(defaults, func(attr string) bool { return attr == "checksum/" }), diffStripAttrs, review)
}
