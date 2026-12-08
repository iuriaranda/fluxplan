package cli

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/yannh/kubeconform/pkg/validator"
	"go.yaml.in/yaml/v3"
)

const defaultKubernetesVersion = "1.35.0"

type validationOptions struct {
	version   string
	locations []string
}

type validationReport struct {
	Checked        int               `json:"checked"`
	Skipped        int               `json:"skipped"`
	Invalid        int               `json:"invalid"`
	Errors         []validationError `json:"errors,omitempty"`
	MissingSchemas []missingSchema   `json:"missingSchemas,omitempty"`
	Reason         string            `json:"reason,omitempty"`

	missing map[schemaKind]int
}

type schemaKind struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
}

type missingSchema struct {
	schemaKind
	Count int `json:"count"`
}

type validationError struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	Message   string `json:"message"`
}

func (opts validationOptions) validate(input io.Reader) *validationReport {
	report := &validationReport{missing: make(map[schemaKind]int)}
	checker, err := opts.newValidator()
	if err != nil {
		report.Reason = err.Error()
		_, _ = io.Copy(io.Discard, input)
		return report
	}

	decoder := yaml.NewDecoder(input)
	for {
		var doc yaml.Node
		if err := decoder.Decode(&doc); err != nil {
			if !errors.Is(err, io.EOF) {
				report.addError(validationError{Message: "could not parse rendered YAML"})
				report.Checked++
				report.Invalid++
				_, _ = io.Copy(io.Discard, input)
			}
			report.finishMissingSchemas()
			return report
		}
		if len(doc.Content) != 0 {
			report.validateDocument(checker, doc.Content[0])
		}
	}
}

func (opts validationOptions) newValidator() (validator.Validator, error) {
	for _, location := range opts.locations {
		if err := checkSchemaLocation(location); err != nil {
			return nil, err
		}
	}
	if len(opts.locations) == 0 {
		opts.locations = defaultSchemaLocations()
	}
	return validator.New(opts.locations, validator.Opts{
		KubernetesVersion:    opts.version,
		IgnoreMissingSchemas: true,
		Strict:               false,
		SkipKinds:            map[string]struct{}{"Secret": {}},
	})
}

func checkSchemaLocation(location string) error {
	if location == "" {
		return errors.New("schema location is empty")
	}
	prefix, _, templated := strings.Cut(location, "{{")
	if strings.Contains(prefix, "://") {
		u, err := url.Parse(prefix)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return errors.New("invalid schema location URL")
		}
		return nil
	}
	path := location
	if templated {
		path = filepath.Dir(prefix)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("schema location: %w", err)
	}
	if wantDir := templated || !strings.HasSuffix(location, "json"); info.IsDir() != wantDir {
		return fmt.Errorf("schema location has unexpected file type: %s", path)
	}
	return nil
}

// Inspect the document inside the splitter before encoding it for kubeconform.
func (report *validationReport) validateDocument(checker validator.Validator, doc *yaml.Node) {
	if doc.ShortTag() == "!!null" {
		return
	}
	var header struct {
		Kind  string
		Items yaml.Node
	}
	_ = doc.Decode(&header)
	if header.Kind == "Secret" {
		return
	}
	if strings.EqualFold(header.Kind, "List") && header.Items.Kind == yaml.SequenceNode {
		for _, item := range header.Items.Content {
			report.validateDocument(checker, item)
		}
		return
	}
	raw, err := yaml.Marshal(doc)
	if err != nil {
		report.Checked++
		report.Invalid++
		report.addError(validationError{Message: "could not encode rendered YAML"})
		return
	}
	for _, result := range checker.Validate("flate build", io.NopCloser(bytes.NewReader(raw))) {
		report.record(result)
	}
}

func (report *validationReport) record(result validator.Result) {
	switch result.Status {
	case validator.Valid:
		report.Checked++
	case validator.Skipped:
		report.Skipped++
		signature, _ := result.Resource.Signature()
		group, _, grouped := strings.Cut(signature.Version, "/")
		if !grouped {
			group = ""
		}
		report.missing[schemaKind{Group: group, Kind: signature.Kind}]++
	case validator.Error, validator.Invalid:
		report.Checked++
		report.Invalid++
		signature, _ := result.Resource.Signature()
		item := validationError{Kind: signature.Kind, Namespace: signature.Namespace, Name: signature.Name}
		if len(result.ValidationErrors) == 0 {
			item.Message = result.Err.Error()
			report.addError(item)
		}
		for _, detail := range result.ValidationErrors {
			item.Path, item.Message = detail.Path, detail.Msg
			report.addError(item)
		}
	}
}

func (report *validationReport) finishMissingSchemas() {
	for kind, count := range report.missing {
		report.MissingSchemas = append(report.MissingSchemas, missingSchema{kind, count})
	}
	slices.SortFunc(report.MissingSchemas, func(a, b missingSchema) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Kind, b.Kind))
	})
	report.MissingSchemas = report.MissingSchemas[:min(50, len(report.MissingSchemas))]
	report.missing = nil
}

func (report *validationReport) addError(item validationError) {
	if len(report.Errors) < 200 {
		report.Errors = append(report.Errors, item)
	}
}

func renderValidation(report *validationReport, budget int) (summary, posted, full string) {
	if report == nil {
		return "", "", ""
	}
	const heading = "### Validation\n\n"
	if report.Reason != "" {
		summary = heading + "Validation could not run."
		reason := sanitize(report.Reason, false)
		full = " " + plain(clipBytes(reason, 300)) + "\n\n"
		posted = "\n\n"
		for length := min(300, budget-len(summary)-len(posted)-1); length > 0; length /= 2 {
			candidate := " " + plain(clipBytes(reason, length)) + "\n\n"
			if len(candidate) <= budget-len(summary) {
				posted = candidate
				break
			}
		}
		return summary, posted, full
	}
	icon := "✅"
	if report.Invalid > 0 {
		icon = "❌"
	}
	summary = fmt.Sprintf("%s%s %d resources checked, %d invalid, %d skipped (no schema)\n\n", heading, icon, report.Checked, report.Invalid, report.Skipped)

	var errors, missing []string
	for _, item := range report.Errors {
		errors = append(errors, fmt.Sprintf("- %s %s: %s: %s\n", plain(item.Kind), inlineCode(resourceName(item.Namespace, item.Name)), inlineCode(item.Path), plain(clipBytes(sanitize(item.Message, false), 300))))
	}
	for _, entry := range report.MissingSchemas {
		kind := entry.Kind
		if entry.Group != "" {
			kind = entry.Group + "/" + kind
		}
		missing = append(missing, fmt.Sprintf("- No schema for %s (%d)\n", inlineCode(kind), entry.Count))
	}
	full = strings.Join(errors, "") + strings.Join(missing, "")
	if full != "" {
		full += "\n"
	}
	posted = fitValidationFindings(errors, missing, budget-len(summary))
	return summary, posted, full
}

func fitValidationFindings(errors, missing []string, budget int) string {
	errorCount, missingCount := min(20, len(errors)), min(10, len(missing))
	for errorCount+missingCount > 0 || len(errors)+len(missing) > 0 {
		candidate := strings.Join(errors[:errorCount], "") + strings.Join(missing[:missingCount], "")
		if remaining := len(errors) + len(missing) - errorCount - missingCount; remaining > 0 {
			candidate += fmt.Sprintf("… and %d more in the full report.\n", remaining)
		}
		candidate += "\n"
		if len(candidate) <= budget {
			return candidate
		}
		switch {
		case missingCount > 0:
			missingCount--
		case errorCount > 0:
			errorCount--
		default:
			return ""
		}
	}
	return ""
}
