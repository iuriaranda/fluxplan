package cli

import (
	"encoding/json"
	"strings"

	kyaml "sigs.k8s.io/yaml"
)

const maxNullRewriteDepth = 100

// rewriteRenderedNulls treats an explicit null as unset when the schema does
// not allow null. Kubernetes accepts those nulls as omitted fields. A field
// whose schema already allows null is left unchanged.
func rewriteRenderedNulls(raw []byte, schema map[string]any) ([]byte, bool) {
	if schema == nil {
		return raw, false
	}
	data, err := kyaml.YAMLToJSON(raw)
	if err != nil {
		return raw, false
	}
	var instance any
	if err := json.Unmarshal(data, &instance); err != nil {
		return raw, false
	}
	defs := schemaDefinitions(schema)
	rewritten := rewriteNulls(instance, schema, defs, 0)
	out, err := json.Marshal(rewritten)
	if err != nil {
		return raw, false
	}
	return out, true
}

func rewriteOpenAPINulls(instance any, schema map[string]any, defs map[string]any) any {
	if schema == nil {
		return instance
	}
	return rewriteNulls(instance, schema, defs, 0)
}

func schemaDefinitions(schema map[string]any) map[string]any {
	if schema == nil {
		return nil
	}
	if components, ok := schema["components"].(map[string]any); ok {
		if defs, ok := components["schemas"].(map[string]any); ok {
			return defs
		}
	}
	if defs, ok := schema["definitions"].(map[string]any); ok {
		return defs
	}
	return nil
}

func rewriteNulls(instance any, schema map[string]any, defs map[string]any, depth int) any {
	if depth > maxNullRewriteDepth || schema == nil {
		return instance
	}
	resolved := resolveSchema(schema, defs, depth)
	switch value := instance.(type) {
	case map[string]any:
		for key, child := range value {
			field := fieldSchema(resolved, key)
			if child == nil {
				if field != nil && schemaAllowsNull(field, defs, depth+1) {
					continue
				}
				if resolved.required[key] {
					continue
				}
				if field != nil && schemaIsObject(field, defs, depth+1) {
					value[key] = map[string]any{}
					continue
				}
				delete(value, key)
				continue
			}
			if field != nil {
				value[key] = rewriteNulls(child, field, defs, depth+1)
			}
		}
		return value
	case []any:
		if resolved.items == nil {
			return value
		}
		for i, child := range value {
			if child != nil {
				value[i] = rewriteNulls(child, resolved.items, defs, depth+1)
			}
		}
		return value
	default:
		return instance
	}
}

type resolvedJSONSchema struct {
	properties map[string]map[string]any
	required   map[string]bool
	items      map[string]any
	additional map[string]any
}

func resolveSchema(schema map[string]any, defs map[string]any, depth int) resolvedJSONSchema {
	out := resolvedJSONSchema{properties: map[string]map[string]any{}, required: map[string]bool{}}
	mergeResolved(&out, schema, defs, depth)
	return out
}

func mergeResolved(out *resolvedJSONSchema, schema map[string]any, defs map[string]any, depth int) {
	if schema == nil || depth > maxNullRewriteDepth {
		return
	}
	if ref, _ := schema["$ref"].(string); ref != "" {
		mergeResolved(out, lookupRef(ref, defs), defs, depth+1)
	}
	if props, ok := schema["properties"].(map[string]any); ok {
		for name, raw := range props {
			if child, ok := raw.(map[string]any); ok {
				out.properties[name] = child
			}
		}
	}
	switch required := schema["required"].(type) {
	case []any:
		for _, item := range required {
			if name, ok := item.(string); ok {
				out.required[name] = true
			}
		}
	case []string:
		for _, name := range required {
			out.required[name] = true
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		out.items = items
	}
	if additional, ok := schema["additionalProperties"].(map[string]any); ok {
		out.additional = additional
	}
	if list, ok := schema["allOf"].([]any); ok {
		for _, entry := range list {
			if child, ok := entry.(map[string]any); ok {
				mergeResolved(out, child, defs, depth+1)
			}
		}
	}
}

func fieldSchema(resolved resolvedJSONSchema, key string) map[string]any {
	if field, ok := resolved.properties[key]; ok {
		return field
	}
	return resolved.additional
}

func lookupRef(ref string, defs map[string]any) map[string]any {
	if defs == nil {
		return nil
	}
	name := ref
	for _, prefix := range []string{"#/components/schemas/", "#/definitions/"} {
		if trimmed, ok := strings.CutPrefix(ref, prefix); ok {
			name = trimmed
			break
		}
	}
	name = strings.ReplaceAll(strings.ReplaceAll(name, "~1", "/"), "~0", "~")
	schema, _ := defs[name].(map[string]any)
	return schema
}

func schemaAllowsNull(schema map[string]any, defs map[string]any, depth int) bool {
	if schema == nil || depth > maxNullRewriteDepth {
		return false
	}
	if nullable, _ := schema["nullable"].(bool); nullable {
		return true
	}
	if ref, _ := schema["$ref"].(string); ref != "" && schemaAllowsNull(lookupRef(ref, defs), defs, depth+1) {
		return true
	}
	switch typ := schema["type"].(type) {
	case string:
		if typ == "null" {
			return true
		}
	case []any:
		for _, item := range typ {
			if item == "null" {
				return true
			}
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if list, ok := schema[key].([]any); ok {
			for _, entry := range list {
				if child, ok := entry.(map[string]any); ok && schemaAllowsNull(child, defs, depth+1) {
					return true
				}
			}
		}
	}
	if list, ok := schema["allOf"].([]any); ok && len(list) > 0 {
		allAllow := true
		for _, entry := range list {
			child, ok := entry.(map[string]any)
			if !ok || !schemaAllowsNull(child, defs, depth+1) {
				allAllow = false
				break
			}
		}
		if allAllow {
			return true
		}
	}
	return false
}

func schemaIsObject(schema map[string]any, defs map[string]any, depth int) bool {
	if schema == nil || depth > maxNullRewriteDepth {
		return false
	}
	if ref, _ := schema["$ref"].(string); ref != "" {
		return schemaIsObject(lookupRef(ref, defs), defs, depth+1)
	}
	switch typ := schema["type"].(type) {
	case string:
		if typ == "object" {
			return true
		}
	case []any:
		for _, item := range typ {
			if item == "object" {
				return true
			}
		}
	}
	if _, ok := schema["properties"]; ok {
		return true
	}
	if _, ok := schema["additionalProperties"]; ok {
		return true
	}
	if list, ok := schema["allOf"].([]any); ok {
		for _, entry := range list {
			if child, ok := entry.(map[string]any); ok && schemaIsObject(child, defs, depth+1) {
				return true
			}
		}
	}
	return false
}
