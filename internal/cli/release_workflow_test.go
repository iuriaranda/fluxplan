package cli_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

func TestReleaseWorkflowRunsOnlyOnVersionTags(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	require.NoError(t, err)
	var workflow struct {
		On          map[string]any `yaml:"on"`
		Permissions map[string]any `yaml:"permissions"`
		Jobs        map[string]struct {
			If          string         `yaml:"if"`
			Permissions map[string]any `yaml:"permissions"`
			Steps       []struct {
				Uses string `yaml:"uses"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(data, &workflow))
	require.ElementsMatch(t, []string{"push", "workflow_dispatch"}, keys(workflow.On))
	for _, name := range []string{"build", "check-main"} {
		require.Equal(t, "github.ref_type == 'tag' && startsWith(github.ref_name, 'v')", workflow.Jobs[name].If)
	}
	push, ok := workflow.On["push"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"v*"}, push["tags"])
	require.NotContains(t, push, "branches")
	require.Equal(t, "read", workflow.Permissions["contents"], "top-level permissions must be read-only")
	require.Equal(t, "read", workflow.Jobs["build"].Permissions["contents"])
	require.Equal(t, "write", workflow.Jobs["publish"].Permissions["contents"])

	pinned := regexp.MustCompile(`@[0-9a-f]{40}$`)
	for name, job := range workflow.Jobs {
		for _, step := range job.Steps {
			if step.Uses != "" {
				require.True(t, pinned.MatchString(step.Uses), "job %s uses an unpinned action: %s", name, step.Uses)
			}
		}
	}
	require.True(t, strings.Contains(string(data), "scripts/release-build.sh"))
}

func TestFinishReleaseRunsOnMerge(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "finish-release.yml"))
	require.NoError(t, err)
	var workflow struct {
		On   map[string]any `yaml:"on"`
		Jobs map[string]struct {
			If string `yaml:"if"`
		} `yaml:"jobs"`
		Env map[string]any `yaml:"env"`
	}
	require.NoError(t, yaml.Unmarshal(data, &workflow))
	require.ElementsMatch(t, []string{"pull_request", "workflow_dispatch"}, keys(workflow.On))
	pullRequest, ok := workflow.On["pull_request"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"main"}, pullRequest["branches"])
	require.Equal(t, []any{"closed"}, pullRequest["types"])
	dispatch, ok := workflow.On["workflow_dispatch"].(map[string]any)
	require.True(t, ok)
	inputs, ok := dispatch["inputs"].(map[string]any)
	require.True(t, ok)
	prNumber, ok := inputs["pull_request_number"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, prNumber["required"])
	require.Contains(t, workflow.Jobs["finish"].If, "github.event.pull_request.merged")
	require.Contains(t, workflow.Jobs["finish"].If, "startsWith(github.head_ref, 'release-')")
	require.Contains(t, workflow.Jobs["finish"].If, "github.event_name == 'workflow_dispatch'")
	require.Contains(t, workflow.Jobs["finish"].If, "refs/heads/main")
	require.Contains(t, fmt.Sprint(workflow.Env["PR"]), "inputs.pull_request_number")
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
