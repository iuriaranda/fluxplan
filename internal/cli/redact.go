package cli

import (
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"
)

const redacted = "[redacted]"
const credentialSuffixes = "password|passwd|secret|token|private[-_]?key|client[-_]?secret|authorization|api[-_]?key|access[-_]?key|credentials?"
const keyPrefix = `[\w.-]*`

var (
	ageBlock  = regexp.MustCompile(`(?s)-----BEGIN AGE ENCRYPTED FILE-----.*?(?:-----END AGE ENCRYPTED FILE-----|\z)`)
	ageKey    = regexp.MustCompile(`AGE-SECRET-KEY-1[0-9A-Z]+`)
	sopsValue = regexp.MustCompile(`ENC\[[^\]]*\]|ENC\[[^\]\r\n]*`)
	pemKey    = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`)
)

var (
	pairKey   = regexp.MustCompile(`([\w.-]+)["']?[ \t]*[:=][ \t]*`)
	pairValue = regexp.MustCompile(`^(?:"(?:[^"\\\r\n]|\\[^\r\n])*"|'[^'\r\n]*'|(?:[^\s\\]|\\[^nrt\s])+)`)
	authValue = regexp.MustCompile(`(?i)^(?:Bearer|Basic)[ \t]+[^\s]+`)
)

type redactor struct {
	key *regexp.Regexp
}

const keyStart = "(?i)^" + keyPrefix + "(?:"

var defaultRedactor = &redactor{key: regexp.MustCompile(keyStart + credentialSuffixes + ")$")}

// configuredRedactor returns the one-based index of an invalid pattern.
func configuredRedactor(patterns []string) (*redactor, int) {
	r := defaultRedactor
	suffixes := credentialSuffixes
	for i, pattern := range patterns {
		if strings.TrimSpace(pattern) == "" {
			return nil, i + 1
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return nil, i + 1
		}
		suffixes += "|(?:" + pattern + ")"
		key, err := regexp.Compile(keyStart + suffixes + ")$")
		if err != nil {
			return nil, i + 1
		}
		r = &redactor{key: key}
	}
	return r, 0
}

func (r *redactor) text(text string) string {
	return r.redactText(text, false)
}

func (r *redactor) markdown(text string) string {
	return r.redactText(text, true)
}

func (r *redactor) redactText(text string, markdown bool) string {
	if r == nil {
		r = defaultRedactor
	}
	for _, pattern := range []*regexp.Regexp{ageBlock, ageKey, sopsValue, pemKey} {
		text = pattern.ReplaceAllLiteralString(text, redacted)
	}
	var out strings.Builder
	written, offset := 0, 0
	for {
		match := pairKey.FindStringSubmatchIndex(text[offset:])
		if match == nil {
			break
		}
		key := text[offset+match[2] : offset+match[3]]
		offset += match[1]
		if !r.key.MatchString(key) {
			continue
		}
		tail := text[offset:]
		var value string
		if strings.HasSuffix(strings.ToLower(key), "authorization") {
			value = authValue.FindString(tail)
		}
		if value == "" {
			value = pairValue.FindString(tail)
		}
		if value == "" || value == "true" || value == "false" {
			// A flag such as automountServiceAccountToken is not a credential.
			continue
		}
		if markdown && (strings.HasPrefix(value, redacted) || value == "{}" || value == "[]" || value == "null") {
			// Rendering can put a Markdown delimiter or an escaped newline
			// immediately after a marker. Keep it and keep empty containers.
			offset += min(len(value), len(redacted))
			continue
		}
		out.WriteString(text[written:offset])
		quote := value[0]
		quoted := len(value) >= 2 && (quote == '"' || quote == '\'') && value[len(value)-1] == quote
		if quoted {
			out.WriteByte(quote)
		}
		out.WriteString(redacted)
		if quoted {
			out.WriteByte(quote)
		}
		offset += len(value)
		written = offset
	}
	out.WriteString(text[written:])
	return out.String()
}

func (r *redactor) report(input report) report {
	if r == nil {
		r = defaultRedactor
	}
	out := input
	out.Base = r.text(out.Base)
	out.SecretWarning = r.text(out.SecretWarning)
	out.Placeholders = slices.Clone(out.Placeholders)
	for i := range out.Placeholders {
		ref := &out.Placeholders[i]
		ref.Kind = r.text(ref.Kind)
		ref.Namespace = r.text(ref.Namespace)
		ref.Name = r.text(ref.Name)
	}
	out.Changes = slices.Clone(out.Changes)
	for i := range out.Changes {
		row := &out.Changes[i]
		row.APIVersion = r.text(row.APIVersion)
		row.Kind = r.text(row.Kind)
		row.Namespace = r.text(row.Namespace)
		row.Name = r.text(row.Name)
		row.Owner = r.owner(row.Owner)
		row.WhatChanged = r.text(row.WhatChanged)
		row.manifest = r.value(row.manifest, false)
		row.Edits = slices.Clone(row.Edits)
		for j := range row.Edits {
			edit := &row.Edits[j]
			sensitive := r.credentialPath(edit.Path)
			edit.Path = r.text(edit.Path)
			edit.Old = r.value(edit.Old, sensitive)
			edit.New = r.value(edit.New, sensitive)
		}
	}
	out.Suppressed = slices.Clone(out.Suppressed)
	for i := range out.Suppressed {
		entry := &out.Suppressed[i]
		entry.Parent = r.owner(entry.Parent)
		entry.Side = r.text(entry.Side)
		entry.Reason = r.text(entry.Reason)
	}
	return out
}

func (r *redactor) credentialPath(path string) bool {
	if r == nil {
		r = defaultRedactor
	}
	if bracket := strings.LastIndex(path, "["); bracket >= 0 && strings.HasSuffix(path, "]") {
		path = path[:bracket]
	}
	return r.key.MatchString(path[strings.LastIndex(path, ".")+1:])
}

func (r *redactor) owner(o owner) owner {
	return owner{Kind: r.text(o.Kind), Namespace: r.text(o.Namespace), Name: r.text(o.Name), Path: r.text(o.Path)}
}

func (r *redactor) value(value any, sensitive bool) any {
	switch value := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			out[r.text(key)] = r.value(item, r.key.MatchString(key))
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = r.value(item, false)
		}
		return out
	case string:
		if sensitive {
			return redacted
		}
		return r.text(value)
	case json.Number:
		if sensitive {
			return redacted
		}
	}
	return value
}

type redactingWriter struct {
	io.Writer
	redact *redactor
}

func (w *redactingWriter) Write(p []byte) (int, error) {
	_, err := io.WriteString(w.Writer, w.redact.text(string(p)))
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
