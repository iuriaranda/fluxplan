package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/yannh/kubeconform/pkg/validator"
	"go.yaml.in/yaml/v4"
)

const defaultKubernetesVersion = "1.35.0"

const notPlainName = "resource kind/apiVersion is not a plain name"

const couldNotParse = "resource could not be parsed"

const mergeKeyRejected = "resource uses a YAML merge key"

type validationOptions struct {
	openAPI   openAPIReader
	version   string
	locations []string
	timeout   time.Duration     // per schema request; 0 means defaultSchemaTimeout
	transport http.RoundTripper // tests only: trust a local TLS test server

	// clusterSchemas supplies the CRD schemas of the live cluster. It is called
	// once, when the render has at least one document.
	clusterSchemas func() (dir string, report *clusterSchemaReport, cleanup func())

	maxSchemaDocuments  int   // tests only: 0 means defaultMaxSchemaDocuments
	maxSchemaTotalBytes int64 // tests only: 0 means defaultMaxSchemaTotalBytes
}

type validationReport struct {
	Checked        int               `json:"checked"`
	Skipped        int               `json:"skipped"`
	Invalid        int               `json:"invalid"`
	Errors         []validationError `json:"errors,omitempty"`
	MissingSchemas []missingSchema   `json:"missingSchemas,omitempty"`
	Reason         string            `json:"reason,omitempty"`
	// ClusterSchemas is set in live mode when the CRD schemas came from, or
	// were looked up in, the cluster.
	ClusterSchemas *clusterSchemaReport `json:"clusterSchemas,omitempty"`

	OpenAPIUnavailable string `json:"openAPIUnavailable,omitempty"`
	missing            map[schemaKind]int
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
	locations := opts.locations
	if opts.clusterSchemas != nil {
		peeked := bufio.NewReader(input)
		input = peeked
		if _, err := peeked.Peek(1); err == nil {
			dir, cluster, cleanup := opts.clusterSchemas()
			defer cleanup()
			report.ClusterSchemas = cluster
			if dir != "" {
				locations = clusterSchemaLocations(dir, opts.locations)
			}
		}
	}
	fetcher, err := newSchemaFetcher(locations, opts.timeout)
	if err != nil {
		report.Reason = err.Error()
		_, _ = io.Copy(io.Discard, input)
		return report
	}
	defer fetcher.close()
	if opts.openAPI != nil && report.ClusterSchemas != nil {
		fetcher.openAPI = &openAPIValidation{read: opts.openAPI, groups: make(map[string]*openAPIGroup)}
	}
	if opts.maxSchemaDocuments > 0 {
		fetcher.maxDocuments = opts.maxSchemaDocuments
	}
	if opts.maxSchemaTotalBytes > 0 {
		fetcher.maxTotalBytes = opts.maxSchemaTotalBytes
	}
	if opts.transport != nil {
		fetcher.client.Transport = opts.transport
	}
	checker, err := fetcher.newValidator(opts.version)
	if err != nil {
		report.Reason = "invalid schema location"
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
			if failure := report.validateDocument(checker, fetcher, opts.version, doc.Content[0]); failure != nil {
				report.Reason = failure.Error()
				_, _ = io.Copy(io.Discard, input)
				break
			}
		}
	}
	report.finishMissingSchemas()
	return report
}

func (f *schemaFetcher) newValidator(version string) (validator.Validator, error) {
	locations, err := f.kubeconformLocations()
	if err != nil {
		return nil, err
	}
	return validator.New(locations, validator.Opts{
		KubernetesVersion:    version,
		IgnoreMissingSchemas: true,
		Strict:               false,
		SkipKinds:            map[string]struct{}{"Secret": {}},
	})
}

// validateDocument returns a non-nil error when schema loading failed, which
// stops validation.
func (report *validationReport) validateDocument(checker validator.Validator, fetcher *schemaFetcher, version string, doc *yaml.Node) error {
	if doc.ShortTag() == "!!null" {
		return nil
	}
	// Inside a List, kubeconform re-marshals each item with its merge keys
	// applied, so a merge could change the kind it validates. Reject the
	// document before anything is expanded.
	if containsMergeKey(doc) {
		report.reject(doc, mergeKeyRejected)
		return nil
	}
	return report.validateNode(checker, fetcher, version, doc)
}

// validateNode checks one rendered document or one item kubeconform extracted
// from a List. kubeconform expands a List again when the item is passed to it
// as its own document, so the expansion check runs at every depth.
func (report *validationReport) validateNode(checker validator.Validator, fetcher *schemaFetcher, version string, doc *yaml.Node) error {
	var header struct {
		Kind       string    `yaml:"kind"`
		APIVersion string    `yaml:"apiVersion"`
		Items      yaml.Node `yaml:"items"`
	}
	headerErr := doc.Decode(&header)
	raw, err := yaml.Marshal(doc)
	if err != nil {
		report.Checked++
		report.Invalid++
		report.addError(validationError{Message: "could not encode rendered YAML"})
		return nil
	}
	if subs := kubeconformResources(raw); len(subs) != 1 || !bytes.Equal(subs[0].Bytes, raw) {
		for _, sub := range subs {
			var node yaml.Node
			if err := yaml.Unmarshal(sub.Bytes, &node); err != nil || len(node.Content) == 0 {
				report.reject(nil, couldNotParse)
				continue
			}
			// kubeconform writes a quoted "<<" key back as a plain one, so an
			// item that passed the check on the original document can carry a
			// real merge key here.
			if containsMergeKey(node.Content[0]) {
				report.reject(node.Content[0], mergeKeyRejected)
				continue
			}
			if failure := report.validateNode(checker, fetcher, version, node.Content[0]); failure != nil {
				return failure
			}
		}
		return nil
	}
	if header.Kind == "Secret" && headerErr == nil && !hasVariantIdentityKey(doc) {
		if kind, apiVersion, err := kubeconformIdentity(raw); err == nil && kind == header.Kind && apiVersion == header.APIVersion {
			return nil
		}
	}
	if headerErr == nil && strings.EqualFold(header.Kind, "List") && header.Items.Kind == yaml.SequenceNode {
		// A List without apiVersion is not expanded by kubeconform.
		for _, item := range header.Items.Content {
			if failure := report.validateNode(checker, fetcher, version, item); failure != nil {
				return failure
			}
		}
		return nil
	}
	if doc.Kind != yaml.MappingNode {
		report.reject(doc, couldNotParse)
		return nil
	}
	if headerErr != nil || hasVariantIdentityKey(doc) || !plainResourceName(header.Kind, header.APIVersion) {
		report.reject(doc, notPlainName)
		return nil
	}
	kind, apiVersion, err := kubeconformIdentity(raw)
	if err != nil {
		// kubeconform cannot convert the document, for example a ".inf" value.
		// It reported a missing kind only for a merge key such as a top-level
		// `<<: {kind: ''}` after `kind:`, and merge keys are rejected above.
		report.reject(doc, couldNotParse)
		return nil
	}
	if kind != header.Kind || apiVersion != header.APIVersion || !plainResourceName(kind, apiVersion) {
		report.reject(doc, notPlainName)
		return nil
	}
	if fetcher.openAPI != nil && report.validateLiveSchema(fetcher.openAPI, kind, apiVersion, doc, raw) {
		return nil
	}
	if err := fetcher.prepareSchemas(kind, apiVersion, version); err != nil {
		return err
	}
	if rewritten, ok := rewriteRenderedNulls(raw, fetcher.resourceSchema(kind, apiVersion, version)); ok {
		raw = rewritten
	}
	for _, result := range checker.Validate("flate build", io.NopCloser(bytes.NewReader(raw))) {
		if result.Status == validator.Error && len(result.ValidationErrors) == 0 && schemaLoadError(result.Err) {
			return errSchemaDownload
		}
		report.record(result)
	}
	return nil
}

// reject records an invalid resource with a fixed message and the parts of
// its identity that are plain names.
func (report *validationReport) reject(doc *yaml.Node, message string) {
	report.Checked++
	report.Invalid++
	item := safeResourceIdentity(doc)
	item.Message = message
	report.addError(item)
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
		reason := strings.TrimSpace(sanitize(report.Reason, false) + " " + report.openAPINote())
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
	summary = fmt.Sprintf("%s%s %d resources checked, %d invalid, %d skipped (no schema)\n", heading, icon, report.Checked, report.Invalid, report.Skipped) +
		report.ClusterSchemas.summary() + report.openAPINote() + "\n"

	var errors, missing []string
	for _, item := range report.Errors {
		path := "(empty path)"
		if item.Path != "" {
			path = inlineCode(item.Path)
		}
		errors = append(errors, fmt.Sprintf("- %s %s: %s: %s\n", plain(item.Kind), inlineCode(resourceName(item.Namespace, item.Name)), path, plain(clipBytes(sanitize(item.Message, false), 300))))
	}
	for _, entry := range report.MissingSchemas {
		kind := entry.Kind
		if entry.Group != "" {
			kind = entry.Group + "/" + kind
		}
		missing = append(missing, fmt.Sprintf("- No schema for %s (%d)\n", inlineCode(kind), entry.Count))
	}
	missing = append(missing, report.ClusterSchemas.findings()...)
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
