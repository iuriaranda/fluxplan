package cli

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

const mergeRejected = "resource uses a YAML merge key"

// invalidItem is a ConfigMap whose data is invalid on its own: without a
// merge, validation reports one invalid resource.
const invalidItem = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {x: 1}\n"

func yamlIndent(doc, prefix string) string {
	lines := strings.Split(strings.TrimSuffix(doc, "\n"), "\n")
	return prefix + strings.Join(lines, "\n"+prefix) + "\n"
}

// list wraps a document as the only item of a List.
func list(item string) string {
	return "apiVersion: v1\nkind: List\nitems:\n" + "- " + strings.TrimPrefix(yamlIndent(item, "  "), "  ")
}

func requireRejectedAsMerge(t *testing.T, doc string) {
	t.Helper()
	r := validateOne(doc)
	require.Equal(t, 1, r.Checked, "%+v", r)
	require.Equal(t, 1, r.Invalid, "%+v", r)
	require.Len(t, r.Errors, 1)
	require.Equal(t, mergeRejected, r.Errors[0].Message)
}

func TestInvalidConfigMapIsInvalidWithoutAMerge(t *testing.T) {
	r := validateOne(list(invalidItem))
	require.Equal(t, 1, r.Checked, "%+v", r)
	require.Equal(t, 1, r.Invalid, "%+v", r)
	require.Equal(t, "got number, want string", r.Errors[0].Message)
}

// kubeconform re-marshals each List item with the merge applied, so a merged
// kind: Secret turned an invalid ConfigMap into a skipped Secret.
func TestMergedKindInAListItemIsRejected(t *testing.T) {
	item := invalidItem + "<<: {kind: Secret}\n"
	for depth := 1; depth <= 3; depth++ {
		t.Run(fmt.Sprintf("depth %d", depth), func(t *testing.T) {
			doc := item
			for range depth {
				doc = list(doc)
			}
			requireRejectedAsMerge(t, doc)
		})
	}
}

func TestMergeKeyIsRejectedWhereverItAppears(t *testing.T) {
	for _, tc := range []layerCase{
		{"before the explicit keys", list("<<: {kind: Secret}\n" + invalidItem)},
		{"after the explicit keys", list(invalidItem + "<<: {kind: Secret}\n")},
		{"between the explicit keys", list("apiVersion: v1\n<<: {kind: Secret}\nkind: ConfigMap\nmetadata: {name: a}\ndata: {x: 1}\n")},
		{"sequence", list(invalidItem + "<<: [{kind: Secret}, {unrelated: 1}]\n")},
		{"sequence with the kind second", list(invalidItem + "<<: [{unrelated: 1}, {kind: Secret}]\n")},
		{"nested merge", list(invalidItem + "<<: {<<: {kind: Secret}}\n")},
		{"alias of an anchored mapping", list("base: &a {kind: Secret}\n" + invalidItem + "<<: *a\n")},
		{"alias of a mapping anchored outside the item", "defaults: &a {kind: Secret}\n" + list(invalidItem+"<<: *a\n")},
		{"explicit plain merge key", list(invalidItem + "!!merge <<: {kind: Secret}\n")},
		{"explicit single-quoted merge key", list(invalidItem + "!!merge '<<': {kind: Secret}\n")},
		{"verbatim merge tag", list(invalidItem + "!<tag:yaml.org,2002:merge> \"<<\": {kind: Secret}\n")},
		{"non-specific tag on a double-quoted merge key", list(invalidItem + "! \"<<\": {kind: Secret}\n")},
		{"non-specific tag on a single-quoted merge key", list(invalidItem + "! '<<': {kind: Secret}\n")},
		{"tagged merge key", list(invalidItem + "!!merge \"<<\": {kind: Secret}\n")},
		{"non-specific tag on a merge key", list(invalidItem + "! <<: {kind: Secret}\n")},
		{"non-specific tag on a merge key with an alias", "defaults: &a {kind: Secret}\n" + list(invalidItem+"! <<: *a\n")},
		{"non-specific tag on a merge key with no value", list(invalidItem + "! <<:\n")},
		{"tagged merge key with another spelling", list(invalidItem + "!!merge other: {kind: Secret}\n")},
		{"merge in an unrelated field", list(invalidItem + "extra: {<<: {kind: Secret}}\n")},
		{"merge in a later list item", "apiVersion: v1\nkind: List\nitems:\n- " + strings.TrimPrefix(yamlIndent(invalidItem, "  "), "  ") + "- " + strings.TrimPrefix(yamlIndent(invalidItem+"<<: {kind: Secret}\n", "  "), "  ")},
		{"merged kind List carrying items", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n<<: {kind: List, items: [{apiVersion: v1, kind: ConfigMap, metadata: {name: b}, data: {x: 1}}]}\n"},
		{"merged kind override to a plain kind", "apiVersion: v1\nkind: ConfigMap\n<<: {kind: Service}\nmetadata: {name: a}\n"},
		{"merged apiVersion override", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n<<: {apiVersion: ../../outside}\n"},
		{"merged empty kind after the explicit kind", "apiVersion: v1\nkind: ConfigMap\n<<: {kind: ''}\nmetadata: {name: a}\n"},
		{"merged KIND", "d: &d {KIND: Service}\n<<: *d\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n"},
		{"merged chain of aliases", mergeChain(5)},
		{"merged chain of aliases past 100", mergeChain(120)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireRejectedAsMerge(t, tc.doc)
		})
	}
}

// A document with a merge key is one invalid resource, whatever else it holds.
func TestMergeKeyRejectsTheWholeDocument(t *testing.T) {
	doc := "apiVersion: v1\nkind: List\nitems:\n" +
		"- " + strings.TrimPrefix(yamlIndent(invalidItem, "  "), "  ") +
		"- " + strings.TrimPrefix(yamlIndent(invalidItem+"<<: {kind: Secret}\n", "  "), "  ")
	requireRejectedAsMerge(t, doc)
}

func TestMergeKeyDoesNotHideOtherDocuments(t *testing.T) {
	r := validateOne(probeConfigMap + "---\n" + list(invalidItem+"<<: {kind: Secret}\n") + "---\n" + probeConfigMap)
	require.Equal(t, 3, r.Checked, "%+v", r)
	require.Equal(t, 1, r.Invalid, "%+v", r)
	require.Equal(t, mergeRejected, r.Errors[0].Message)
}

func TestQuotedMergeKeyIsAnOrdinaryKey(t *testing.T) {
	for _, tc := range []layerCase{
		{"in data", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {\"<<\": value}\n"},
		{"in single quotes in data", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {'<<': value}\n"},
		{"in a label", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a, labels: {\"<<\": value}}\n"},
		{"as a value", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {x: \"<<\"}\n"},
		{"as a value in a List item", list("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {x: \"<<\"}\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := validateOne(tc.doc)
			require.Equal(t, 1, r.Checked, "%+v", r)
			require.Zero(t, r.Invalid, "%+v", r)
		})
	}
}

// kubeconform writes a quoted "<<" key back as a plain one when it re-marshals
// a List item, so the key becomes a real merge key after expansion. The check
// on the original document cannot see it, so the expanded item is checked too.
// Without that check, an item with no kind of its own took the merged kind:
// Secret and was skipped.
func TestQuotedMergeKeyInAListItemIsRejectedAfterExpansion(t *testing.T) {
	for name, doc := range map[string]string{
		"mapping value at the top of the item":   list(invalidItem + "'<<': {kind: Secret}\n"),
		"Kelvin sign Kind in the merged mapping": list(invalidItem + "'<<': {\"\u212Aind\": Secret}\n"),
		"mapping value in data":                  list("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {'<<': {x: 1}}\n"),
		"scalar value in data":                   list("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {'<<': value}\n"),
	} {
		t.Run(name, func(t *testing.T) {
			requireRejectedAsMerge(t, doc)
		})
	}
}

// An item with no kind or apiVersion of its own takes them from a merge that
// only exists after kubeconform expands the List.
func TestQuotedMergeKeyCannotSupplyAListItemsIdentity(t *testing.T) {
	const noIdentity = "metadata: {name: a}\ndata: {x: 1}\n"
	for name, item := range map[string]string{
		"missing kind with a merged kind Secret":   "apiVersion: v1\n" + noIdentity + "'<<': {kind: Secret}\n",
		"merged kind ConfigMap":                    "apiVersion: v1\n" + noIdentity + "'<<': {kind: ConfigMap}\n",
		"merged apiVersion on an item without one": "kind: ConfigMap\n" + noIdentity + "'<<': {apiVersion: v1}\n",
		"merged kind and apiVersion":               noIdentity + "'<<': {kind: Secret, apiVersion: v1}\n",
		"double-quoted key":                        "apiVersion: v1\n" + noIdentity + "\"<<\": {kind: Secret}\n",
	} {
		t.Run(name, func(t *testing.T) {
			requireRejectedAsMerge(t, list(item))
		})
	}
	t.Run("the item is not skipped as a Secret", func(t *testing.T) {
		r := validateOne(list("apiVersion: v1\n" + noIdentity + "'<<': {kind: Secret}\n"))
		require.NotZero(t, r.Checked, "%+v", r)
	})
}

func TestContainsMergeKeyDoesNotFollowAliases(t *testing.T) {
	// Every level doubles the aliases, so following them takes 2^40 steps.
	var doc strings.Builder
	doc.WriteString("l0: &l0 [x, x]\n")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&doc, "l%d: &l%d [*l%d, *l%d]\n", i, i, i-1, i-1)
	}
	var node yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(doc.String()), &node))
	done := make(chan bool, 1)
	go func() { done <- containsMergeKey(node.Content[0]) }()
	select {
	case found := <-done:
		require.False(t, found)
	case <-time.After(5 * time.Second):
		t.Fatal("containsMergeKey follows aliases")
	}
}
