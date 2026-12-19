package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
)

const rolloutKinds = "--only-kinds=PersistentVolumeClaim,Kustomization,HelmRelease,PodDisruptionBudget"

var rolloutLookupLimit int64 = 64 << 20

type rolloutResource struct {
	Kind     string
	Metadata struct {
		Namespace, Name     string
		Labels, Annotations map[string]string
	}
	Spec struct {
		Replicas int
		Template struct {
			Metadata struct{ Labels map[string]string }
		}
		Suspend     bool
		Prune       *bool
		AccessModes []string
		Selector    *labelSelector
	}
}

type rolloutKey struct{ kind, namespace, name string }
type rolloutIndex map[rolloutKey]rolloutResource

func checkRollout(binary, path string, restrictEgress bool, env, supply []string, r *report) {
	var index rolloutIndex
	lookupFailed := false
	rolloutNeeded := slices.ContainsFunc(r.Changes, func(row change) bool {
		return row.workload != nil && (row.Action != changed || hasRolloutTemplateChange(row))
	}) || slices.ContainsFunc(r.rolloutOnly, hasRolloutTemplateChange)
	kinds := rolloutKinds
	if len(r.pdbLosses) > 0 {
		kinds += ",Deployment,StatefulSet"
	}
	if len(r.pdbLosses) > 0 || rolloutNeeded || len(drainCandidates(r)) > 0 {
		var err error
		index, err = listRolloutResources(binary, path, restrictEgress, env, supply, kinds)
		if err != nil {
			lookupFailed = true
			// A lookup that only the drain note needed does not make the rollout partial.
			if rolloutNeeded {
				r.RolloutWarning = "Rollout checks could not read PersistentVolumeClaims and Flux owners: " + err.Error() + "."
				if r.Status == "ok" {
					r.Status = "partial"
				}
			}
		}
	}
	r.analyzeRollout(index)
	r.analyzeDrain(index, lookupFailed)
}

func listRolloutResources(binary, path string, restrictEgress bool, env, supply []string, kinds string) (rolloutIndex, error) {
	cmd := flateCommand(binary, env, restrictEgress, supply, "build", "-p", path, kinds, "-o", "json")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.New("could not start flate")
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.New("could not start flate")
	}
	input := &io.LimitedReader{R: stdout, N: rolloutLookupLimit}
	index, readErr := readRolloutResources(input)
	if input.N == 0 || (readErr != nil && !errors.Is(readErr, io.EOF)) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if input.N == 0 {
			return nil, errors.New("flate output exceeded the lookup limit")
		}
		return nil, errors.New("invalid lookup JSON")
	}
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, fmt.Errorf("flate exited with status %d", exitErr.ExitCode())
		}
		return nil, errors.New("could not finish flate")
	}
	if readErr != nil {
		return nil, errors.New("invalid lookup JSON")
	}
	return index, nil
}

func readRolloutResources(input io.Reader) (rolloutIndex, error) {
	decoder := json.NewDecoder(input)
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if token != json.Delim('[') {
		return nil, errors.New("expected a lookup array")
	}
	index := make(rolloutIndex)
	for decoder.More() {
		var resource rolloutResource
		if err := decoder.Decode(&resource); err != nil {
			return nil, err
		}
		switch resource.Kind {
		case "PersistentVolumeClaim", "Kustomization", "HelmRelease", "PodDisruptionBudget", "Deployment", "StatefulSet":
			index[rolloutKey{resource.Kind, resource.Metadata.Namespace, resource.Metadata.Name}] = resource
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after lookup array")
	}
	return index, nil
}
