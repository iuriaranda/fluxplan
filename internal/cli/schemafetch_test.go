package cli

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
}

func newRemoteCatalog(t *testing.T, schemas map[string]map[string]any) *remoteCatalog {
	t.Helper()
	catalog := &remoteCatalog{schemas: schemas}
	catalog.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		catalog.requests.Add(1)
		if catalog.stall {
			<-r.Context().Done()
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
	require.ErrorIs(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"), errSchemaDownload)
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
