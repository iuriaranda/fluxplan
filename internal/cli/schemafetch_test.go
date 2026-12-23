package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func writeSchema(t *testing.T, file string, schema map[string]any) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	body, err := json.Marshal(schema)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, body, 0o644))
}

const probeConfigMap = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"

func TestLocalSchemaRefsCannotLeaveTheLocation(t *testing.T) {
	outside := t.TempDir()
	writeSchema(t, filepath.Join(outside, "outside.json"), map[string]any{"type": "object"})
	mirrorRoot := t.TempDir()
	rel, err := filepath.Rel(filepath.Join(mirrorRoot, "v1.35.0-standalone"), filepath.Join(outside, "outside.json"))
	require.NoError(t, err)
	relOutside := filepath.ToSlash(rel)
	for _, tt := range []struct {
		name string
		ref  string
	}{
		{"relative parent", relOutside},
		{"absolute path", filepath.Join(outside, "outside.json")},
		{"file URL", "file://" + filepath.Join(outside, "outside.json")},
		{"http URL", "http://example.com/outside.json"},
		{"https URL", "https://example.com/outside.json"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mirror := mirrorRoot
			writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{"$ref": tt.ref})
			r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
			require.Equal(t, "schemas could not be downloaded", r.Reason)
		})
	}
	t.Run("relative inside", func(t *testing.T) {
		mirror := t.TempDir()
		writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{"$ref": "_definitions.json#/definitions/cm"})
		writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "_definitions.json"), map[string]any{"definitions": map[string]any{"cm": map[string]any{"type": "object"}}})
		r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
		require.Empty(t, r.Reason)
		require.Equal(t, 1, r.Checked)
		require.Zero(t, r.Invalid)
	})
	t.Run("symlink outside", func(t *testing.T) {
		mirror := t.TempDir()
		writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{"$ref": "link.json"})
		require.NoError(t, os.Symlink(filepath.Join(outside, "outside.json"), filepath.Join(mirror, "v1.35.0-standalone", "link.json")))
		r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
		require.Equal(t, "schemas could not be downloaded", r.Reason)
	})
}

// remoteCatalog serves a pinned-catalog layout over TLS and counts requests by path.
type remoteCatalog struct {
	server   *httptest.Server
	requests atomic.Int32
	schemas  map[string]map[string]any
	stall    bool
	release  chan struct{}
}

func newRemoteCatalog(t *testing.T, schemas map[string]map[string]any) *remoteCatalog {
	t.Helper()
	catalog := &remoteCatalog{schemas: schemas, release: make(chan struct{})}
	catalog.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalog.requests.Add(1)
		if catalog.stall {
			// Hold the connection open without writing a response. Waiting on
			// r.Context() would let the handler return when the client gives
			// up, and net/http would then answer 200 with an empty body.
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				panic(err)
			}
			<-catalog.release
			_ = conn.Close()
			return
		}
		schema, ok := catalog.schemas[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(schema)
	}))
	t.Cleanup(catalog.server.Close)
	// Registered after server.Close, so it runs first and unblocks stalled handlers.
	t.Cleanup(func() { close(catalog.release) })
	return catalog
}

// fetcherFor trusts the test server certificate and lets the dial reach it,
// while keeping the URL checks under test.
func fetcherFor(t *testing.T, catalog *remoteCatalog, timeout time.Duration, allowLoopback bool) *schemaFetcher {
	t.Helper()
	f, err := newSchemaFetcher([]string{catalog.server.URL + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"}, timeout)
	require.NoError(t, err)
	t.Cleanup(f.close)
	transport := catalog.server.Client().Transport.(*http.Transport).Clone()
	transport.Proxy = nil
	if !allowLoopback {
		transport.DialContext = (&net.Dialer{Control: checkDialAddress}).DialContext
	}
	f.client.Transport = transport
	return f
}

func TestRemoteSchemaRefToAnotherHostIsRefused(t *testing.T) {
	var otherHits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		otherHits.Add(1)
		_, _ = w.Write([]byte(`{"type":"object"}`))
	}))
	t.Cleanup(other.Close)
	catalog := newRemoteCatalog(t, map[string]map[string]any{
		"/pinned/v1.35.0-standalone/configmap-v1.json": {"$ref": other.URL + "/schema.json"},
		"/pinned/v1.35.0-standalone/service-v1.json":   {"$ref": "/pinned/common.json"},
		"/pinned/common.json":                          {"type": "object"},
		"/unpinned/v1.35.0-standalone/secret-v1.json":  {"type": "object"},
	})
	f := fetcherFor(t, catalog, 5*time.Second, true)
	require.ErrorIs(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"), errSchemaDownload)
	require.Zero(t, otherHits.Load())
	require.NoError(t, f.prepareSchemas("Service", "v1", "1.35.0"))
}

func TestRemoteSchemaRedirectOutsideThePrefixIsRefused(t *testing.T) {
	catalog := newRemoteCatalog(t, nil)
	catalog.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/pinned/") {
			http.Redirect(w, r, "/unpinned/"+strings.TrimPrefix(r.URL.Path, "/pinned/"), http.StatusTemporaryRedirect)
			return
		}
		_, _ = w.Write([]byte(`{"type":"object"}`))
	})
	f := fetcherFor(t, catalog, 5*time.Second, true)
	require.ErrorIs(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"), errSchemaDownload)
}

func TestSchemaDialRefusesLoopbackAndPrivateAddresses(t *testing.T) {
	for _, address := range []string{
		"127.0.0.1:443", "[::1]:443", "169.254.169.254:80", "[fe80::1]:443",
		"10.0.0.1:443", "172.16.0.1:443", "192.168.1.1:443", "[fc00::1]:443",
		"0.0.0.0:443", "[::]:443", "224.0.0.1:443", "[::ffff:127.0.0.1]:443",
	} {
		require.ErrorIs(t, checkDialAddress("tcp", address, nil), errSchemaRefused, address)
	}
	for _, address := range []string{"8.8.8.8:443", "[2606:4700::1111]:443"} {
		require.NoError(t, checkDialAddress("tcp", address, nil), address)
	}
	// End to end: "localhost" resolves to loopback, so the connect-time check refuses it.
	catalog := newRemoteCatalog(t, map[string]map[string]any{"/pinned/v1.35.0-standalone/configmap-v1.json": {"type": "object"}})
	u, err := url.Parse(catalog.server.URL)
	require.NoError(t, err)
	localhost := "https://" + net.JoinHostPort("localhost", u.Port())
	f, err := newSchemaFetcher([]string{localhost + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"}, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(f.close)
	transport := catalog.server.Client().Transport.(*http.Transport).Clone()
	transport.DialContext = (&net.Dialer{Control: checkDialAddress}).DialContext
	f.client.Transport = transport
	err = f.prepareSchemas("ConfigMap", "v1", "1.35.0")
	requireBlockedAddress(t, err)
	require.Zero(t, catalog.requests.Load())
}

func TestSchemaFetchTimeout(t *testing.T) {
	catalog := newRemoteCatalog(t, nil)
	catalog.stall = true
	f := fetcherFor(t, catalog, 200*time.Millisecond, true)
	start := time.Now()
	err := f.prepareSchemas("ConfigMap", "v1", "1.35.0")
	require.ErrorIs(t, err, errSchemaDownload)
	require.Less(t, time.Since(start), 5*time.Second)
}

func TestValidationStopsAfterFirstSchemaDownloadFailure(t *testing.T) {
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusForbidden} {
		catalog := newRemoteCatalog(t, nil)
		catalog.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			catalog.requests.Add(1)
			http.Error(w, "schema-download-canary", status)
		})
		transport := catalog.server.Client().Transport
		var build strings.Builder
		for _, name := range []string{"a", "b", "c", "d"} {
			build.WriteString("---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + "}\n")
		}
		location := catalog.server.URL + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"
		r := validationOptions{version: "1.35.0", locations: []string{location}, transport: transport}.validate(strings.NewReader(build.String()))
		require.Equal(t, "schemas could not be downloaded", r.Reason)
		require.Equal(t, int32(1), catalog.requests.Load())
		require.Empty(t, r.Errors)
	}
}

func TestRemoteCatalogMirrorIsReadByKubeconform(t *testing.T) {
	catalog := newRemoteCatalog(t, map[string]map[string]any{
		"/pinned/v1.35.0-standalone/configmap-v1.json": {
			"allOf":    []any{map[string]any{"$ref": "_definitions.json#/definitions/cm"}},
			"required": []any{"metadata"},
		},
		"/pinned/v1.35.0-standalone/_definitions.json": {
			"definitions": map[string]any{"cm": map[string]any{
				"properties": map[string]any{"data": map[string]any{
					"type": "object", "additionalProperties": map[string]any{"type": "string"},
				}},
			}},
		},
	})
	location := catalog.server.URL + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"
	transport := catalog.server.Client().Transport
	valid := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {k: v}\n"
	invalid := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: b}\ndata: {k: [1]}\n"
	r := validationOptions{version: "1.35.0", locations: []string{location}, transport: transport}.validate(strings.NewReader(valid + "---\n" + invalid))
	require.Empty(t, r.Reason)
	require.Equal(t, 2, r.Checked)
	require.Equal(t, 1, r.Invalid, "%+v", r.Errors)
	require.Equal(t, "b", r.Errors[0].Name)
	require.Contains(t, r.Errors[0].Message, "allOf")
}

func TestSchemaIDRebasingToAnotherHostIsRefused(t *testing.T) {
	mirror := t.TempDir()
	writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{
		"$id":        "https://evil.example/schemas/configmap.json",
		"properties": map[string]any{"data": map[string]any{"$ref": "other.json"}},
	})
	r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
	require.Equal(t, "schemas could not be downloaded", r.Reason)
}

func TestSchemaLocationSetupErrorsUseFixedText(t *testing.T) {
	for _, location := range []string{
		filepath.Join(t.TempDir(), "missing"),
		"{{.Unknown}}/schema.json",
		"http://example.com/schemas",
		"file:///etc",
	} {
		r := validationOptions{version: "1.35.0", locations: []string{location}}.validate(strings.NewReader(probeConfigMap))
		require.NotEmpty(t, r.Reason, location)
		require.NotContains(t, r.Reason, "missing")
		require.NotContains(t, r.Reason, "Unknown")
		require.NotContains(t, r.Reason, "example.com")
		require.NotContains(t, r.Reason, "/etc")
	}
}

// loopbackCanary is a plain-HTTP loopback server standing in for an external
// SSRF canary, plus a local schema location whose parent directory holds a
// schema with a $ref to the canary.
type loopbackCanary struct {
	schemas string
	hits    atomic.Int32
}

func newLoopbackCanary(t *testing.T) *loopbackCanary {
	t.Helper()
	canary := &loopbackCanary{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		canary.hits.Add(1)
		_, _ = w.Write([]byte(`{"type":"object"}`))
	}))
	t.Cleanup(server.Close)
	root := t.TempDir()
	canary.schemas = filepath.Join(root, "schemas")
	writeSchema(t, filepath.Join(canary.schemas, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{"type": "object"})
	writeSchema(t, filepath.Join(root, "outside", "evil-v1.json"), map[string]any{"type": "object", "$ref": server.URL + "/ssrf-canary"})
	return canary
}

func TestValidationRejectsCaseVariantIdentityKeys(t *testing.T) {
	kelvinKind := "\"\u212Aind\""
	for _, tc := range []struct {
		name     string
		manifest string
	}{
		{"kelvin Kind", "apiVersion: v1\nkind: ConfigMap\n" + kelvinKind + ": ../../outside/evil\nmetadata: {name: a}\n"},
		{"kelvin Kind first", kelvinKind + ": ../../outside/evil\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"},
		{"KIND", "apiVersion: v1\nkind: ConfigMap\nKIND: ../../outside/evil\nmetadata: {name: a}\n"},
		{"Kind", "apiVersion: v1\nkind: ConfigMap\nKind: ../../outside/evil\nmetadata: {name: a}\n"},
		{"kelvin Kind List", "apiVersion: v1\nkind: ConfigMap\n" + kelvinKind + ": List\nitems:\n- apiVersion: v1\n  kind: ../../outside/evil\n  metadata: {name: a}\n"},
		{"List with Kelvin item key", "apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n  " + kelvinKind + ": ../../outside/evil\n  metadata: {name: a}\n"},
		{"lowercase apiversion", "apiversion: ../../outside\napiVersion: v1\nkind: evil\nmetadata: {name: a}\n"},
		{"APIVERSION", "APIVERSION: ../../outside\napiVersion: v1\nkind: evil\nmetadata: {name: a}\n"},
		{"long s apiversion", "\"apiver\u017Fion\": ../../outside\napiVersion: v1\nkind: evil\nmetadata: {name: a}\n"},
		{"binary kind key", "apiVersion: v1\nkind: ConfigMap\n!!binary a2luZA==: ../../outside/evil\nmetadata: {name: a}\n"},
		{"alias key", "apiVersion: v1\n&a kind: ConfigMap\n*a : ../../outside/evil\nmetadata: {name: a}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canary := newLoopbackCanary(t)
			r := validationOptions{version: "1.35.0", locations: []string{canary.schemas}}.validate(strings.NewReader(tc.manifest))
			require.Zero(t, canary.hits.Load(), "loopback canary requests")
			require.Empty(t, r.Reason)
			require.Equal(t, 1, r.Checked)
			require.Equal(t, 1, r.Invalid, "%+v", r)
			require.Len(t, r.Errors, 1)
			require.Equal(t, "resource kind/apiVersion is not a plain name", r.Errors[0].Message)
		})
	}
	t.Run("merge with KIND", func(t *testing.T) {
		canary := newLoopbackCanary(t)
		manifest := "d: &d {KIND: ../../outside/evil}\n<<: *d\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"
		r := validationOptions{version: "1.35.0", locations: []string{canary.schemas}}.validate(strings.NewReader(manifest))
		require.Zero(t, canary.hits.Load(), "loopback canary requests")
		require.Equal(t, 1, r.Checked)
		require.Equal(t, 1, r.Invalid, "%+v", r)
		require.Len(t, r.Errors, 1)
		require.Equal(t, "resource uses a YAML merge key", r.Errors[0].Message)
	})
	t.Run("plain ConfigMap still validates", func(t *testing.T) {
		canary := newLoopbackCanary(t)
		r := validationOptions{version: "1.35.0", locations: []string{canary.schemas}}.validate(strings.NewReader(probeConfigMap))
		require.Equal(t, 1, r.Checked)
		require.Zero(t, r.Invalid, "%+v", r)
	})
}

func TestSchemaRefScanWalksObjectsNamedLikeReferences(t *testing.T) {
	for _, key := range []string{"$ref", "id", "$id", "$schema"} {
		t.Run(key, func(t *testing.T) {
			canary := newLoopbackCanary(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				canary.hits.Add(1)
				_, _ = w.Write([]byte(`{"type":"object"}`))
			}))
			t.Cleanup(server.Close)
			writeSchema(t, filepath.Join(canary.schemas, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{
				"type": "object",
				"properties": map[string]any{
					key: map[string]any{"$ref": server.URL + "/nested-canary"},
				},
			})
			r := validationOptions{version: "1.35.0", locations: []string{canary.schemas}}.validate(strings.NewReader(probeConfigMap))
			require.Zero(t, canary.hits.Load(), "loopback canary requests")
			require.Equal(t, "schemas could not be downloaded", r.Reason)
		})
	}
}

func TestSchemaRedirectHopLimit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		redirects int
		refused   bool
	}{
		{"four redirects", 4, false},
		{"five redirects", 5, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := newRemoteCatalog(t, nil)
			catalog.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				catalog.requests.Add(1)
				hop := 0
				if _, err := fmt.Sscanf(path.Base(r.URL.Path), "hop%d-v1.json", &hop); err == nil && hop < tc.redirects {
					http.Redirect(w, r, fmt.Sprintf("/pinned/v1.35.0-standalone/hop%d-v1.json", hop+1), http.StatusTemporaryRedirect)
					return
				}
				_, _ = w.Write([]byte(`{"type":"object"}`))
			})
			f := fetcherFor(t, catalog, 5*time.Second, true)
			err := f.prepareSchemas("hop0", "v1", "1.35.0")
			if tc.refused {
				require.ErrorIs(t, err, errSchemaDownload)
				return
			}
			require.NoError(t, err)
			require.Equal(t, int32(tc.redirects+1), catalog.requests.Load())
		})
	}
}

// trustServer keeps the production transport, including its dialer and proxy
// settings, and only trusts the test server's certificate.
func trustServer(t *testing.T, f *schemaFetcher, server *httptest.Server) *http.Transport {
	t.Helper()
	transport := f.client.Transport.(*http.Transport)
	transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	// The test certificate names 127.0.0.1 and example.com, not "localhost".
	transport.TLSClientConfig.ServerName = "example.com"
	return transport
}

func localhostURL(t *testing.T, server *httptest.Server) string {
	t.Helper()
	u, err := url.Parse(server.URL)
	require.NoError(t, err)
	return "https://" + net.JoinHostPort("localhost", u.Port())
}

func TestProductionSchemaClientRefusesLoopbackAtConnectTime(t *testing.T) {
	catalog := newRemoteCatalog(t, map[string]map[string]any{"/pinned/v1.35.0-standalone/configmap-v1.json": {"type": "object"}})
	location := catalog.server.URL + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"
	f, err := newSchemaFetcher([]string{location}, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(f.close)
	trustServer(t, f, catalog.server)
	err = f.prepareSchemas("ConfigMap", "v1", "1.35.0")
	requireBlockedAddress(t, err)
	require.Zero(t, catalog.requests.Load(), "loopback server requests")
}

func TestProductionSchemaClientIgnoresProxyEnvironment(t *testing.T) {
	var proxyHits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		http.Error(w, "proxy", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	catalog := newRemoteCatalog(t, map[string]map[string]any{"/pinned/v1.35.0-standalone/configmap-v1.json": {"type": "object"}})
	location := localhostURL(t, catalog.server) + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"
	f, err := newSchemaFetcher([]string{location}, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(f.close)
	transport := trustServer(t, f, catalog.server)
	require.Nil(t, transport.Proxy)
	err = f.prepareSchemas("ConfigMap", "v1", "1.35.0")
	requireBlockedAddress(t, err)
	require.Zero(t, proxyHits.Load(), "proxy requests")
	require.Zero(t, catalog.requests.Load(), "loopback server requests")
}

func TestLocalSchemaReferenceKeywordsAndCycles(t *testing.T) {
	for _, keyword := range []string{"$ref", "$dynamicRef", "$recursiveRef"} {
		t.Run(keyword+" outside", func(t *testing.T) {
			outside := t.TempDir()
			writeSchema(t, filepath.Join(outside, "outside.json"), map[string]any{"type": "object"})
			mirror := t.TempDir()
			rel, err := filepath.Rel(filepath.Join(mirror, "v1.35.0-standalone"), filepath.Join(outside, "outside.json"))
			require.NoError(t, err)
			writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{keyword: filepath.ToSlash(rel)})
			r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
			require.Equal(t, "schemas could not be downloaded", r.Reason)
		})
		t.Run(keyword+" inside", func(t *testing.T) {
			mirror := t.TempDir()
			writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{keyword: "other.json"})
			writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "other.json"), map[string]any{"type": "object"})
			r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
			require.Empty(t, r.Reason)
			require.Equal(t, 1, r.Checked)
		})
	}
	for _, keyword := range []string{"id", "$id"} {
		t.Run("draft-4 "+keyword+" rebasing outside", func(t *testing.T) {
			mirror := t.TempDir()
			writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{
				keyword:      "http://127.0.0.1:9/base/",
				"properties": map[string]any{"data": map[string]any{"$ref": "other.json"}},
			})
			r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
			require.Equal(t, "schemas could not be downloaded", r.Reason)
		})
	}
	t.Run("reference cycle terminates", func(t *testing.T) {
		mirror := t.TempDir()
		writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), map[string]any{"$ref": "a.json"})
		writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "a.json"), map[string]any{"$ref": "b.json"})
		writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "b.json"), map[string]any{"allOf": []any{map[string]any{"$ref": "a.json"}, map[string]any{"$ref": "configmap-v1.json"}}})
		done := make(chan *validationReport, 1)
		go func() {
			done <- validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
		}()
		select {
		case r := <-done:
			require.Empty(t, r.Reason)
			require.Equal(t, 1, r.Checked)
		case <-time.After(20 * time.Second):
			t.Fatal("reference cycle did not terminate")
		}
	})
}

func TestValidationStopsOnKubeconformSchemaLoadError(t *testing.T) {
	mirror := t.TempDir()
	// A directory where the schema file should be is "missing" for fluxplan's
	// own loader, but kubeconform reports an error reading it.
	require.NoError(t, os.MkdirAll(filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), 0o755))
	r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap + "---\n" + probeConfigMap))
	require.Equal(t, "schemas could not be downloaded", r.Reason)
	require.Empty(t, r.Errors)
}

func TestValidationRejectsDuplicateKeysWithPlainValues(t *testing.T) {
	for name, doc := range map[string]string{
		"binary duplicate kind key": "apiVersion: v1\nkind: ConfigMap\n!!binary a2luZA==: ConfigMap\nmetadata: {name: dup}\n",
		"alias duplicate kind key":  "apiVersion: v1\n&a kind: ConfigMap\n*a : ConfigMap\nmetadata: {name: dup}\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := validationOptions{version: "1.35.0", locations: []string{"testdata/schemas"}}.validate(strings.NewReader(doc))
			require.Equal(t, 1, r.Checked)
			require.Equal(t, 1, r.Invalid, "%+v", r)
			require.Equal(t, "resource kind/apiVersion is not a plain name", r.Errors[0].Message)
		})
	}
}

func paddedSchema(size int) []byte {
	body := []byte(`{"type":"object","description":"`)
	body = append(body, bytes.Repeat([]byte("a"), size-len(body)-2)...)
	return append(body, '"', '}')
}

func TestSchemaSizeLimits(t *testing.T) {
	t.Run("one document over 32 MiB", func(t *testing.T) {
		mirror := t.TempDir()
		dir := filepath.Join(mirror, "v1.35.0-standalone")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "configmap-v1.json"), paddedSchema(32<<20+1), 0o644))
		r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
		require.Equal(t, "schemas could not be downloaded", r.Reason)
	})
	t.Run("one document of exactly 32 MiB", func(t *testing.T) {
		mirror := t.TempDir()
		dir := filepath.Join(mirror, "v1.35.0-standalone")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "configmap-v1.json"), paddedSchema(32<<20), 0o644))
		r := validationOptions{version: "1.35.0", locations: []string{mirror}}.validate(strings.NewReader(probeConfigMap))
		require.Empty(t, r.Reason)
		require.Equal(t, 1, r.Checked)
	})
	t.Run("remote document over 32 MiB", func(t *testing.T) {
		catalog := newRemoteCatalog(t, nil)
		body := paddedSchema(32<<20 + 1)
		catalog.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(body)
		})
		f := fetcherFor(t, catalog, 30*time.Second, true)
		require.ErrorIs(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"), errSchemaDownload)
	})
}

func TestSchemaDocumentCountAndTotalByteLimits(t *testing.T) {
	mirror := t.TempDir()
	dir := filepath.Join(mirror, "v1.35.0-standalone")
	writeSchema(t, filepath.Join(dir, "configmap-v1.json"), map[string]any{"$ref": "a.json"})
	writeSchema(t, filepath.Join(dir, "a.json"), map[string]any{"$ref": "b.json"})
	writeSchema(t, filepath.Join(dir, "b.json"), map[string]any{"type": "object"})

	t.Run("document count", func(t *testing.T) {
		f, err := newSchemaFetcher([]string{mirror}, 0)
		require.NoError(t, err)
		defer f.close()
		f.maxDocuments = 2
		require.ErrorIs(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"), errSchemaLimit)
		f.files = map[string]cachedSchema{}
		f.documents, f.bytes = 0, 0
		f.maxDocuments = 3
		require.NoError(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"))
	})
	t.Run("total bytes", func(t *testing.T) {
		f, err := newSchemaFetcher([]string{mirror}, 0)
		require.NoError(t, err)
		defer f.close()
		f.maxTotalBytes = 10
		require.ErrorIs(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"), errSchemaLimit)
	})
	t.Run("limit failure uses fixed text and fails the run", func(t *testing.T) {
		f, err := newSchemaFetcher([]string{mirror}, 0)
		require.NoError(t, err)
		defer f.close()
		f.maxDocuments = 1
		err = f.prepareSchemas("ConfigMap", "v1", "1.35.0")
		require.EqualError(t, err, "schema download limit exceeded")
	})
}

func TestValidationReportsSchemaLimitWithFixedText(t *testing.T) {
	mirror := t.TempDir()
	dir := filepath.Join(mirror, "v1.35.0-standalone")
	writeSchema(t, filepath.Join(dir, "configmap-v1.json"), map[string]any{"$ref": "a.json"})
	writeSchema(t, filepath.Join(dir, "a.json"), map[string]any{"type": "object"})
	opts := validationOptions{version: "1.35.0", locations: []string{mirror}, maxSchemaDocuments: 1}
	r := opts.validate(strings.NewReader(probeConfigMap + "---\n" + probeConfigMap))
	require.Equal(t, "schema download limit exceeded", r.Reason)
	require.Empty(t, r.Errors)

	opts = validationOptions{version: "1.35.0", locations: []string{mirror}, maxSchemaTotalBytes: 5}
	r = opts.validate(strings.NewReader(probeConfigMap))
	require.Equal(t, "schema download limit exceeded", r.Reason)
}

func TestSchemaLocationPlaceholderMustStartPathSegment(t *testing.T) {
	for _, location := range []string{
		"https://example.com/p/schema-{{.ResourceKind}}{{.KindSuffix}}.json",
		"https://example.com/schema{{.ResourceKind}}.json",
	} {
		r := validationOptions{version: "1.35.0", locations: []string{location}}.validate(strings.NewReader(probeConfigMap))
		require.Equal(t, "schema location placeholder must start a path segment", r.Reason, location)
	}
	for _, location := range []string{
		"https://example.com/p/{{.ResourceKind}}{{.KindSuffix}}.json",
		"https://example.com/p/{{.Group}}-schemas/{{.ResourceKind}}.json",
		"https://example.com/p/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}.json",
		"https://example.com/p",
	} {
		_, err := newSchemaSource(location)
		require.NoError(t, err, location)
	}
	for _, location := range defaultSchemaLocations() {
		_, err := newSchemaSource(location)
		require.NoError(t, err, location)
	}
}

func TestMissingRemoteSchemaIsSkippedNotFailed(t *testing.T) {
	catalog := newRemoteCatalog(t, nil)
	f := fetcherFor(t, catalog, 5*time.Second, true)
	require.NoError(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"))
	location := catalog.server.URL + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"
	r := validationOptions{version: "1.35.0", locations: []string{location}, transport: catalog.server.Client().Transport}.validate(strings.NewReader(probeConfigMap))
	require.Empty(t, r.Reason)
	require.Equal(t, 1, r.Skipped)
	require.Zero(t, r.Invalid)
}

func TestSchemaDialRefusesSpecialUseAddresses(t *testing.T) {
	for _, address := range []string{
		"100.64.0.1:443", "100.100.100.200:80", "198.18.0.1:443", "192.0.0.1:443",
		"0.1.2.3:443", "240.0.0.1:443", "255.255.255.255:443",
		"[2002::1]:443", "[64:ff9b::7f00:1]:443", "[64:ff9b:1::1]:443",
		"[2001::1]:443", "[2001:db8::1]:443", "[100::1]:443", "[3fff::1]:443", "[5f00::1]:443", "[fec0::1]:443",
		"[::ffff:100.64.0.1]:443",
	} {
		require.ErrorIs(t, checkDialAddress("tcp", address, nil), errSchemaRefused, address)
	}
	for _, address := range []string{"8.8.8.8:443", "1.1.1.1:443", "100.63.255.255:443", "100.128.0.1:443", "[2606:4700::1111]:443", "[2001:4860:4860::8888]:443"} {
		require.NoError(t, checkDialAddress("tcp", address, nil), address)
	}
}
