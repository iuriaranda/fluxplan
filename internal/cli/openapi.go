package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	schemakind "github.com/santhosh-tekuri/jsonschema/v6/kind"
	"go.yaml.in/yaml/v4"
	kyaml "sigs.k8s.io/yaml"
)

type openAPIReader func(context.Context, string) ([]byte, error)

// Group documents and their compiled schemas are shared by all objects in one render.
type openAPIValidation struct {
	read   openAPIReader
	paths  map[string]json.RawMessage
	groups map[string]*openAPIGroup
	bytes  int
}

type openAPIGroup struct {
	compiler *jsonschema.Compiler
	kinds    map[string]string
	schemas  map[string]any
}

var errInvalidOpenAPI = errors.New("the cluster returned an invalid OpenAPI document")

func (v *openAPIValidation) document(path string, target any) error {
	ctx, cancel := context.WithTimeout(runContext(), liveProbeTimeout)
	defer cancel()
	data, err := v.read(ctx, path)
	if err != nil {
		return err
	}
	v.bytes += len(data)
	if v.bytes > 128<<20 {
		return errors.New("the cluster OpenAPI schemas are too large")
	}
	if json.Unmarshal(data, target) != nil {
		return errInvalidOpenAPI
	}
	return nil
}

func (v *openAPIValidation) schema(group, version, kind string) (*jsonschema.Schema, error) {
	if v.paths == nil {
		var index struct{ Paths map[string]json.RawMessage }
		if err := v.document("", &index); err != nil {
			return nil, err
		}
		if index.Paths == nil {
			return nil, errInvalidOpenAPI
		}
		v.paths = index.Paths
	}
	path := "api/" + version
	if group != "" {
		path = "apis/" + group + "/" + version
	}
	if _, ok := v.paths[path]; !ok {
		return nil, nil
	}
	g := v.groups[path]
	if g == nil {
		var doc struct {
			Components struct{ Schemas map[string]map[string]any }
		}
		if err := v.document(path, &doc); err != nil {
			return nil, err
		}
		if doc.Components.Schemas == nil {
			return nil, errInvalidOpenAPI
		}
		g = &openAPIGroup{compiler: jsonschema.NewCompiler(), kinds: make(map[string]string)}
		g.compiler.UseLoader(refusingLoader{})
		definitions := map[string]any{}
		for name, node := range doc.Components.Schemas {
			schema, err := convertSchemaNode(node, 0, false)
			if err != nil {
				return nil, errInvalidOpenAPI
			}
			definitions[name] = schema
			gvks, _ := node["x-kubernetes-group-version-kind"].([]any)
			for _, entry := range gvks {
				gvk, _ := entry.(map[string]any)
				k, ok := gvk["kind"].(string)
				if ok && gvk["group"] == group && gvk["version"] == version {
					g.kinds[k] = name
				}
			}
		}
		g.schemas = definitions
		// Keep the component tree intact so fragment references (including recursive
		// ones) resolve in the same document without an external schema loader.
		root := map[string]any{"$schema": crdSchemaDraft, "components": map[string]any{"schemas": definitions}}
		if err := g.compiler.AddResource("group.json", root); err != nil {
			return nil, errInvalidOpenAPI
		}
		v.groups[path] = g
	}
	name, ok := g.kinds[kind]
	if !ok {
		return nil, nil
	}
	schema, err := g.compiler.Compile("group.json#/components/schemas/" + pointerToken(name))
	if err != nil {
		return nil, errInvalidOpenAPI
	}
	return schema, nil
}

func pointerToken(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

// validateLiveSchema returns false when the catalog validator should handle
// the object, including a converted CRD already in its first local location.
func (r *validationReport) validateLiveSchema(openAPI *openAPIValidation, kind, apiVersion string, doc *yaml.Node, raw []byte) bool {
	group, version, ok := strings.Cut(apiVersion, "/")
	if !ok {
		group, version = "", group
	}
	key := schemaKind{group, kind}
	if versions, custom := r.ClusterSchemas.custom[key]; custom {
		if versions[version] {
			return false
		}
	} else {
		if r.OpenAPIUnavailable != "" {
			return false
		}
		schema, err := openAPI.schema(group, version, kind)
		if err != nil {
			r.OpenAPIUnavailable = err.Error()
			return false
		}
		if schema != nil {
			r.validateOpenAPIObject(schema, openAPI.kindSchema(group, version, kind), openAPI.kindDefinitions(group, version), doc, raw)
			return true
		}
		if r.ClusterSchemas.Unavailable != "" {
			return false
		}
	}
	r.Skipped++
	r.missing[key]++
	return true
}

func (v *openAPIValidation) group(group, version string) *openAPIGroup {
	path := "api/" + version
	if group != "" {
		path = "apis/" + group + "/" + version
	}
	return v.groups[path]
}

func (v *openAPIValidation) kindSchema(group, version, kind string) map[string]any {
	g := v.group(group, version)
	if g == nil {
		return nil
	}
	name, ok := g.kinds[kind]
	if !ok {
		return nil
	}
	schema, _ := g.schemas[name].(map[string]any)
	return schema
}

func (v *openAPIValidation) kindDefinitions(group, version string) map[string]any {
	g := v.group(group, version)
	if g == nil {
		return nil
	}
	return g.schemas
}

func (r *validationReport) validateOpenAPIObject(schema *jsonschema.Schema, rawSchema map[string]any, defs map[string]any, doc *yaml.Node, raw []byte) {
	data, err := kyaml.YAMLToJSON(raw)
	if err != nil {
		r.reject(doc, couldNotParse)
		return
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		r.reject(doc, couldNotParse)
		return
	}
	r.Checked++
	instance = rewriteOpenAPINulls(instance, rawSchema, defs)
	if err := schema.Validate(instance); err != nil {
		r.Invalid++
		item := safeResourceIdentity(doc)
		item.Message = "value does not match the cluster OpenAPI schema"
		var failure *jsonschema.ValidationError
		if errors.As(err, &failure) {
			for len(failure.Causes) > 0 {
				failure = failure.Causes[0]
			}
			if t, ok := failure.ErrorKind.(*schemakind.Type); ok {
				item.Message = "got " + t.Got + ", want " + strings.Join(t.Want, " or ")
			}
			for _, token := range failure.InstanceLocation {
				item.Path += "/" + pointerToken(token)
			}
		}
		r.addError(item)
	}
}

func (r *validationReport) openAPINote() string {
	if r.OpenAPIUnavailable == "" {
		return ""
	}
	return "Cluster OpenAPI schemas could not be read: " + r.OpenAPIUnavailable + ". Using the fallback schema catalog.\n"
}
