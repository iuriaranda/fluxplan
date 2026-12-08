package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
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

func TestReleasePublishStepNamesTheRepository(t *testing.T) {
	found := false
	for _, step := range loadReleaseJobs(t)["publish"].Steps {
		if !strings.Contains(step.Run, "gh release create") {
			continue
		}
		found = true
		repo, _ := step.Env["GH_REPO"].(string)
		require.True(t, repo == "${{ github.repository }}" || strings.Contains(step.Run, "--repo"),
			"the publish step has no checkout, so it must set GH_REPO or --repo")
	}
	require.True(t, found, "no publish step runs gh release create")
}

func TestReleasePublishMarksPreReleaseTags(t *testing.T) {
	for _, step := range loadReleaseJobs(t)["publish"].Steps {
		if strings.Contains(step.Run, "gh release create") {
			require.Regexp(t, `--prerelease`, step.Run)
			require.Contains(t, step.Run, `"$TAG" == *-*`, "pre-release must depend on a dash in the tag")
			return
		}
	}
	t.Fatal("no publish step runs gh release create")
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
	require.Contains(t, jobs["publish"].needs(), "check-main", "publish must wait for the main check")
	require.Equal(t, "read", check.Permissions["contents"])
	script := ""
	fullHistory := false
	for _, step := range check.Steps {
		script += step.Run + "\n"
		if depth, ok := step.With["fetch-depth"]; ok && depth == 0 {
			fullHistory = true
		}
	}
	require.True(t, fullHistory || strings.Contains(script, "git fetch --no-tags origin main"),
		"the checkout is shallow, so main must be fetched")
	require.Contains(t, script, `git merge-base --is-ancestor "$GITHUB_SHA" origin/main`)
}

func TestReleasePublishVerifiesChecksums(t *testing.T) {
	verify, create := -1, -1
	for i, step := range loadReleaseJobs(t)["publish"].Steps {
		if strings.Contains(step.Run, "sha256sum -c checksums.txt") {
			verify = i
		}
		if strings.Contains(step.Run, "gh release create") {
			create = i
		}
	}
	require.GreaterOrEqual(t, verify, 0, "publish must verify checksums.txt")
	require.Greater(t, create, verify, "checksum verification must run before the release is created")
}
