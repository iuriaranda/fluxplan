package cluster_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/iuriaranda/fluxplan/internal/cluster"
	"github.com/stretchr/testify/require"
)

func TestProbeDoesNotFollowRedirects(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/version":
			http.Redirect(w, r, "/redirected/version", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"gitVersion":"v1.35.0"}`))
		}
	}))
	t.Cleanup(server.Close)

	client, _, err := cluster.NewClient(writeConfig(t, server.URL, ""), 5*time.Second)
	require.NoError(t, err)
	result := client.Probe(t.Context())

	require.Equal(t, cluster.Unreachable, result.Kind)
	require.Equal(t, "the server answered HTTP 302", result.Reason)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"/version"}, paths, "the probe must not request the redirect target")
}
