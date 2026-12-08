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
const urlUserPrefix = `[^:/@?#\s"'<>\\]*:`
const urlScheme = `[A-Za-z][A-Za-z0-9+.-]*://`
const keyPrefix = `[\w.-]*`

var (
	urlUserinfo = regexp.MustCompile(`(` + urlScheme + urlUserPrefix + `)[^/@?#\s"'<>\\]+(@)`)
	// urlPasswordReference matches a URL password that is exactly a variable
	// reference: ${NAME} with any case, or $NAME in upper case only, because an
	// unbraced lower-case form such as $ecretPass cannot be told from a literal.
	urlPasswordReference = regexp.MustCompile(`^(?:\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Z_][A-Z0-9_]*)$`)
	ageBlock             = regexp.MustCompile(`(?s)-----BEGIN AGE ENCRYPTED FILE-----.*?(?:-----END AGE ENCRYPTED FILE-----|\z)`)
	ageKey               = regexp.MustCompile(`AGE-SECRET-KEY-1[0-9A-Z]+`)
	sopsValue            = regexp.MustCompile(`ENC\[[^\]]*\]|ENC\[[^\]\r\n]*`)
	pemKey               = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|\z)`)
)

var (
	pairKey      = regexp.MustCompile(urlScheme + urlUserPrefix + `\[redacted\]@|([\w.-]+)(?:\\?["'])?[ \t]*[:=][ \t]*`)
	pairValue    = regexp.MustCompile(`^(?:\\"(?:[^"\\\r\n]|\\\\\\"|\\\\)*\\"|"(?:[^"\\\r\n]|\\[^\r\n])*"|'[^'\r\n]*'|(?:[^\s\\]|\\[^nrt\s])+)`)
	blockHeader  = regexp.MustCompile(`^[|>](?:[+-][1-9]?|[1-9][+-]?)?[ \t]*(?:#[^\r\n]*?)?(\r?\n|\\+n)`)
	envName      = regexp.MustCompile(`^(?:"[[:word:]./-]+"|'[[:word:]./-]+'|[[:word:]./-]+)`)
	envNextLine  = regexp.MustCompile(`^[ \t]*(?:#[^\r\n]*?)?(\r?\n|\\+n)( *)(?:"value"|'value'|value)[ \t]*:[ \t]*`)
	envLineStart = regexp.MustCompile(`^( *)(?:- )?["']?$`)
	flowToken    = regexp.MustCompile(`"(?:[^"\\\r\n]|\\[^\r\n])*"|'(?:[^'\r\n]|'')*'|[{}\[\],:]`)
	flowValueKey = regexp.MustCompile(`^[ \t]*(?:"value"|'value'|value)[ \t]*:[ \t]*`)
	authValue    = regexp.MustCompile(`(?i)^(?:Bearer|Basic)[ \t]+[^\s]+`)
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
	text = urlUserinfo.ReplaceAllStringFunc(text, func(match string) string {
		parts := urlUserinfo.FindStringSubmatch(match)
		password := match[len(parts[1]) : len(match)-len(parts[2])]
		if urlPasswordReference.MatchString(password) {
			// A variable reference such as ${DB_PASSWORD} is not a credential.
			return match
		}
		return parts[1] + redacted + parts[2]
	})
	var out strings.Builder
	written, offset := 0, 0
	var envValues map[int]bool
	for {
		match := pairKey.FindStringSubmatchIndex(text[offset:])
		if match == nil {
			break
		}
		if match[2] < 0 {
			offset += match[1]
			continue
		}
		keyStart := offset + match[2]
		key := text[keyStart : offset+match[3]]
		offset += match[1]
		if key == "name" {
			if start, flow := r.envValueStart(text, keyStart, offset); start > 0 {
				if envValues == nil {
					envValues = make(map[int]bool)
				}
				envValues[start] = flow
			}
		}
		flow, envValue := envValues[offset]
		delete(envValues, offset)
		if !envValue && !r.key.MatchString(key) {
			continue
		}
		if end, marker, ok := credentialBlock(text, offset); ok {
			out.WriteString(text[written:offset])
			out.WriteString(marker)
			written, offset = end, end
			continue
		}
		tail := text[offset:]
		var value string
		if strings.HasSuffix(strings.ToLower(key), "authorization") {
			value = authValue.FindString(tail)
		}
		if envValue {
			value = envScalar(tail, flow)
		} else if value == "" {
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
		quote := ""
		switch {
		case strings.HasPrefix(value, `\"`) && strings.HasSuffix(value, `\"`):
			quote = `\"`
		case len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0]:
			quote = value[:1]
		}
		out.WriteString(quote)
		out.WriteString(redacted)
		out.WriteString(quote)
		offset += len(value)
		written = offset
	}
	out.WriteString(text[written:])
	return out.String()
}

// envValueStart finds a value on the next YAML line or in the same flow map.
func (r *redactor) envValueStart(text string, keyStart, nameStart int) (int, bool) {
	name := envName.FindString(text[nameStart:])
	if name == "" || !r.credentialKey(strings.Trim(name, `"'`)) {
		return 0, false
	}
	nameEnd := nameStart + len(name)
	lineStart := strings.LastIndexByte(text[:keyStart], '\n') + 1
	if previous := strings.LastIndex(text[lineStart:keyStart], `\n`); previous >= 0 {
		lineStart += previous + 2
	}
	prefix := text[lineStart:keyStart]
	if indent := envLineStart.FindStringSubmatch(prefix); indent != nil {
		next := envNextLine.FindStringSubmatch(text[nameEnd:])
		if next != nil {
			want := len(indent[1])
			if strings.HasPrefix(prefix[want:], "- ") {
				want += 2
			}
			if len(next[2]) == want {
				return nameEnd + len(next[0]), false
			}
		}
	}
	prefix = strings.TrimRight(strings.TrimSuffix(strings.TrimSuffix(prefix, `"`), "'"), " \t")
	if strings.HasSuffix(prefix, "{") || strings.HasSuffix(prefix, ",") && strings.Contains(prefix, "{") {
		line, _, _ := strings.Cut(text[nameEnd:], "\n")
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), ",") {
			if start := flowEnvValue(line); start != 0 {
				return nameEnd + start, true
			}
		}
	}
	return 0, false
}

// flowEnvValue skips nested collections and quoted scalars when locating siblings.
func flowEnvValue(line string) int {
	depth := 0
	for _, token := range flowToken.FindAllStringIndex(line, -1) {
		switch line[token[0]] {
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return 0
			}
			depth--
		case ',':
			if depth == 0 {
				if key := flowValueKey.FindString(line[token[1]:]); key != "" {
					return token[1] + len(key)
				}
			}
		}
	}
	return 0
}

func envScalar(tail string, flow bool) string {
	// Keep the existing quote handling for quoted values.
	if strings.HasPrefix(tail, `"`) || strings.HasPrefix(tail, "'") || strings.HasPrefix(tail, `\"`) {
		return pairValue.FindString(tail)
	}
	tail, _, _ = strings.Cut(tail, "\n")
	tail, _, _ = strings.Cut(tail, `\n`)
	if flow {
		if end := strings.IndexAny(tail, ",}"); end >= 0 {
			tail = tail[:end]
		}
	}
	if comment := strings.Index(tail, " #"); comment >= 0 {
		tail = tail[:comment]
	}
	return strings.TrimRight(tail, " \t\r")
}

// credentialBlock keeps the header and replaces the body at its first non-blank indentation.
func credentialBlock(text string, start int) (int, string, bool) {
	header := blockHeader.FindStringSubmatch(text[start:])
	if header == nil {
		return 0, "", false
	}
	separator := header[1]
	lineStart := strings.LastIndexByte(text[:start], '\n') + 1
	if separator[0] == '\\' {
		if previous := strings.LastIndex(text[lineStart:start], separator); previous >= 0 {
			lineStart += previous + len(separator)
		} else if text[lineStart] == '"' {
			lineStart++
		}
	}
	line := text[lineStart:start]
	content := strings.TrimLeft(line, " ")
	indent := len(line) - len(content)
	if strings.HasPrefix(content, "- ") {
		indent += 2
	}
	bodyStart := start + len(header[0])
	body := text[bodyStart:]
	if separator[0] == '\\' {
		// The closing quote belongs to the surrounding display string.
		for i := 0; i < len(body); i++ {
			if body[i] == '\\' {
				i++
			} else if body[i] == '"' {
				body = body[:i]
				break
			}
		}
	} else {
		separator = "\n"
	}
	end, pad := 0, ""
	for end < len(body) {
		line, _, more := strings.Cut(body[end:], separator)
		if strings.TrimSpace(line) != "" {
			spaces := len(line) - len(strings.TrimLeft(line, " "))
			if spaces <= indent {
				break
			}
			if pad == "" {
				pad = line[:spaces]
			}
		}
		end += len(line)
		if more {
			end += len(separator)
		} else {
			end = len(body)
		}
	}
	if pad == "" {
		// An empty block already has no body to redact.
		return bodyStart, header[0], true
	}
	marker := header[0] + pad + redacted
	if strings.HasSuffix(body[:end], separator) {
		marker += header[1]
	}
	return bodyStart + end, marker, true
}

func (r *redactor) report(input report) report {
	if r == nil {
		r = defaultRedactor
	}
	out := input
	out.Base = r.text(out.Base)
	out.SecretWarning = r.text(out.SecretWarning)
	out.RolloutWarning = r.text(out.RolloutWarning)
	if out.Rollout != nil {
		rollout := *out.Rollout
		rollout.Workloads = slices.Clone(rollout.Workloads)
		for i := range rollout.Workloads {
			workload := &rollout.Workloads[i]
			workload.Kind = r.text(workload.Kind)
			workload.Namespace = r.text(workload.Namespace)
			workload.Name = r.text(workload.Name)
			workload.Owner = r.text(workload.Owner)
			workload.Warnings = slices.Clone(workload.Warnings)
			for j := range workload.Warnings {
				workload.Warnings[j].Message = r.text(workload.Warnings[j].Message)
			}
		}
		out.Rollout = &rollout
	}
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
			path := edit.Path
			edit.Path = r.text(edit.Path)
			edit.Old = r.value(edit.Old, sensitive || r.credentialKey(edit.valueNames[0]) || r.pluralList(path, edit.Old))
			edit.New = r.value(edit.New, sensitive || r.credentialKey(edit.valueNames[1]) || r.pluralList(path, edit.New))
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
		return r.credentialKey(path) || r.pluralList(path, []any{})
	}
	return r.credentialKey(path)
}

// pluralList reports a list under a plural credential key such as tokens.
func (r *redactor) pluralList(key string, item any) bool {
	_, list := item.([]any)
	return list && strings.HasSuffix(key, "s") && r.credentialKey(strings.TrimSuffix(key, "s"))
}

func (r *redactor) credentialKey(key string) bool {
	segment := key[strings.LastIndexAny(key, "./")+1:]
	return segment != "" && r.key.MatchString(segment)
}

func (r *redactor) owner(o owner) owner {
	return owner{Kind: r.text(o.Kind), Namespace: r.text(o.Namespace), Name: r.text(o.Name), Path: r.text(o.Path)}
}

func (r *redactor) value(value any, sensitive bool) any {
	switch value := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		name, _ := value["name"].(string)
		for key, item := range value {
			out[r.text(key)] = r.value(item, r.credentialKey(key) || r.pluralList(key, item) || key == "value" && r.credentialKey(name))
		}
		return out
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = r.value(item, sensitive)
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
