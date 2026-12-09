package cli_test

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// Only a Secret or a ConfigMap with a sops mapping can supply a placeholder.
func TestPlaceholderIgnoresDocumentsOfOtherKinds(t *testing.T) {
	for _, kind := range []string{"Deployment", "Namespace", "ServiceAccount", "secret", "configmap", "SecretList"} {
		t.Run(kind, func(t *testing.T) {
			repo := fixtureRepo(t)
			writePlaceholderFixture(t, repo, "other.yaml", "kind: "+kind+"\nmetadata: {name: cluster-config}\ndata: {HOST: ignored}\nsops: {}\n")
			fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
			code, outputs := runPlaceholder(t, repo, fake)
			require.Equal(t, 1, code)
			require.Contains(t, outputs[2], "`flate test` exited 1.")
			require.NoFileExists(t, fake.supplies+".0")
		})
	}
}

func TestPlaceholderMergesKeysOfDuplicateDocuments(t *testing.T) {
	secret := func(namespace, key string) string {
		return "kind: Secret\nmetadata: {name: cluster-config" + namespace + "}\ndata: {" + key + ": ignored}\nsops: {}\n"
	}
	const exact = ", namespace: flux-system"
	for _, tc := range []struct {
		name, first, second, keys string
		want, absent              []string
	}{
		{"both without a namespace", "", "", "2 keys", []string{"ONE: placeholder", "TWO: placeholder"}, nil},
		{"both in the exact namespace", exact, exact, "2 keys", []string{"ONE: placeholder", "TWO: placeholder"}, nil},
		{"exact namespace wins over a fallback", "", exact, "1 key", []string{"TWO: placeholder"}, []string{"ONE"}},
		{"fallback after an exact namespace is ignored", exact, "", "1 key", []string{"ONE: placeholder"}, []string{"TWO"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fixtureRepo(t)
			writePlaceholderFixture(t, repo, "a.yaml", secret(tc.first, "ONE"))
			writePlaceholderFixture(t, repo, "b.yaml", secret(tc.second, "TWO"))
			fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, flateResult{})
			code, outputs := runPlaceholder(t, repo, fake)
			require.Zero(t, code, outputs[0])
			require.Contains(t, outputs[2], "- Secret `flux-system/cluster-config` ("+tc.keys+")")
			record := readFile(t, fake.supplies+".0")
			for _, want := range tc.want {
				require.Contains(t, record, want)
			}
			for _, absent := range tc.absent {
				require.NotContains(t, record, absent)
			}
		})
	}
}

// Documents of different names merge their keys separately for each reference.
func TestPlaceholderDuplicateMergeKeepsKeysPerReference(t *testing.T) {
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "a.yaml", "kind: Secret\nmetadata: {name: first}\ndata: {A: ignored}\nsops: {}\n")
	writePlaceholderFixture(t, repo, "b.yaml", "kind: Secret\nmetadata: {name: first}\ndata: {B: ignored}\nsops: {}\n")
	writePlaceholderFixture(t, repo, "c.yaml", "kind: Secret\nmetadata: {name: second}\ndata: {C: ignored}\nsops: {}\n")
	blocked := "blocked by flux-system/first (not found), flux-system/second (not found)\n"
	// The fake picks its result by the number of documents in the supply.
	fake := fakePlaceholderFlate(t, repo, blocked, flateResult{}, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	require.Contains(t, outputs[2], "- Secret `flux-system/first` (2 keys)\n- Secret `flux-system/second` (1 key)\n")
}

func TestPlaceholderSuppliesEveryBlockerOnALineInOneRound(t *testing.T) {
	repo := fixtureRepo(t)
	for _, name := range []string{"one", "two", "three"} {
		writePlaceholderFixture(t, repo, name+".yaml", "kind: ConfigMap\nmetadata: {name: "+name+"}\ndata: {HOST: ignored}\nsops: {}\n")
	}
	blocked := "  ⊘  Kustomization  flux-system/components  blocked by flux-system/one (not found), flux-system/three (not found), flux-system/two (not found)\n\n  ✗ 0 passed · 1 blocked   0.0s\n"
	// The fake picks its result by the number of documents in the supply.
	fake := fakePlaceholderFlate(t, repo, blocked, flateResult{}, flateResult{}, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	for _, name := range []string{"one", "two", "three"} {
		require.Contains(t, outputs[2], "- ConfigMap `flux-system/"+name+"` (1 key)")
		require.Contains(t, readFile(t, fake.supplies+".0"), "name: "+name+"\n")
	}
}

func TestPlaceholderBlockerListIgnoresOtherReasons(t *testing.T) {
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "one.yaml", "kind: ConfigMap\nmetadata: {name: one}\ndata: {HOST: ignored}\nsops: {}\n")
	writePlaceholderFixture(t, repo, "app.yaml", "kind: ConfigMap\nmetadata: {name: app}\ndata: {HOST: ignored}\nsops: {}\n")
	blocked := "blocked by flux-system/one (not found), flux-system/app (not ready)\n"
	fake := fakePlaceholderFlate(t, repo, blocked, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake)
	require.Zero(t, code, outputs[0])
	require.Contains(t, outputs[2], "- ConfigMap `flux-system/one` (1 key)")
	require.NotContains(t, outputs[2], "flux-system/app")
}

func TestPlaceholderRoundCapPrintsAFixedMessage(t *testing.T) {
	const stopped = "fluxplan stopped after 5 rounds of placeholder inputs, and flate still reports missing inputs."
	repo := fixtureRepo(t)
	var supplied []flateResult
	for index := range 5 {
		name := "next-" + strconv.Itoa(index)
		writePlaceholderFixture(t, repo, name+".yaml", "kind: ConfigMap\nmetadata: {name: "+name+"}\ndata: {HOST: ignored}\nsops: {}\n")
		supplied = append(supplied, flateResult{stderr: "blocked by flux-system/" + name + " (not found)\n", code: 1})
	}
	fake := fakePlaceholderFlate(t, repo, "blocked by flux-system/start (not found)\n", supplied...)
	writePlaceholderFixture(t, repo, "start.yaml", "kind: ConfigMap\nmetadata: {name: start}\ndata: {HOST: ignored}\nsops: {}\n")
	code, outputs := runPlaceholder(t, repo, fake)
	require.Equal(t, 1, code)
	require.Contains(t, outputs[2], stopped)
	require.Contains(t, outputs[2], "blocked by flux-system/next-4 (not found)")
	require.Contains(t, outputs[2], "`flate test` exited 1.")
}

// A failure that names no further input is flate's own failure, with no note.
func TestPlaceholderFailureWithoutFurtherInputsHasNoRoundCapMessage(t *testing.T) {
	repo := fixtureRepo(t)
	writeClusterConfig(t, repo, "  HOST: ignored\n")
	var supplied []flateResult
	for range 5 {
		supplied = append(supplied, flateResult{stderr: "unrelated failure\n", code: 1})
	}
	fake := fakePlaceholderFlate(t, repo, blockedClusterConfig, supplied...)
	code, outputs := runPlaceholder(t, repo, fake)
	require.Equal(t, 1, code)
	require.NotContains(t, outputs[2], "stopped after")
	require.Contains(t, outputs[2], "unrelated failure")
}

const baseCopyNotice = "⚠️ The base copy could not be made, so fluxplan did not look for placeholder inputs on the base revision.\n"

func placeholderBaseRepo(t *testing.T) string {
	t.Helper()
	repo := fixtureRepo(t)
	writePlaceholderFixture(t, repo, "cluster-config.sops.yaml", "kind: Secret\nmetadata: {name: cluster-config}\ndata: {HOST: ignored}\nsops: {}\n")
	return repo
}

func TestPlaceholderDiffFailureNamesTheSkippedBaseLookup(t *testing.T) {
	repo := placeholderBaseRepo(t)
	fake := fakeFlateSecrets(t, repo, flateResult{stderr: blockedClusterConfig, code: 1}, flateResult{stderr: "boom", code: 1},
		flateResult{stdout: "[]"}, flateResult{stdout: "[]"}, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "no-such-revision")
	require.Equal(t, 1, code, outputs[1])
	for _, markdown := range []string{outputs[0], outputs[2], outputs[3]} {
		require.Contains(t, markdown, "`flate diff` exited 1.\n\n"+baseCopyNotice+"\n```\nboom\n```\n")
	}
}

func TestPlaceholderDiffFailureWithABaseCopyHasNoSkippedLookupNotice(t *testing.T) {
	repo := placeholderBaseRepo(t)
	fake := fakeFlateSecrets(t, repo, flateResult{stderr: blockedClusterConfig, code: 1}, flateResult{stderr: "boom", code: 1},
		flateResult{stdout: "[]"}, flateResult{stdout: "[]"}, flateResult{})
	code, outputs := runPlaceholder(t, repo, fake, "--base", "main")
	require.Equal(t, 1, code, outputs[1])
	require.Contains(t, outputs[2], "`flate diff` exited 1.")
	require.NotContains(t, outputs[2], "base copy could not be made")
}
