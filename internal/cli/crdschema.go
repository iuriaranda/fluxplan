package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// A CustomResourceDefinition carries an OpenAPI v3 schema. kubeconform wants a
// JSON Schema, so each version is converted and written to a private
// directory in the datree catalog layout.

const (
	crdSchemaDraft    = "http://json-schema.org/draft-07/schema#"
	maxCRDSchemaDepth = 100
	maxCRDDetails     = 50
)

var (
	errCRDSchemaInvalid = errors.New("the schema is not valid OpenAPI v3")
	errCRDSchemaDeep    = errors.New("the schema is nested too deeply")

	plainCRDGroup   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	plainCRDKind    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)
	plainCRDVersion = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

// unconvertibleCRD is one CRD version that has no cluster schema. Name and
// Version hold only plain names, and Reason is one of a fixed set.
type unconvertibleCRD struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Reason  string `json:"reason"`
}

// clusterSchemaReport says where the schemas of custom resources came from.
type clusterSchemaReport struct {
	Converted     int                `json:"converted"`
	Unconvertible int                `json:"unconvertible"`
	Details       []unconvertibleCRD `json:"details,omitempty"`
	// Unavailable is the reason the CRDs could not be listed. The pinned
	// catalog is used instead.
	Unavailable string `json:"unavailable,omitempty"`
}

// crdSchemaLocation is the kubeconform location for a directory that
// writeCRDSchemas filled.
func crdSchemaLocation(dir string) string {
	return dir + "/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
}

// convertCRDSchema turns a structural OpenAPI v3 schema into a draft 7 JSON
// Schema. It returns a new tree and leaves its input alone.
func convertCRDSchema(schema map[string]any) (map[string]any, error) {
	out, err := convertSchemaNode(schema, 0)
	if err != nil {
		return nil, err
	}
	out["$schema"] = crdSchemaDraft
	if _, ok := out["type"]; !ok {
		out["type"] = "object"
	}
	return out, nil
}

func convertSchemaNode(node any, depth int) (map[string]any, error) {
	schema, ok := node.(map[string]any)
	if !ok {
		return nil, errCRDSchemaInvalid
	}
	if depth > maxCRDSchemaDepth {
		return nil, errCRDSchemaDeep
	}
	out := make(map[string]any, len(schema))
	intOrString, _ := schema["x-kubernetes-int-or-string"].(bool)
	nullable, _ := schema["nullable"].(bool)
	for key, value := range schema {
		switch key {
		case "nullable":
		case "type":
			if _, ok := value.(string); !ok {
				return nil, errCRDSchemaInvalid
			}
			out[key] = value
		case "properties":
			properties, ok := value.(map[string]any)
			if !ok {
				return nil, errCRDSchemaInvalid
			}
			converted := make(map[string]any, len(properties))
			for name, property := range properties {
				child, err := convertSchemaNode(property, depth+1)
				if err != nil {
					return nil, err
				}
				converted[name] = child
			}
			out[key] = converted
		case "items", "not":
			child, err := convertSchemaNode(value, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = child
		case "additionalProperties":
			if _, ok := value.(bool); ok {
				out[key] = value
				break
			}
			child, err := convertSchemaNode(value, depth+1)
			if err != nil {
				return nil, err
			}
			out[key] = child
		case "allOf", "anyOf", "oneOf":
			list, ok := value.([]any)
			if !ok {
				return nil, errCRDSchemaInvalid
			}
			converted := make([]any, 0, len(list))
			for _, entry := range list {
				child, err := convertSchemaNode(entry, depth+1)
				if err != nil {
					return nil, err
				}
				converted = append(converted, child)
			}
			out[key] = converted
		default:
			// Values such as default and enum are data, not schemas.
			if !strings.HasPrefix(key, "x-kubernetes-") {
				out[key] = value
			}
		}
	}
	if intOrString {
		delete(out, "type")
		if _, ok := out["anyOf"]; !ok {
			out["anyOf"] = []any{map[string]any{"type": "integer"}, map[string]any{"type": "string"}}
		}
		if nullable {
			out["anyOf"] = append(slices.Clone(out["anyOf"].([]any)), map[string]any{"type": "null"})
		}
	} else if kind, ok := out["type"].(string); ok && nullable {
		out["type"] = []any{kind, "null"}
	}
	return out, nil
}

// writeCRDSchemas converts every version of every CRD and writes the schemas
// under dir. A version that cannot be converted is counted and left out.
func writeCRDSchemas(dir string, crds []cluster.CRD) *clusterSchemaReport {
	report := &clusterSchemaReport{}
	skip := func(crd cluster.CRD, version, reason string) {
		report.Unconvertible++
		if len(report.Details) < maxCRDDetails {
			name := crd.Name
			if !plainCRDGroup.MatchString(name) || len(name) > 253 {
				name = "(unnamed)"
			}
			if !plainCRDVersion.MatchString(version) {
				version = "(invalid)"
			}
			report.Details = append(report.Details, unconvertibleCRD{Name: name, Version: version, Reason: reason})
		}
	}
	for _, crd := range crds {
		for _, version := range crd.Versions {
			if len(crd.Group) > 253 || !plainCRDGroup.MatchString(crd.Group) || !plainCRDKind.MatchString(crd.Kind) || !plainCRDVersion.MatchString(version.Name) {
				skip(crd, version.Name, "the group, kind or version is not a plain name")
				continue
			}
			if version.Schema == nil {
				skip(crd, version.Name, "the version declares no schema")
				continue
			}
			converted, err := convertCRDSchema(version.Schema)
			if err != nil {
				skip(crd, version.Name, err.Error())
				continue
			}
			data, err := json.Marshal(converted)
			if err != nil || !compiles(data) {
				skip(crd, version.Name, "the schema does not compile")
				continue
			}
			if err := writeSchemaFile(dir, crd, version.Name, data); err != nil {
				skip(crd, version.Name, "the schema could not be written")
				continue
			}
			report.Converted++
		}
	}
	return report
}

func compiles(data []byte) bool {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return false
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("schema.json", doc); err != nil {
		return false
	}
	_, err = compiler.Compile("schema.json")
	return err == nil
}

func writeSchemaFile(dir string, crd cluster.CRD, version string, data []byte) error {
	groupDir := filepath.Join(dir, crd.Group)
	if err := os.MkdirAll(groupDir, 0o700); err != nil {
		return err
	}
	file := filepath.Join(groupDir, strings.ToLower(crd.Kind)+"_"+version+".json")
	return os.WriteFile(file, data, 0o600)
}

// crdLister reads the CustomResourceDefinitions of the live cluster.
type crdLister interface {
	CustomResourceDefinitions(context.Context) ([]cluster.CRD, error)
}

var crdListTimeout = 60 * time.Second

// clusterSchemaLoader lists the CRDs, converts them into a private temporary
// directory and returns it. When the cluster cannot be read it returns no
// directory, so validation keeps the pinned catalog. cleanup is never nil.
func clusterSchemaLoader(lister crdLister) func() (string, *clusterSchemaReport, func()) {
	return func() (string, *clusterSchemaReport, func()) {
		ctx, cancel := context.WithTimeout(runContext(), crdListTimeout)
		defer cancel()
		noop := func() {}
		crds, err := lister.CustomResourceDefinitions(ctx)
		if err != nil {
			return "", &clusterSchemaReport{Unavailable: sanitize(err.Error(), false)}, noop
		}
		// Tracked, so a signal removes it and a later run sweeps a stale one.
		sweepBaseCopies(os.TempDir())
		dir, err := makeTrackedTempDir("", schemaCachePrefix)
		if err != nil {
			return "", &clusterSchemaReport{Unavailable: "a temporary directory could not be created"}, noop
		}
		return dir, writeCRDSchemas(dir, crds), func() { removeTrackedTempDir(dir) }
	}
}

// clusterSchemaLocations puts the cluster's CRD schemas first. Without explicit
// locations the pinned Kubernetes catalog covers the built-in kinds, and the
// pinned CRD catalog is not used.
func clusterSchemaLocations(dir string, explicit []string) []string {
	if len(explicit) == 0 {
		explicit = []string{kubernetesSchemaLocation()}
	}
	return append([]string{crdSchemaLocation(dir)}, explicit...)
}

// summary is the line under the validation counts. A nil report has none.
func (report *clusterSchemaReport) summary() string {
	switch {
	case report == nil:
		return ""
	case report.Unavailable != "":
		return "Schemas for custom resources come from the pinned catalog: the cluster's CRDs could not be listed: " + plain(report.Unavailable) + ".\n"
	}
	versions := "versions"
	if report.Converted == 1 {
		versions = "version"
	}
	line := fmt.Sprintf("Schemas for custom resources come from the cluster (%d CRD %s)", report.Converted, versions)
	if report.Unconvertible > 0 {
		line += fmt.Sprintf("; %d could not be converted", report.Unconvertible)
	}
	return line + ".\n"
}

// findings lists the CRD versions that have no cluster schema.
func (report *clusterSchemaReport) findings() []string {
	if report == nil {
		return nil
	}
	var lines []string
	for _, item := range report.Details {
		lines = append(lines, fmt.Sprintf("- CRD %s version %s: no cluster schema (%s)\n", inlineCode(item.Name), inlineCode(item.Version), item.Reason))
	}
	return lines
}
