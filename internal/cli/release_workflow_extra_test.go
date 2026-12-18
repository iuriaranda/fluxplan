package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

type releaseJob struct {
	Needs       yaml.Node         `yaml:"needs"`
	Permissions map[string]any    `yaml:"permissions"`
	Steps       []releaseStepBody `yaml:"steps"`
}

type releaseStepBody struct {
	Name string         `yaml:"name"`
	Uses string         `yaml:"uses"`
	Run  string         `yaml:"run"`
	Env  map[string]any `yaml:"env"`
	With map[string]any `yaml:"with"`
}

func (j releaseJob) needs() []string {
	var list []string
	switch j.Needs.Kind {
	case yaml.ScalarNode:
		list = append(list, j.Needs.Value)
	case yaml.SequenceNode:
		for _, n := range j.Needs.Content {
			list = append(list, n.Value)
		}
	}
	return list
}

func loadReleaseJobs(t *testing.T) map[string]releaseJob {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	require.NoError(t, err)
	var workflow struct {
		Jobs map[string]releaseJob `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(data, &workflow))
	return workflow.Jobs
}

func publishStep(t *testing.T, script string) releaseStepBody {
	t.Helper()
	for _, step := range loadReleaseJobs(t)["publish"].Steps {
		if strings.Contains(step.Run, script) {
			return step
		}
	}
	t.Fatalf("no publish step runs %s", script)
	return releaseStepBody{}
}

func TestReleasePublishStepNamesTheRepository(t *testing.T) {
	step := publishStep(t, "scripts/release-publish.sh")
	repo, _ := step.Env["GH_REPO"].(string)
	require.Equal(t, "${{ github.repository }}", repo, "the publish step must set GH_REPO for gh")
}

func TestReleaseSetupGoDisablesCache(t *testing.T) {
	found := false
	for _, job := range loadReleaseJobs(t) {
		for _, step := range job.Steps {
			if strings.HasPrefix(step.Uses, "actions/setup-go@") {
				found = true
				require.Equal(t, false, step.With["cache"])
			}
		}
	}
	require.True(t, found)
}

func TestReleaseChecksTagIsOnMainBeforePublish(t *testing.T) {
	jobs := loadReleaseJobs(t)
	check, ok := jobs["check-main"]
	require.True(t, ok, "a check-main job must exist")
	require.Empty(t, check.needs(), "check-main does not use the build artifact")
	require.ElementsMatch(t, []string{"build", "check-main", "flate-escape"}, jobs["publish-image"].needs())
	require.ElementsMatch(t, []string{"build", "check-main", "publish-image"}, jobs["publish"].needs(), "publish must wait for build and the main check")
	require.Equal(t, "read", check.Permissions["contents"])
	found := false
	for _, step := range check.Steps {
		if strings.Contains(step.Run, "scripts/check-tag-on-main.sh") {
			found = true
		}
	}
	require.True(t, found, "check-main must run scripts/check-tag-on-main.sh")
}

func TestReleasePublishVerifiesChecksumsBeforeCreatingTheRelease(t *testing.T) {
	verify, create := -1, -1
	for i, step := range loadReleaseJobs(t)["publish"].Steps {
		if strings.Contains(step.Run, "scripts/verify-checksums.sh") {
			verify = i
		}
		if strings.Contains(step.Run, "scripts/release-publish.sh") {
			create = i
		}
	}
	require.GreaterOrEqual(t, verify, 0, "publish must verify the checksums")
	require.Greater(t, create, verify, "checksum verification must run before the release is created")
}

func TestReleasePublishChecksOutTheScripts(t *testing.T) {
	for _, step := range loadReleaseJobs(t)["publish"].Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") {
			require.Equal(t, "src", step.With["path"])
			return
		}
	}
	t.Fatal("publish runs scripts from the repository, so it must check it out")
}
