package cli_test

import (
	"os"
	"path/filepath"
	"regexp"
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
	ID   string         `yaml:"id"`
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

func loadReleaseJobs(t *testing.T, workflowFile string) map[string]releaseJob {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", workflowFile))
	require.NoError(t, err)
	var workflow struct {
		Jobs map[string]releaseJob `yaml:"jobs"`
	}
	require.NoError(t, yaml.Unmarshal(data, &workflow))
	return workflow.Jobs
}

func publishStep(t *testing.T, script string) releaseStepBody {
	t.Helper()
	for _, step := range loadReleaseJobs(t, "release.yml")["publish"].Steps {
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

func TestCandidatePublishesImageIndex(t *testing.T) {
	jobs := loadReleaseJobs(t, "release-candidate.yml")
	require.Equal(t, []string{"flate-escape"}, jobs["publish-image"].needs())
	for _, step := range jobs["publish-image"].Steps {
		if step.ID != "publish" {
			continue
		}
		require.NotContains(t, step.Run, "docker manifest create")
		require.NotContains(t, step.Run, "index .RepoDigests 0")
		require.Contains(t, step.Run, `pushed_ref=$(docker inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$ref" | grep -m1 "^${IMAGE}@sha256:")`)
		require.Contains(t, step.Run, `[[ "$pushed_ref" =~ ^${IMAGE}@sha256:[0-9a-f]{64}$ ]]`)
		require.Contains(t, step.Run, `refs+=("$pushed_ref")`)
		require.Contains(t, step.Run, `docker buildx imagetools create --metadata-file "$metadata" --tag "$IMAGE:$VERSION-rc.1" "${refs[@]}"`)
		require.Contains(t, step.Run, `digest=$(jq -er '."containerimage.descriptor".digest' "$metadata")`)
		require.Contains(t, step.Run, `[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]`)
		require.Contains(t, step.Run, `echo "digest=$digest" >> "$GITHUB_OUTPUT"`)
		return
	}
	t.Fatal("publish-image job is missing the publish step")
}

func TestReleaseSetupGoDisablesCache(t *testing.T) {
	found := false
	for _, job := range loadReleaseJobs(t, "release.yml") {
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
	jobs := loadReleaseJobs(t, "release.yml")
	check, ok := jobs["check-main"]
	require.True(t, ok, "a check-main job must exist")
	require.Empty(t, check.needs(), "check-main does not use the build artifact")
	require.NotContains(t, jobs, "publish-image")
	require.NotContains(t, jobs, "flate-escape")
	require.Equal(t, []string{"check-main"}, jobs["sign-image"].needs())
	require.ElementsMatch(t, []string{"build", "check-main", "sign-image", "attest"}, jobs["publish"].needs(), "publish must wait for build, the main check, image signing, and attestation")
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
	for i, step := range loadReleaseJobs(t, "release.yml")["publish"].Steps {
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
	for _, step := range loadReleaseJobs(t, "release.yml")["publish"].Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout@") {
			require.Equal(t, "src", step.With["path"])
			return
		}
	}
	t.Fatal("publish runs scripts from the repository, so it must check it out")
}

func TestReleaseAttestsBuildProvenance(t *testing.T) {
	jobs := loadReleaseJobs(t, "release.yml")
	attest, ok := jobs["attest"]
	require.True(t, ok, "an attest job must exist")
	require.ElementsMatch(t, []string{"build", "check-main"}, attest.needs(), "attest must wait for build and the main check")
	require.Equal(t, map[string]any{
		"id-token":     "write",
		"attestations": "write",
		"contents":     "read",
	}, attest.Permissions, "attest must have exactly id-token: write, attestations: write, and contents: read")

	for name, job := range jobs {
		if job.Permissions["contents"] == "write" {
			require.Equal(t, "publish", name, "contents: write must stay on the publish job only")
		}
	}

	pinned := regexp.MustCompile(`^actions/attest-build-provenance@[0-9a-f]{40}$`)
	downloaded := false
	attested := false
	for _, step := range attest.Steps {
		if strings.HasPrefix(step.Uses, "actions/download-artifact@") && step.With["name"] == "release" {
			downloaded = true
		}
		if strings.HasPrefix(step.Uses, "actions/attest-build-provenance@") {
			attested = true
			require.True(t, pinned.MatchString(step.Uses), "attestation step must pin actions/attest-build-provenance to a 40-char commit SHA: %s", step.Uses)
			subjectPath, _ := step.With["subject-path"].(string)
			require.Contains(t, subjectPath, "fluxplan_*.tar.gz", "attestation must cover the release archives")
			require.Contains(t, subjectPath, "checksums.txt", "attestation must cover checksums.txt")
		}
	}
	require.True(t, downloaded, "attest must download the release artifact")
	require.True(t, attested, "attest must run actions/attest-build-provenance")
}

func TestTagChecksPinBeforeSigningExistingDigest(t *testing.T) {
	job := loadReleaseJobs(t, "release.yml")["sign-image"]
	var script strings.Builder
	for _, step := range job.Steps {
		script.WriteString(step.Run)
	}
	body := script.String()
	resolve := strings.Index(body, `scripts/image-digest.sh "$image:$GITHUB_REF_NAME"`)
	check := strings.Index(body, `scripts/release-pin.py check "$GITHUB_REF_NAME" "$digest"`)
	sign := strings.Index(body, `cosign sign --yes "$image@$digest"`)
	require.GreaterOrEqual(t, resolve, 0)
	require.Greater(t, check, resolve)
	require.Greater(t, sign, check)
	require.Greater(t, strings.Index(body, "scripts/check-action-digest.py"), sign)
}

func TestReleaseFeedbackOrder(t *testing.T) {
	finish, err := os.ReadFile(filepath.Join("..", "..", "scripts", "finish-release.sh"))
	require.NoError(t, err)
	start := strings.Index(string(finish), "bash scripts/release-feedback.sh started")
	require.GreaterOrEqual(t, start, 0)
	require.Greater(t, strings.Index(string(finish), "docker buildx imagetools create"), start)
	require.NotContains(t, string(finish), `"$api/pulls/$PR/merge"`)

	job := loadReleaseJobs(t, "release.yml")["publish"]
	require.Equal(t, "write", job.Permissions["pull-requests"])
	create, update, cleanup := -1, -1, -1
	for i, step := range job.Steps {
		if strings.Contains(step.Run, "scripts/release-publish.sh") {
			create = i
		}
		if strings.Contains(step.Run, "scripts/release-feedback.sh published") {
			update = i
		}
		if step.ID == "cleanup" {
			cleanup = i
		}
	}
	require.GreaterOrEqual(t, create, 0)
	require.Greater(t, update, create)
	require.Greater(t, cleanup, update)
}
