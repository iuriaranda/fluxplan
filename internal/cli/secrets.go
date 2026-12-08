package cli

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

var maxBaseBytes int64 = 512 << 20
var maxBaseFiles = 100_000

var errBaseTooLarge = errors.New("base archive exceeds copy limits")

type secretIdentity struct {
	Namespace, Name string
	Owner           owner
}

type secretListError struct{ Reason string }

func (e *secretListError) Error() string { return e.Reason }

func secretDocumentError(index int) error {
	return &secretListError{fmt.Sprintf("document %d (Secret) could not be parsed", index)}
}

func readSecretIdentities(input io.Reader) ([]secretIdentity, error) {
	dec := json.NewDecoder(input)
	token, err := dec.Token()
	if errors.Is(err, io.EOF) {
		return nil, nil
	}
	if err != nil || token != json.Delim('[') {
		return nil, secretDocumentError(1)
	}
	var identities []secretIdentity
	index := 1
	for ; dec.More(); index++ {
		var doc struct {
			APIVersion string
			Kind       string
			Metadata   struct {
				Name, Namespace string
				Labels          map[string]string
			}
		}
		if err := dec.Decode(&doc); err != nil {
			return nil, secretDocumentError(index)
		}
		if doc.Kind == "Secret" && doc.APIVersion == "v1" {
			identities = append(identities, secretIdentity{
				Namespace: doc.Metadata.Namespace, Name: doc.Metadata.Name,
				Owner: secretOwner(doc.Metadata.Labels),
			})
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, secretDocumentError(index)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, secretDocumentError(index)
	}
	return identities, nil
}

func secretOwner(labels map[string]string) owner {
	for _, source := range []struct{ prefix, kind string }{
		{"kustomize.toolkit.fluxcd.io/", "Kustomization"},
		{"helm.toolkit.fluxcd.io/", "HelmRelease"},
	} {
		if name := labels[source.prefix+"name"]; name != "" {
			return owner{Kind: source.kind, Name: name, Namespace: labels[source.prefix+"namespace"]}
		}
	}
	return owner{}
}

func listSecrets(binary, path string, restrictEgress bool, env []string) ([]secretIdentity, error) {
	cmd := flateCommand(binary, env, restrictEgress, "build", "--only-kinds=Secret", "-p", path, "-o", "json")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, &secretListError{"could not start flate"}
	}
	if err := cmd.Start(); err != nil {
		return nil, &secretListError{"could not start flate"}
	}
	identities, err := readSecretIdentities(stdout)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	_, _ = io.Copy(io.Discard, stdout)
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, &secretListError{fmt.Sprintf("flate exited with status %d", exitErr.ExitCode())}
		}
		return nil, &secretListError{"could not finish flate"}
	}
	return identities, nil
}

func renderSecretChanges(binary, path, base string, restrictEgress bool, env []string) ([]change, error) {
	basePath, cleanup, err := extractSecretBase(path, base, env)
	if err != nil {
		return nil, err
	}
	cleanup = sync.OnceFunc(cleanup)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	stop := watchBaseCopy(signals, cleanup, os.Exit)
	defer func() {
		cleanup()
		signal.Stop(signals)
		stop()
	}()
	head, err := listSecrets(binary, path, restrictEgress, env)
	if err != nil {
		return nil, err
	}
	previous, err := listSecrets(binary, basePath, restrictEgress, env)
	if err != nil {
		return nil, err
	}
	rows := secretRows(head, previous, created, "added")
	return append(rows, secretRows(previous, head, deleted, "removed")...), nil
}

func secretRows(side, other []secretIdentity, action action, hint string) []change {
	type key struct{ namespace, name string }
	seen := make(map[key]bool, len(other))
	for _, item := range other {
		seen[key{item.Namespace, item.Name}] = true
	}
	var rows []change
	for _, item := range side {
		id := key{item.Namespace, item.Name}
		if seen[id] {
			continue
		}
		seen[id] = true
		if item.Owner.Kind == "" {
			item.Owner.Kind = "Kustomization"
		}
		rows = append(rows, change{
			Action: action, APIVersion: "v1", Kind: "Secret", Namespace: item.Namespace, Name: item.Name,
			Owner: item.Owner, WhatChanged: hint, Edits: []edit{},
		})
	}
	return rows
}

func extractSecretBase(path, base string, env []string) (string, func(), error) {
	failure := &secretListError{"could not read the base revision"}
	if strings.HasPrefix(base, "-") {
		return "", nil, failure
	}
	git := func(dir string, args ...string) *exec.Cmd {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = flateEnv(env)
		return cmd
	}
	location, err := git(path, "rev-parse", "--show-toplevel", "--show-prefix").Output()
	if err != nil {
		return "", nil, failure
	}
	root, prefix, ok := strings.Cut(strings.TrimSuffix(string(location), "\n"), "\n")
	if !ok || (prefix != "" && !filepath.IsLocal(prefix)) {
		return "", nil, failure
	}
	// The archive may contain Secret values, so keep it outside the checkout
	// even when TMPDIR points into the working tree.
	tempRoot, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", nil, failure
	}
	tempRoot, err = filepath.Abs(tempRoot)
	if err != nil {
		return "", nil, failure
	}
	if rel, err := filepath.Rel(root, tempRoot); err == nil && filepath.IsLocal(rel) {
		tempRoot = filepath.Dir(root)
		if tempRoot == root {
			return "", nil, failure
		}
	}
	sweepBaseCopies(tempRoot)
	dir, err := os.MkdirTemp(tempRoot, baseCopyPrefix)
	if err != nil {
		return "", nil, failure
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	if err := os.Chmod(dir, 0o700); err != nil {
		cleanup()
		return "", nil, failure
	}
	if err := unpackSecretBase(archiveCommand(root, base, env), dir); err != nil {
		cleanup()
		if errors.Is(err, errBaseTooLarge) {
			return "", nil, &secretListError{"the base revision is too large to copy"}
		}
		return "", nil, failure
	}
	// flate resolves Flux paths from the git root, which an archive lacks.
	if err := git(dir, "init", "-q", "--template=").Run(); err != nil {
		cleanup()
		return "", nil, failure
	}
	return filepath.Join(dir, prefix), cleanup, nil
}

func unpackSecretBase(cmd *exec.Cmd, dir string) error {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := extractSecretArchive(tar.NewReader(stdout), dir); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	_, _ = io.Copy(io.Discard, stdout)
	return cmd.Wait()
}

func extractSecretArchive(archive *tar.Reader, dir string) error {
	var files int
	var copied int64
	for {
		entry, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		files++
		if files > maxBaseFiles {
			return errBaseTooLarge
		}
		if !filepath.IsLocal(entry.Name) {
			return errors.New("invalid archive path")
		}
		path := filepath.Join(dir, entry.Name)
		switch entry.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(path, 0o755)
		case tar.TypeReg:
			if entry.Size > maxBaseBytes-copied {
				return errBaseTooLarge
			}
			copied += entry.Size
			err = writeBaseFile(path, archive)
		}
		if err != nil {
			return err
		}
	}
}

func writeBaseFile(path string, body io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(file, body)
	return errors.Join(copyErr, file.Close())
}

func isSecretRow(row change) bool {
	return row.Kind == "Secret" && row.APIVersion == "v1" && len(row.Edits) == 0 && row.manifest == nil
}

func archiveCommand(root, base string, env []string) *exec.Cmd {
	cmd := exec.Command("git", "-C", root, "archive", "--format=tar", "--end-of-options", base)
	cmd.Env = flateEnv(env)
	return cmd
}
