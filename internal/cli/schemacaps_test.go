package cli

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// missingRefSchema references count distinct documents that do not exist.
func missingRefSchema(count int) map[string]any {
	refs := make([]any, 0, count)
	for i := range count {
		refs = append(refs, map[string]any{"$ref": fmt.Sprintf("missing-%05d.json", i)})
	}
	return map[string]any{"type": "object", "allOf": refs}
}

func TestMissingSchemasCountTowardTheDocumentCap(t *testing.T) {
	t.Run("local", func(t *testing.T) {
		mirror := t.TempDir()
		writeSchema(t, filepath.Join(mirror, "v1.35.0-standalone", "configmap-v1.json"), missingRefSchema(5))
		f, err := newSchemaFetcher([]string{mirror}, 0)
		require.NoError(t, err)
		defer f.close()
		f.maxDocuments = 3
		require.ErrorIs(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"), errSchemaLimit)

		f, err = newSchemaFetcher([]string{mirror}, 0)
		require.NoError(t, err)
		defer f.close()
		f.maxDocuments = 6
		require.NoError(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"))
		require.Equal(t, 6, f.documents)
	})
	t.Run("remote 404", func(t *testing.T) {
		catalog := newRemoteCatalog(t, map[string]map[string]any{
			"/pinned/v1.35.0-standalone/configmap-v1.json": missingRefSchema(5),
		})
		f := fetcherFor(t, catalog, 5*time.Second, true)
		f.maxDocuments = 3
		require.ErrorIs(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"), errSchemaLimit)

		f = fetcherFor(t, catalog, 5*time.Second, true)
		f.maxDocuments = 6
		require.NoError(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"))
		require.Equal(t, 6, f.documents)
	})
}

func TestSchemaLimitDefaults(t *testing.T) {
	require.Equal(t, 10000, defaultMaxSchemaDocuments)
	require.Equal(t, int64(512<<20), int64(defaultMaxSchemaTotalBytes))
	require.Equal(t, 32<<20, maxSchemaBytes)
	require.Equal(t, 30*time.Second, defaultSchemaTimeout)

	f, err := newSchemaFetcher([]string{"testdata/schemas"}, 0)
	require.NoError(t, err)
	defer f.close()
	require.Equal(t, 10000, f.maxDocuments)
	require.Equal(t, int64(512<<20), f.maxTotalBytes)
	require.Equal(t, 30*time.Second, f.timeout)
	require.Equal(t, 30*time.Second, f.client.Timeout)
	transport, ok := f.client.Transport.(*http.Transport)
	require.True(t, ok)
	require.Equal(t, 30*time.Second, transport.TLSHandshakeTimeout)
}

func TestSchemaMirrorFilesArePrivate(t *testing.T) {
	old := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(old) })
	t.Setenv("TMPDIR", t.TempDir())
	catalog := newRemoteCatalog(t, map[string]map[string]any{
		"/pinned/v1.35.0-standalone/configmap-v1.json": {"$ref": "_definitions.json"},
		"/pinned/v1.35.0-standalone/_definitions.json": {"type": "object"},
	})
	f := fetcherFor(t, catalog, 5*time.Second, true)
	require.NoError(t, f.prepareSchemas("ConfigMap", "v1", "1.35.0"))
	root := filepath.Join(f.cache, "remote-0", "v1.35.0-standalone")
	for _, name := range []string{"configmap-v1.json", "_definitions.json"} {
		info, err := os.Stat(filepath.Join(root, name))
		require.NoError(t, err, name)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
	}
	for dir := root; dir != f.cache; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		require.NoError(t, err, dir)
		require.Equal(t, os.FileMode(0o700), info.Mode().Perm(), dir)
	}
}

func TestSchemaCacheCreationSweepsStaleSchemaCaches(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	stale := filepath.Join(root, schemaCachePrefix+"stale")
	fresh := filepath.Join(root, schemaCachePrefix+"fresh")
	for _, dir := range []string{stale, fresh} {
		require.NoError(t, os.Mkdir(dir, 0o700))
	}
	old := time.Now().Add(-25 * time.Hour)
	require.NoError(t, os.Chtimes(stale, old, old))

	f, err := newSchemaFetcher([]string{"testdata/schemas"}, 0)
	require.NoError(t, err)
	defer f.close()
	_, err = f.cacheDir()
	require.NoError(t, err)
	require.NoDirExists(t, stale)
	require.DirExists(t, fresh)
}
