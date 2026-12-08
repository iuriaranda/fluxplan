package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

func yamlValue(value any, indent int) string {
	pad := strings.Repeat("  ", indent)
	var lines []string
	switch item := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(item)) {
			child := item[key]
			label := pad + scalar(key) + ":"
			if nested(child) {
				lines = append(lines, label, yamlValue(child, indent+1))
			} else {
				lines = append(lines, label+" "+scalar(child))
			}
		}
	case []any:
		for _, child := range item {
			if nested(child) {
				lines = append(lines, pad+"- "+strings.TrimLeft(yamlValue(child, indent+1), " "))
			} else {
				lines = append(lines, pad+"- "+scalar(child))
			}
		}
	}
	if len(lines) == 0 {
		return scalar(value)
	}
	return strings.Join(lines, "\n")
}

func nested(value any) bool {
	switch item := value.(type) {
	case map[string]any:
		return len(item) > 0
	case []any:
		return len(item) > 0
	default:
		return false
	}
}

func scalar(value any) string {
	switch item := value.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "{}"
	case []any:
		return "[]"
	case string:
		original := item
		item = sanitize(item, true)
		if item != original {
			return quotedWithEscapes(original)
		}
		if item == "" || strings.TrimSpace(item) != item || strings.ContainsAny(item, ":#{}[]&*!|>%@`'\"\n\r\t") {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			_ = enc.Encode(item)
			return strings.TrimSuffix(buf.String(), "\n")
		}
		return item
	default:
		return fmt.Sprint(item)
	}
}

func valueBlock(value any, prefix string) string {
	rendered := yamlValue(value, 0)
	if !strings.Contains(rendered, "\n") {
		if prefix == "" {
			return inlineCode(rendered) + "\n"
		}
		if utf8.RuneCountInString(rendered) < 160 {
			return prefix + detailText(rendered) + "\n"
		}
	}
	if prefix == "" {
		return fence(rendered, "yaml")
	}
	return fence(prefix+strings.ReplaceAll(rendered, "\n", "\n"+prefix), "diff")
}

// quotedWithEscapes shows a value that sanitising would change, with every
// invisible rune written as \uXXXX so two look-alike values stay distinguishable.
func quotedWithEscapes(value string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
	var out strings.Builder
	for _, r := range strings.TrimSuffix(buf.String(), "\n") {
		if sanitize(string(r), true) == "" {
			if r > 0xffff {
				high, low := utf16.EncodeRune(r)
				fmt.Fprintf(&out, "\\u%04x\\u%04x", high, low)
			} else {
				fmt.Fprintf(&out, "\\u%04x", r)
			}
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}
