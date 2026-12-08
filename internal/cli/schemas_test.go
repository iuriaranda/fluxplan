package cli

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSchemaPinsAreVisibleToRenovate(t *testing.T) {
	config, err := os.ReadFile("../../renovate.json5")
	require.NoError(t, err)
	var renovate struct {
		CustomManagers []struct {
			CustomType                string
			ManagerFilePatterns       []string
			MatchStrings              []string
			AutoReplaceStringTemplate string
		}
	}
	// The config uses JSON syntax with optional whole-line comments and trailing commas.
	config = regexp.MustCompile(`(?m)^\s*//[^\n]*\n`).ReplaceAll(config, nil)
	config = regexp.MustCompile(`,(\s*[}\]])`).ReplaceAll(config, []byte("$1"))
	require.NoError(t, json.Unmarshal(config, &renovate))
	source, err := os.ReadFile("schemas.go")
	require.NoError(t, err)
	type pin struct{ branch, digest string }
	found := map[string]pin{}
	for _, manager := range renovate.CustomManagers {
		for _, pattern := range manager.ManagerFilePatterns {
			if manager.CustomType != "regex" || !regexp.MustCompile(strings.Trim(pattern, "/")).MatchString("internal/cli/schemas.go") {
				continue
			}
			require.Contains(t, manager.AutoReplaceStringTemplate, "{{newDigest}}")
			for _, match := range manager.MatchStrings {
				re := regexp.MustCompile(match)
				for _, fields := range re.FindAllStringSubmatch(string(source), -1) {
					require.Equal(t, "git-refs", fields[re.SubexpIndex("datasource")])
					name := fields[re.SubexpIndex("packageName")]
					require.NotContains(t, found, name)
					found[name] = pin{fields[re.SubexpIndex("currentValue")], fields[re.SubexpIndex("currentDigest")]}
				}
			}
		}
	}
	require.Equal(t, map[string]pin{
		"https://github.com/yannh/kubernetes-json-schema": {"master", kubernetesSchemaCommit},
		"https://github.com/datreeio/CRDs-catalog":        {"main", crdSchemaCommit},
	}, found)
}

func TestDefaultSchemaLocations(t *testing.T) {
	require.Equal(t, []string{
		"https://raw.githubusercontent.com/yannh/kubernetes-json-schema/" + kubernetesSchemaCommit + "/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json",
		"https://raw.githubusercontent.com/datreeio/CRDs-catalog/" + crdSchemaCommit + "/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json",
	}, defaultSchemaLocations())
}
