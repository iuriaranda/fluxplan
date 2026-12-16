package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

type inputRef struct {
	Namespace string `yaml:"namespace"`
	Name      string `yaml:"name"`
}

type discardValue struct{}

func (*discardValue) UnmarshalYAML(*yaml.Node) error { return nil }

type placeholderInput struct {
	Kind           string
	Metadata       inputRef
	Keys           map[string]string
	exactNamespace bool
}

// flate lists every blocker of a Kustomization on one line:
// "blocked by ns/one (not found), ns/two (not found)".
var (
	blockedLine  = regexp.MustCompile(`blocked by ([^\r\n]*)`)
	blockedInput = regexp.MustCompile(`([^/\s,]+)/([^/\s,]+) \(not found\)`)
)

func findPlaceholderInputs(path string, output []byte, seen map[inputRef]bool) []placeholderInput {
	var refs []inputRef
	local := make(map[inputRef]bool)
	for _, line := range blockedLine.FindAllSubmatch(output, -1) {
		for _, match := range blockedInput.FindAllSubmatch(line[1], -1) {
			ref := inputRef{string(match[1]), string(match[2])}
			if !seen[ref] && !local[ref] {
				refs = append(refs, ref)
				local[ref] = true
			}
		}
	}
	return lookupPlaceholderInputs(path, refs)
}

func lookupPlaceholderInputs(path string, refs []inputRef) []placeholderInput {
	if len(refs) == 0 {
		return nil
	}

	matches := make(map[inputRef][]placeholderInput)
	_ = filepath.WalkDir(path, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() && entry.Name() == ".git" {
			return filepath.SkipDir
		}
		ext := filepath.Ext(file)
		if !entry.Type().IsRegular() || (ext != ".yaml" && ext != ".yml") {
			return nil
		}
		for _, input := range readPlaceholderFile(file, refs) {
			ref := input.Metadata
			// A document that matches several references shares one map across
			// them; copy it so each reference owns its keys. Not observable
			// today, so no test: merges into a shared fallback map are the same
			// for each reference, and an exact match replaces it.
			input.Keys = maps.Clone(input.Keys)
			index := slices.IndexFunc(matches[ref], func(existing placeholderInput) bool { return existing.Kind == input.Kind })
			switch {
			case index < 0:
				matches[ref] = append(matches[ref], input)
			case input.exactNamespace && !matches[ref][index].exactNamespace:
				matches[ref][index] = input
			case input.exactNamespace == matches[ref][index].exactNamespace:
				// Documents with the same name and kind share their key names.
				maps.Copy(matches[ref][index].Keys, input.Keys)
			}
		}
		return nil
	})
	var inputs []placeholderInput
	for _, ref := range refs {
		inputs = append(inputs, matches[ref]...)
	}
	return inputs
}

func readPlaceholderFile(path string, refs []inputRef) []placeholderInput {
	const maxSize = 1 << 20
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSize {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	decoder := yaml.NewDecoder(io.LimitReader(file, maxSize+1))
	var inputs []placeholderInput
	for {
		var doc yaml.Node
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return inputs
		}
		if err != nil {
			return nil
		}
		inputs = append(inputs, matchPlaceholderDocument(&doc, refs)...)
	}
}

func matchPlaceholderDocument(doc *yaml.Node, refs []inputRef) []placeholderInput {
	var header struct {
		Kind     string
		Metadata inputRef
		SOPS     yaml.Node
	}
	if err := doc.Decode(&header); err != nil || header.SOPS.Kind != yaml.MappingNode || (header.Kind != "Secret" && header.Kind != "ConfigMap") {
		return nil
	}
	var inputs []placeholderInput
	for _, ref := range refs {
		if header.Metadata.Name == ref.Name && (header.Metadata.Namespace == "" || header.Metadata.Namespace == ref.Namespace) {
			inputs = append(inputs, placeholderInput{Kind: header.Kind, Metadata: ref, exactNamespace: header.Metadata.Namespace == ref.Namespace})
		}
	}
	if len(inputs) == 0 {
		return nil
	}
	keys, err := readPlaceholderKeys(doc, header.Kind)
	if err != nil {
		return nil
	}
	for i := range inputs {
		inputs[i].Keys = keys
	}
	return inputs
}

func readPlaceholderKeys(doc *yaml.Node, kind string) (map[string]string, error) {
	var data, extra map[string]discardValue
	if kind == "Secret" {
		var fields struct {
			Data       map[string]discardValue
			StringData map[string]discardValue `yaml:"stringData"`
		}
		if err := doc.Decode(&fields); err != nil {
			return nil, err
		}
		data, extra = fields.Data, fields.StringData
	} else {
		var fields struct {
			Data       map[string]discardValue
			BinaryData map[string]discardValue `yaml:"binaryData"`
		}
		if err := doc.Decode(&fields); err != nil {
			return nil, err
		}
		data, extra = fields.Data, fields.BinaryData
	}
	keys := make(map[string]string)
	for key := range data {
		keys[key] = "placeholder"
	}
	for key := range extra {
		keys[key] = "placeholder"
	}
	return keys, nil
}

func writePlaceholderSupply(path string, inputs []placeholderInput) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	encoder := yaml.NewEncoder(file)
	for _, input := range inputs {
		field := "data"
		if input.Kind == "Secret" {
			field = "stringData"
		}
		doc := map[string]any{"apiVersion": "v1", "kind": input.Kind, "metadata": input.Metadata, field: input.Keys}
		if err := encoder.Encode(doc); err != nil {
			return err
		}
	}
	return errors.Join(encoder.Close(), file.Close())
}

type placeholderRef struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Keys      int    `json:"keys"`
}

func (input placeholderInput) reference() placeholderRef {
	return placeholderRef{input.Kind, input.Metadata.Namespace, input.Metadata.Name, len(input.Keys)}
}

func writePlaceholderReport(out *strings.Builder, refs []placeholderRef) {
	if len(refs) == 0 {
		return
	}
	out.WriteString("### Placeholder inputs\n\nThese inputs could not be read, so each key was rendered as \"placeholder\". Values behind a placeholder are not shown, and changes to them are not reported.\n\n")
	for _, ref := range refs {
		noun := "keys"
		if ref.Keys == 1 {
			noun = "key"
		}
		fmt.Fprintf(out, "- %s %s (%d %s)\n", plain(ref.Kind), inlineCode(resourceName(ref.Namespace, ref.Name)), ref.Keys, noun)
	}
	out.WriteByte('\n')
}

func placeholderTempDir(path string) (string, error) {
	root, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	// A checkout has a .git directory or, for a worktree, a .git file.
	for dir := root; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			root = dir
			break
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return privateTempDir(root, placeholderPrefix)
}

func privateTempDir(root, pattern string) (string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	tempRoot, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", err
	}
	tempRoot, err = filepath.Abs(tempRoot)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(root, tempRoot); err == nil && filepath.IsLocal(rel) {
		tempRoot = filepath.Dir(root)
		if tempRoot == root {
			return "", errors.New("no temporary directory outside the checkout")
		}
	}
	sweepBaseCopies(tempRoot)
	return makeTrackedTempDir(tempRoot, pattern)
}

var kubernetesKey = regexp.MustCompile(`^[-._a-zA-Z0-9]+$`)

func (input placeholderInput) validKeys() bool {
	for key := range input.Keys {
		if len(key) > 253 || key == "." || strings.HasPrefix(key, "..") || !kubernetesKey.MatchString(key) {
			return false
		}
	}
	return true
}

type placeholderError struct{ message string }

func (err *placeholderError) Error() string { return err.message }

type placeholderSupply struct {
	checkoutPath string
	files        []string
	inputs       []placeholderInput
	seen         map[inputRef]bool
}

func (supply *placeholderSupply) cleanup() {
	for _, file := range supply.files {
		removeTrackedTempDir(filepath.Dir(file))
	}
}

func (supply *placeholderSupply) test(binary, path string, restrictEgress bool, env []string, result *report) ([]byte, error) {
	const maxRetries = 5
	// An existing supply can hide a missing reference on the other revision.
	// Look up those refs there too, so its keys are available on both sides.
	var refs []inputRef
	for _, input := range supply.inputs {
		if !slices.Contains(refs, input.Metadata) {
			refs = append(refs, input.Metadata)
		}
	}
	supply.seen = make(map[inputRef]bool)
	if err := supply.extend(lookupPlaceholderInputs(path, refs), result); err != nil {
		return nil, err
	}
	for round := 0; ; round++ {
		output, err := flateCommand(binary, env, restrictEgress, supply.files, "test", "-p", path).CombinedOutput()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return output, err
		}
		next := findPlaceholderInputs(path, output, supply.seen)
		if len(next) == 0 {
			return output, err
		}
		if round == maxRetries {
			stopped := fmt.Sprintf("fluxplan stopped after %d rounds of placeholder inputs, and flate still reports missing inputs.\n\n", maxRetries)
			return append([]byte(stopped), output...), err
		}
		if err := supply.extend(next, result); err != nil {
			return nil, err
		}
	}
}

func (supply *placeholderSupply) extend(next []placeholderInput, result *report) error {
	if len(next) == 0 {
		return nil
	}
	for _, input := range next {
		if !input.validKeys() {
			name := inlineCode(resourceName(input.Metadata.Namespace, input.Metadata.Name))
			return &placeholderError{fmt.Sprintf("The placeholder input for %s could not be created because one of its keys is not a valid Kubernetes key.", name)}
		}
	}

	const writeFailure = "The temporary placeholder supply file could not be created."
	if len(supply.files) == 0 {
		dir, err := placeholderTempDir(supply.checkoutPath)
		if err != nil {
			return &placeholderError{writeFailure}
		}
		supply.files = []string{filepath.Join(dir, "supply.yaml")}
	}
	for _, input := range next {
		index := slices.IndexFunc(supply.inputs, func(existing placeholderInput) bool {
			return existing.Kind == input.Kind && existing.Metadata == input.Metadata
		})
		if index < 0 {
			input.Keys = maps.Clone(input.Keys)
			supply.inputs = append(supply.inputs, input)
		} else {
			maps.Copy(supply.inputs[index].Keys, input.Keys)
		}
		supply.seen[input.Metadata] = true
	}
	if err := writePlaceholderSupply(supply.files[0], supply.inputs); err != nil {
		return &placeholderError{writeFailure}
	}
	result.Placeholders = result.Placeholders[:0]
	for _, input := range supply.inputs {
		result.Placeholders = append(result.Placeholders, input.reference())
	}
	return nil
}
