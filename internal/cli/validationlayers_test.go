package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

type layerCase struct {
	name string
	doc  string
}

// validThroughSignatureChecks reports whether the header decodes and
// kubeconform's Signature() agrees with it and is a plain name, so only the
// variant-key scan can reject the document.
func validThroughSignatureChecks(t *testing.T, doc string) bool {
	t.Helper()
	var n yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(doc), &n))
	node := n.Content[0]
	var header struct {
		Kind       string `yaml:"kind"`
		APIVersion string `yaml:"apiVersion"`
	}
	if node.Decode(&header) != nil {
		return false
	}
	raw, err := yaml.Marshal(node)
	require.NoError(t, err)
	kind, apiVersion, err := kubeconformIdentity(raw)
	return err == nil && kind == header.Kind && apiVersion == header.APIVersion && plainResourceName(kind, apiVersion)
}

func TestVariantKeyScanRejectsWhatTheSignatureChecksAccept(t *testing.T) {
	for _, tc := range []layerCase{
		{"KIND beside exact kind", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\nKIND: Service\n"},
		{"merge of a mapping with KIND", "d: &d {KIND: Service}\n<<: *d\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"},
		{"merge sequence with KIND in the first mapping", "a: &a {KIND: Service}\nb: &b {x: 1}\n<<: [*a, *b]\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"},
		{"merge sequence with KIND in the second mapping", "a: &a {x: 1}\nb: &b {KIND: Service}\n<<: [*a, *b]\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"},
		{"alias key KIND", "k: &k KIND\napiVersion: v1\nkind: ConfigMap\n*k : Service\nmetadata: {name: a}\n"},
		{"binary Kind key", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n!!binary S2luZA==: Service\n"},
		{"long s apiVersion with the same value", "apiVersion: v1\nkind: ConfigMap\n\"apiver\u017Fion\": v1\nmetadata: {name: a}\n"},
		{"Kelvin sign Kind with the same value", "apiVersion: v1\nkind: ConfigMap\n\"\u212Aind\": ConfigMap\nmetadata: {name: a}\n"},
		{"merge nested past the depth limit", mergeChain(120)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, validThroughSignatureChecks(t, tc.doc), "the Signature checks must accept this document")
			r := validationOptions{version: "1.35.0", locations: []string{"testdata/schemas"}}.validate(strings.NewReader(tc.doc))
			require.Equal(t, 1, r.Checked)
			require.Equal(t, 1, r.Invalid, "%+v", r)
		})
	}
	t.Run("merge nested within the depth limit", func(t *testing.T) {
		doc := mergeChain(5)
		r := validationOptions{version: "1.35.0", locations: []string{"testdata/schemas"}}.validate(strings.NewReader(doc))
		require.Equal(t, 1, r.Checked)
		require.Zero(t, r.Invalid, "%+v", r)
	})
}

// mergeChain builds a document whose header merges through n nested mappings
// that only add an unrelated key.
func mergeChain(n int) string {
	var b strings.Builder
	b.WriteString("a0: &a0 {x: 1}\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "a%d: &a%d {<<: *a%d}\n", i, i, i-1)
	}
	fmt.Fprintf(&b, "<<: *a%d\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n", n)
	return b.String()
}

// validThroughVariantKeyScan reports whether the variant-key scan accepts the
// document, so only the Signature checks can reject it.
func validThroughVariantKeyScan(t *testing.T, doc string) bool {
	t.Helper()
	var n yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(doc), &n))
	return n.Content[0].Kind == yaml.MappingNode && !hasVariantIdentityKey(n.Content[0])
}

func TestSignatureChecksRejectWhatTheVariantKeyScanAccepts(t *testing.T) {
	for _, tc := range []struct {
		layerCase
		message string
	}{
		{layerCase{"kubeconform reads a different kind from a duplicate key", "apiVersion: v1\nkind: ConfigMap\nkind: ../../outside/evil\nmetadata: {name: a}\n"}, notPlainName},
		{layerCase{"duplicate apiVersion", "apiVersion: v1\napiVersion: ../../outside\nkind: ConfigMap\nmetadata: {name: a}\n"}, notPlainName},
		{layerCase{"kubeconform cannot convert a .inf value", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\nx: .inf\n"}, couldNotParse},
		{layerCase{"kubeconform cannot convert a .nan value", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\nx: .nan\n"}, couldNotParse},
		{layerCase{"missing kind", "apiVersion: v1\nmetadata: {name: a}\n"}, notPlainName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, validThroughVariantKeyScan(t, tc.doc), "the variant-key scan must accept this document")
			canary := newLoopbackCanary(t)
			r := validationOptions{version: "1.35.0", locations: []string{canary.schemas}}.validate(strings.NewReader(probeConfigMap + "---\n" + tc.doc))
			require.Zero(t, canary.hits.Load(), "loopback canary requests")
			require.Equal(t, 2, r.Checked)
			require.Equal(t, 1, r.Invalid, "%+v", r)
			require.Len(t, r.Errors, 1)
			require.Equal(t, tc.message, r.Errors[0].Message)
		})
	}
}

func TestSignatureAgreementRejectsMergedExactIdentityKeys(t *testing.T) {
	for _, tc := range []layerCase{
		{"merge overrides exact kind", "apiVersion: v1\nkind: ConfigMap\n<<: {kind: ../../outside/evil}\nmetadata: {name: a}\n"},
		{"merge overrides exact kind with a plain kind", "apiVersion: v1\nkind: ConfigMap\n<<: {kind: Service}\nmetadata: {name: a}\n"},
		{"merge overrides exact apiVersion", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n<<: {apiVersion: ../../outside}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.True(t, validThroughVariantKeyScan(t, tc.doc), "the variant-key scan must accept this document")
			require.False(t, validThroughSignatureChecks(t, tc.doc), "kubeconform's Signature() must disagree with the header")
			canary := newLoopbackCanary(t)
			r := validationOptions{version: "1.35.0", locations: []string{canary.schemas}}.validate(strings.NewReader(probeConfigMap + "---\n" + tc.doc))
			require.Zero(t, canary.hits.Load(), "loopback canary requests")
			require.Equal(t, 2, r.Checked)
			require.Equal(t, 1, r.Invalid, "%+v", r)
			require.Len(t, r.Errors, 1)
			require.Equal(t, notPlainName, r.Errors[0].Message)
		})
	}
}
