package cli

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestValidationExpandsListsTheWayKubeconformDoesAtEveryDepth checks that a
// List nested in another List is expanded the way kubeconform expands it,
// including an "Items" key spelled differently, so the leaf's kind is checked.
func TestValidationExpandsListsTheWayKubeconformDoesAtEveryDepth(t *testing.T) {
	const evil = "../../outside/evil"
	leaf := "{apiVersion: v1, kind: " + evil + "}"
	for _, tc := range []struct {
		name string
		doc  string
	}{
		{"nested List with Items", "kind: list\nmetadata: {name: outer}\nitems:\n- apiVersion: v1\n  kind: list\n  metadata: {name: inner}\n  Items:\n  - " + leaf + "\n"},
		{"nested List with long s items", "kind: list\nmetadata: {name: outer}\nitems:\n- apiVersion: v1\n  kind: list\n  metadata: {name: inner}\n  item\u017F:\n  - " + leaf + "\n"},
		{"nested List, both with apiVersion", "apiVersion: v1\nkind: list\nitems:\n- apiVersion: v1\n  kind: list\n  Items:\n  - " + leaf + "\n"},
		{"three levels deep", "kind: list\nitems:\n- apiVersion: v1\n  kind: list\n  items:\n  - apiVersion: v1\n    kind: list\n    Items:\n    - " + leaf + "\n"},
		{"top-level items: x plus Items", "apiVersion: v1\nkind: list\nitems: x\nItems:\n- " + leaf + "\n"},
		{"top-level long s items", "apiVersion: v1\nkind: List\nitem\u017F:\n- " + leaf + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canary := newLoopbackCanary(t)
			r := validationOptions{version: "1.35.0", locations: []string{canary.schemas}}.validate(strings.NewReader(probeConfigMap + "---\n" + tc.doc))
			require.Zero(t, canary.hits.Load(), "loopback canary requests")
			require.Empty(t, r.Reason)
			require.Positive(t, r.Invalid, "%+v", r)
		})
	}
}

func TestValidationRejectsBinaryIdentityKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  string
	}{
		{"binary Kind beside exact kind", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n!!binary S2luZA==: ../../outside/evil\n"},
		{"binary Kind only", "apiVersion: v1\n!!binary S2luZA==: ConfigMap\nmetadata: {name: a}\n"},
		{"binary APIVERSION", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n!!binary QVBJVkVSU0lPTg==: ../../outside\n"},
		{"binary Kind inside List item", "apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n  metadata: {name: a}\n  !!binary S2luZA==: x\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canary := newLoopbackCanary(t)
			r := validationOptions{version: "1.35.0", locations: []string{canary.schemas}}.validate(strings.NewReader(probeConfigMap + "---\n" + tc.doc))
			require.Zero(t, canary.hits.Load(), "loopback canary requests")
			require.Equal(t, 2, r.Checked)
			require.Equal(t, 1, r.Invalid, "%+v", r)
			require.Len(t, r.Errors, 1)
			require.Equal(t, "resource kind/apiVersion is not a plain name", r.Errors[0].Message)
		})
	}
	t.Run("binary key that is not an identity key", func(t *testing.T) {
		doc := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {!!binary a2V5: v}\n"
		r := validationOptions{version: "1.35.0", locations: []string{"testdata/schemas"}}.validate(strings.NewReader(doc))
		require.Equal(t, 1, r.Checked)
		require.Zero(t, r.Invalid, "%+v", r)
	})
}

func TestValidationStopsWhenAListItemCannotLoadItsSchema(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  string
	}{
		{"List kubeconform expands", "apiVersion: v1\nkind: List\nItems:\n- apiVersion: v1\n  kind: ConfigMap\n  metadata: {name: a}\n"},
		{"List without apiVersion", "kind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n  metadata: {name: a}\n"},
		{"nested List", "kind: list\nitems:\n- apiVersion: v1\n  kind: List\n  Items:\n  - apiVersion: v1\n    kind: ConfigMap\n    metadata: {name: a}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := newRemoteCatalog(t, nil)
			catalog.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			})
			location := catalog.server.URL + "/pinned/{{.NormalizedKubernetesVersion}}-standalone/{{.ResourceKind}}{{.KindSuffix}}.json"
			r := validationOptions{version: "1.35.0", locations: []string{location}, transport: catalog.server.Client().Transport}.validate(strings.NewReader(tc.doc))
			require.Equal(t, "schemas could not be downloaded", r.Reason)
			require.Empty(t, r.Errors)
		})
	}
}
