package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestValidationNamesTheRefusedAddress(t *testing.T) {
	catalog := newRemoteCatalog(t, map[string]map[string]any{"/pinned/v1.35.0-standalone/configmap-v1.json": {"type": "object"}})
	location := localhostURL(t, catalog.server) + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"
	f, err := newSchemaFetcher([]string{location}, 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(f.close)
	trustServer(t, f, catalog.server)
	err = f.prepareSchemas("ConfigMap", "v1", "1.35.0")
	// "localhost" resolves to ::1 or 127.0.0.1 depending on the host.
	require.Regexp(t, `^schema host resolved to blocked address (::1|127\.0\.0\.1); networks that use fake-IP proxies \(198\.18\.0\.0/15\) or shared address space \(100\.64\.0\.0/10\) can hit this$`, err.Error())
	require.ErrorIs(t, err, errSchemaRefused)
	require.Zero(t, catalog.requests.Load(), "loopback server requests")

	r := validationOptions{version: "1.35.0", locations: []string{location}}.validate(strings.NewReader(probeConfigMap))
	require.Equal(t, err.Error(), r.Reason)
}

func requireBlockedAddress(t *testing.T, err error) {
	t.Helper()
	var blocked *blockedAddressError
	require.ErrorAs(t, err, &blocked)
	require.ErrorIs(t, err, errSchemaRefused)
	require.Contains(t, err.Error(), "schema host resolved to blocked address ")
}
