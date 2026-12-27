package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"
	"time"
)

const defaultSchemaTimeout = 30 * time.Second

// maxSchemaBytes bounds one schema download.
const maxSchemaBytes = 32 << 20

// defaultMaxSchemaDocuments and defaultMaxSchemaTotalBytes bound all schema
// documents one run loads, including local ones.
const defaultMaxSchemaDocuments = 10000
const defaultMaxSchemaTotalBytes = 512 << 20

var (
	errSchemaRefused  = errors.New("schema location refused")
	errSchemaNotFound = errors.New("schema not found")

	errSchemaLocationSegment = errors.New("schema location placeholder must start a path segment")
)

// schemaSource is one configured schema location. Remote sources are fetched
// over HTTPS with the restricted client and cached in a private temp dir;
// kubeconform only ever reads the local copy.
type schemaSource struct {
	remote    bool
	tmpl      *template.Template
	prefix    *url.URL // remote: allowed URL prefix
	localTmpl string   // local: kubeconform path template
	root      string   // local: allowed directory
	suffix    string   // remote: template part after the static prefix
}

type schemaTemplateData struct {
	NormalizedKubernetesVersion string
	StrictSuffix                string
	ResourceKind                string
	ResourceAPIVersion          string
	Group                       string
	KindSuffix                  string
}

// schemaTemplateDataFor mirrors kubeconform's registry.schemaPath.
func schemaTemplateDataFor(kind, apiVersion, k8sVersion string) schemaTemplateData {
	normalised := k8sVersion
	if normalised != "master" {
		normalised = "v" + normalised
	}
	groupParts := strings.Split(apiVersion, "/")
	versionParts := strings.Split(groupParts[0], ".")
	kindSuffix := "-" + strings.ToLower(versionParts[0])
	if len(groupParts) > 1 {
		kindSuffix += "-" + strings.ToLower(groupParts[1])
	}
	return schemaTemplateData{
		NormalizedKubernetesVersion: normalised,
		StrictSuffix:                "",
		ResourceKind:                strings.ToLower(kind),
		ResourceAPIVersion:          groupParts[len(groupParts)-1],
		Group:                       groupParts[0],
		KindSuffix:                  kindSuffix,
	}
}

func expandSchemaTemplate(tmpl *template.Template, data schemaTemplateData) (string, error) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// kubeconformLocation mirrors kubeconform's registry.New template default.
func kubeconformLocation(location string) string {
	if location == "default" {
		return "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/master/{{ .NormalizedKubernetesVersion }}-standalone{{ .StrictSuffix }}/{{ .ResourceKind }}{{ .KindSuffix }}.json"
	}
	if !strings.HasSuffix(location, "json") {
		return location + "/{{ .NormalizedKubernetesVersion }}-standalone{{ .StrictSuffix }}/{{ .ResourceKind }}{{ .KindSuffix }}.json"
	}
	return location
}

func parseSchemaTemplate(location string) (*template.Template, error) {
	return template.New("schema").Option("missingkey=error").Parse(location)
}

// newSchemaSource parses one location. It returns a fixed error that never
// repeats the location.
func newSchemaSource(location string) (*schemaSource, error) {
	location = kubeconformLocation(location)
	prefix, _, _ := strings.Cut(location, "{{")
	tmpl, err := parseSchemaTemplate(location)
	if err != nil {
		return nil, errors.New("invalid schema location template")
	}
	if strings.Contains(prefix, "://") {
		u, err := url.Parse(prefix)
		if err != nil || u.Hostname() == "" {
			return nil, errors.New("invalid schema location URL")
		}
		if u.Scheme != "https" || u.User != nil {
			return nil, errors.New("schema location URL must use https")
		}
		if strings.Contains(location, "{{") && !strings.HasSuffix(prefix, "/") {
			// The allowed prefix is a directory. A placeholder that continues
			// the last path segment would make every schema URL fall outside it.
			return nil, errSchemaLocationSegment
		}
		u.Path = cleanURLPath(u.Path)
		u.RawQuery, u.Fragment = "", ""
		return &schemaSource{remote: true, tmpl: tmpl, prefix: u, suffix: location[len(prefix):]}, nil
	}
	if strings.HasPrefix(location, "file:") {
		return nil, errors.New("schema location must be an https URL or a local path")
	}
	root := prefix
	if strings.Contains(location, "{{") {
		root = path.Dir(prefix)
	} else if strings.HasSuffix(location, "json") {
		root = filepath.Dir(location)
	}
	if root == "" {
		root = "."
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		if strings.HasSuffix(location, "json") && err == nil {
			root = filepath.Dir(location)
		} else {
			return nil, errors.New("schema location is not a directory")
		}
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, errors.New("schema location is not a directory")
	}
	return &schemaSource{tmpl: tmpl, localTmpl: location, root: root}, nil
}

func cleanURLPath(p string) string {
	if p == "" {
		return "/"
	}
	cleaned := path.Clean(p)
	if strings.HasSuffix(p, "/") && !strings.HasSuffix(cleaned, "/") {
		cleaned += "/"
	}
	return cleaned
}

// withinPrefix reports whether u is an https URL under the prefix, after
// decoding percent-escapes and cleaning "." and ".." segments.
func withinPrefix(prefix, u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil {
		return false
	}
	if !strings.EqualFold(u.Hostname(), prefix.Hostname()) || port(u) != port(prefix) {
		return false
	}
	p, err := url.PathUnescape(u.EscapedPath())
	if err != nil || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return false
	}
	cleaned := path.Clean(p)
	if strings.HasSuffix(p, "/") && !strings.HasSuffix(cleaned, "/") {
		cleaned += "/"
	}
	base := prefix.Path
	if !strings.HasSuffix(base, "/") {
		// The prefix may end mid-segment only if it is a directory boundary.
		if cleaned == base {
			return true
		}
		base += "/"
	}
	return strings.HasPrefix(cleaned, base)
}

func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

// specialUsePrefixes are non-public ranges that net.IP does not classify:
// shared address space (RFC 6598, which includes Alibaba Cloud's metadata
// address 100.100.100.200), benchmarking, IETF protocol assignments, "this
// network", IPv4 documentation (RFC 5737), the deprecated 6to4 relay anycast
// (RFC 7526), reserved space and broadcast, 6to4, NAT64, Teredo, benchmarking
// and documentation prefixes for IPv6, discard-only, deprecated site-local,
// the deprecated IPv4-compatible IPv6 form and SIIT IPv4-translated addresses
// (RFC 2765).
var specialUsePrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// blockedIP reports addresses that are not public unicast: loopback,
// link-local, private, unspecified, multicast and the special-use ranges
// above, including IPv4-mapped IPv6 forms.
func blockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return true
	}
	for _, prefix := range specialUsePrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// schemaFetcher downloads schemas through one restricted HTTPS client.
type schemaFetcher struct {
	openAPI *openAPIValidation
	client  *http.Client
	sources []*schemaSource
	cache   string
	files   map[string]cachedSchema
	timeout time.Duration

	maxDocuments  int
	maxTotalBytes int64

	documents int
	bytes     int64
}

// countSchema records one loaded document against the run-wide limits.
func (f *schemaFetcher) countSchema(size int) error {
	f.documents++
	f.bytes += int64(size)
	if f.documents > f.maxDocuments || f.bytes > f.maxTotalBytes {
		return errSchemaLimit
	}
	return nil
}

type cachedSchema struct {
	doc   any
	found bool
}

func newSchemaFetcher(locations []string, timeout time.Duration) (*schemaFetcher, error) {
	if timeout <= 0 {
		timeout = defaultSchemaTimeout
	}
	f := &schemaFetcher{
		files:         map[string]cachedSchema{},
		timeout:       timeout,
		maxDocuments:  defaultMaxSchemaDocuments,
		maxTotalBytes: defaultMaxSchemaTotalBytes,
	}
	if len(locations) == 0 {
		locations = defaultSchemaLocations()
	}
	for _, location := range locations {
		source, err := newSchemaSource(location)
		if err != nil {
			f.close()
			return nil, err
		}
		f.sources = append(f.sources, source)
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Control: checkDialAddress}
	transport := &http.Transport{
		Proxy:               nil, // A proxy would hide the destination IP from Control.
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: timeout,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression:  true,
		IdleConnTimeout:     3 * time.Second,
	}
	f.client = &http.Client{
		Transport:     transport,
		Timeout:       timeout,
		CheckRedirect: f.checkRedirect,
	}
	return f, nil
}

// checkRedirect validates every redirect hop against the allowed prefixes.
func (f *schemaFetcher) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errSchemaRefused
	}
	return f.checkRemoteURL(req.URL)
}

func checkDialAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errSchemaRefused
	}
	if blockedIP(net.ParseIP(host)) {
		return &blockedAddressError{address: host}
	}
	return nil
}

// blockedAddressError is a connection refused because the schema host resolved
// to an address that is not public unicast.
type blockedAddressError struct {
	address string
}

func (e *blockedAddressError) Error() string {
	return "schema host resolved to blocked address " + e.address +
		"; networks that use fake-IP proxies (198.18.0.0/15) or shared address space (100.64.0.0/10) can hit this"
}

func (e *blockedAddressError) Unwrap() error {
	return errSchemaRefused
}

// checkRemoteURL allows an https URL under one of the remote source prefixes.
func (f *schemaFetcher) checkRemoteURL(u *url.URL) error {
	for _, source := range f.sources {
		if source.remote && withinPrefix(source.prefix, u) {
			return nil
		}
	}
	return errSchemaRefused
}

func (f *schemaFetcher) close() {
	if f != nil && f.cache != "" {
		removeTrackedTempDir(f.cache)
		f.cache = ""
	}
}

func (f *schemaFetcher) cacheDir() (string, error) {
	if f.cache == "" {
		// Tracked so the signal watcher removes it on SIGINT/SIGTERM.
		sweepBaseCopies(os.TempDir())
		dir, err := makeTrackedTempDir("", schemaCachePrefix)
		if err != nil {
			return "", err
		}
		f.cache = dir
	}
	return f.cache, nil
}

// kubeconformLocations returns local locations for kubeconform.
func (f *schemaFetcher) kubeconformLocations() ([]string, error) {
	var locations []string
	for i, source := range f.sources {
		if !source.remote {
			locations = append(locations, source.localTmpl)
			continue
		}
		dir, err := f.cacheDir()
		if err != nil {
			return nil, err
		}
		root := filepath.Join(dir, fmt.Sprintf("remote-%d", i))
		locations = append(locations, root+"/"+strings.TrimPrefix(source.suffix, "/"))
	}
	return locations, nil
}

// schemaRef is a document that a schema can make the compiler load.
type schemaRef struct {
	base string
	ref  string
}

// schemaRefs collects $ref, $dynamicRef, $recursiveRef, id, $id and unknown
// $schema values. Known json-schema.org drafts are embedded in the compiler.
func schemaRefs(doc any, base string) []schemaRef {
	var refs []schemaRef
	var walk func(node any, base string)
	walk = func(node any, base string) {
		switch node := node.(type) {
		case map[string]any:
			for _, key := range []string{"id", "$id"} {
				if id, ok := node[key].(string); ok && id != "" {
					if resolved, err := resolveRef(base, id); err == nil {
						base = resolved
					} else {
						refs = append(refs, schemaRef{base, id})
					}
				}
			}
			for _, key := range []string{"$ref", "$dynamicRef", "$recursiveRef"} {
				if ref, ok := node[key].(string); ok {
					refs = append(refs, schemaRef{base, ref})
				}
			}
			if schema, ok := node["$schema"].(string); ok && !knownMetaSchema(schema) {
				refs = append(refs, schemaRef{base, schema})
			}
			for _, child := range node {
				// Walk every value, including object values under a key named
				// "$ref" or "id": only string values are references.
				walk(child, base)
			}
		case []any:
			for _, child := range node {
				walk(child, base)
			}
		}
	}
	walk(doc, base)
	return refs
}

func resolveRef(base, ref string) (string, error) {
	ref, _, _ = strings.Cut(ref, "#")
	if base == "" {
		return ref, nil
	}
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", err
	}
	return b.ResolveReference(r).String(), nil
}

func knownMetaSchema(schema string) bool {
	schema, _, _ = strings.Cut(schema, "#")
	schema = strings.TrimPrefix(strings.TrimPrefix(schema, "http://"), "https://")
	switch schema {
	case "json-schema.org/schema", "json-schema.org/draft/2020-12/schema", "json-schema.org/draft/2019-09/schema",
		"json-schema.org/draft-07/schema", "json-schema.org/draft-06/schema", "json-schema.org/draft-04/schema":
		return true
	}
	return false
}

// schemaDoc identifies one schema document in one source.
type schemaDoc struct {
	source int
	url    string // remote URL or absolute local path
}

type schemaJob struct {
	schemaDoc
	base string // base URL for relative refs in this document
}

// prepareSchemas makes sure the schema for one resource, and every schema it
// references, is available locally and inside the allowed locations. It
// returns errSchemaDownload when a schema could not be downloaded or a
// reference leaves the allowed locations.
func (f *schemaFetcher) prepareSchemas(kind, apiVersion, k8sVersion string) error {
	data := schemaTemplateDataFor(kind, apiVersion, k8sVersion)
	for i, source := range f.sources {
		location, err := expandSchemaTemplate(source.tmpl, data)
		if err != nil {
			return errSchemaDownload
		}
		doc := schemaDoc{source: i}
		if source.remote {
			u, err := url.Parse(location)
			if err != nil || !withinPrefix(source.prefix, u) {
				continue
			}
			doc.url = u.String()
		} else {
			abs, err := filepath.Abs(location)
			if err != nil || !withinDir(source.root, abs) {
				continue
			}
			doc.url = abs
		}
		base := doc.url
		if !source.remote {
			base = fileURL(doc.url)
		}
		found, err := f.loadTree(schemaJob{schemaDoc: doc, base: base})
		if err != nil {
			return err
		}
		if found {
			return nil
		}
	}
	return nil
}

// resourceSchema returns the first loaded schema document for kind, or nil
// when no location has one. prepareSchemas must already have run.
func (f *schemaFetcher) resourceSchema(kind, apiVersion, k8sVersion string) map[string]any {
	data := schemaTemplateDataFor(kind, apiVersion, k8sVersion)
	for i, source := range f.sources {
		location, err := expandSchemaTemplate(source.tmpl, data)
		if err != nil {
			continue
		}
		doc := schemaDoc{source: i}
		if source.remote {
			u, err := url.Parse(location)
			if err != nil || !withinPrefix(source.prefix, u) {
				continue
			}
			doc.url = u.String()
		} else {
			abs, err := filepath.Abs(location)
			if err != nil || !withinDir(source.root, abs) {
				continue
			}
			doc.url = abs
		}
		cached, ok := f.files[doc.url]
		if !ok || !cached.found {
			continue
		}
		schema, _ := cached.doc.(map[string]any)
		return schema
	}
	return nil
}

var errSchemaDownload = errors.New("schemas could not be downloaded")

var errSchemaLimit = errors.New("schema download limit exceeded")

func withinDir(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

// loadTree loads a document and the documents it references. found is false
// when the first document does not exist.
func (f *schemaFetcher) loadTree(first schemaJob) (bool, error) {
	queue := []schemaJob{first}
	seen := map[string]bool{}
	for len(queue) > 0 {
		job := queue[0]
		queue = queue[1:]
		if seen[job.url] {
			continue
		}
		seen[job.url] = true
		doc, found, err := f.load(job.schemaDoc)
		if err != nil {
			if errors.Is(err, errSchemaLimit) {
				return false, errSchemaLimit
			}
			var blocked *blockedAddressError
			if errors.As(err, &blocked) {
				return false, blocked
			}
			return false, errSchemaDownload
		}
		if !found {
			if job.url == first.url {
				return false, nil
			}
			// A missing referenced schema makes kubeconform skip the resource;
			// nothing leaves the allowed locations.
			continue
		}
		source := f.sources[job.source]
		for _, ref := range schemaRefs(doc, job.base) {
			target, err := resolveRef(ref.base, ref.ref)
			if err != nil {
				return false, errSchemaDownload
			}
			if target == "" {
				continue // fragment-only reference
			}
			next, err := f.locateRef(source, job, target)
			if err != nil {
				return false, errSchemaDownload
			}
			queue = append(queue, next)
		}
	}
	return true, nil
}

// locateRef maps a resolved reference to a document in the same source, or
// refuses it. Only https references under a remote prefix and relative or
// file references inside a local root are allowed.
func (f *schemaFetcher) locateRef(source *schemaSource, from schemaJob, target string) (schemaJob, error) {
	u, err := url.Parse(target)
	if err != nil {
		return schemaJob{}, errSchemaRefused
	}
	if source.remote {
		if !withinPrefix(source.prefix, u) {
			return schemaJob{}, errSchemaRefused
		}
		return schemaJob{schemaDoc: schemaDoc{source: from.source, url: u.String()}, base: u.String()}, nil
	}
	var p string
	switch u.Scheme {
	case "":
		if path.IsAbs(u.Path) {
			p = filepath.FromSlash(u.Path)
		} else {
			p = filepath.Join(filepath.Dir(from.url), filepath.FromSlash(u.Path))
		}
	case "file":
		if u.Host != "" && u.Host != "localhost" {
			return schemaJob{}, errSchemaRefused
		}
		p = filepath.FromSlash(u.Path)
	default:
		return schemaJob{}, errSchemaRefused
	}
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	root := source.root
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if !withinDir(root, p) {
		return schemaJob{}, errSchemaRefused
	}
	return schemaJob{schemaDoc: schemaDoc{source: from.source, url: p}, base: fileURL(p)}, nil
}

func fileURL(p string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(p)}).String()
}

// load returns the parsed document. found is false for a missing schema.
// Remote documents are stored in the local mirror for kubeconform.
func (f *schemaFetcher) load(doc schemaDoc) (any, bool, error) {
	if cached, ok := f.files[doc.url]; ok {
		return cached.doc, cached.found, nil
	}
	source := f.sources[doc.source]
	var body []byte
	var err error
	if source.remote {
		body, err = f.download(doc.url)
	} else {
		body, err = readLocalSchema(doc.url)
	}
	if errors.Is(err, errSchemaNotFound) {
		// A missing document (a 404) still counts toward the run-wide limits,
		// so a schema with many missing references stays bounded.
		if err := f.countSchema(0); err != nil {
			return nil, false, err
		}
		f.files[doc.url] = cachedSchema{}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := f.countSchema(len(body)); err != nil {
		return nil, false, err
	}
	var parsed any
	err = json.Unmarshal(body, &parsed)
	if err != nil || parsed == nil {
		// kubeconform treats a non-JSON or null schema as missing and tries
		// the next location.
		f.files[doc.url] = cachedSchema{}
		return nil, false, nil
	}
	if source.remote {
		if err := f.store(doc, body); err != nil {
			return nil, false, err
		}
	}
	f.files[doc.url] = cachedSchema{doc: parsed, found: true}
	return parsed, true, nil
}

func readLocalSchema(p string) ([]byte, error) {
	info, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errSchemaNotFound
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errSchemaNotFound
	}
	if info.Size() > maxSchemaBytes {
		return nil, errSchemaRefused
	}
	return os.ReadFile(p)
}

func (f *schemaFetcher) download(rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || f.checkRemoteURL(u) != nil {
		return nil, errSchemaRefused
	}
	ctx, cancel := context.WithTimeout(context.Background(), f.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errSchemaRefused
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errSchemaNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("schema download status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSchemaBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxSchemaBytes {
		return nil, errSchemaRefused
	}
	return body, nil
}

// store writes a remote document where kubeconform's local copy of the
// source template, and relative file references from sibling documents, find it.
func (f *schemaFetcher) store(doc schemaDoc, body []byte) error {
	local, err := f.mirrorPath(doc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		return err
	}
	return os.WriteFile(local, body, 0o600)
}

func (f *schemaFetcher) mirrorPath(doc schemaDoc) (string, error) {
	source := f.sources[doc.source]
	dir, err := f.cacheDir()
	if err != nil {
		return "", err
	}
	root := filepath.Join(dir, fmt.Sprintf("remote-%d", doc.source))
	u, err := url.Parse(doc.url)
	if err != nil {
		return "", err
	}
	p, err := url.PathUnescape(u.EscapedPath())
	if err != nil {
		return "", err
	}
	rel := strings.TrimPrefix(path.Clean(p), strings.TrimSuffix(source.prefix.Path, "/"))
	local := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
	if !withinDir(root, local) {
		return "", errSchemaRefused
	}
	return local, nil
}

// schemaLoadError reports a kubeconform Error result caused by loading or
// compiling a schema rather than by the resource itself.
func schemaLoadError(err error) bool {
	if err == nil {
		return false
	}
	message := err.Error()
	for _, prefix := range []string{"error unmarshalling resource", "error while parsing"} {
		if strings.HasPrefix(message, prefix) {
			return false
		}
	}
	return true
}
