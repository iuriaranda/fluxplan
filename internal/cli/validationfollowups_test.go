package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func validateOne(doc string) *validationReport {
	return validationOptions{version: "1.35.0", locations: []string{"testdata/schemas"}}.validate(strings.NewReader(doc))
}

// kubeconform re-marshals each List item and ignores the error for characters
// that sigs.k8s.io/yaml refuses. The item would vanish without the reject.
func TestListItemKubeconformCannotReMarshalIsRejected(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"DEL", `a\x7fb`},
		{"first C1 control", `a\u0080b`},
		{"last C1 control", `a\u009fb`},
		{"U+FFFE", `a\ufffeb`},
		{"U+FFFF", `a\uffffb`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := "apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n  metadata: {name: b}\n  data: {x: \"" + tc.value + "\"}\n"
			r := validateOne(doc)
			require.Equal(t, 1, r.Checked, "%+v", r)
			require.Equal(t, 1, r.Invalid, "%+v", r)
			require.Len(t, r.Errors, 1)
			require.Equal(t, "resource could not be parsed", r.Errors[0].Message)
		})
	}
}

// A name over 253 bytes or a namespace over 63 bytes is not repeated in the
// report, because it cannot be a Kubernetes name.
func TestRejectedResourceIdentityKeepsOnlyNamesOfValidLength(t *testing.T) {
	for _, tc := range []struct {
		name, namespace, object string
		keepName, keepNamespace bool
	}{
		{"name at 253", "", strings.Repeat("a", 253), true, false},
		{"name at 254", "", strings.Repeat("a", 254), false, false},
		{"namespace at 63", strings.Repeat("n", 63), "a", true, true},
		{"namespace at 64", strings.Repeat("n", 64), "a", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The fragment in apiVersion makes the resource not a plain name.
			doc := fmt.Sprintf("apiVersion: \"v1#x\"\nkind: ConfigMap\nmetadata: {name: %s, namespace: %s}\n", tc.object, tc.namespace)
			if tc.namespace == "" {
				doc = fmt.Sprintf("apiVersion: \"v1#x\"\nkind: ConfigMap\nmetadata: {name: %s}\n", tc.object)
			}
			r := validateOne(doc)
			require.Len(t, r.Errors, 1, "%+v", r)
			require.Equal(t, "ConfigMap", r.Errors[0].Kind)
			require.Equal(t, notPlainName, r.Errors[0].Message)
			if tc.keepName {
				require.Equal(t, tc.object, r.Errors[0].Name)
			} else {
				require.Empty(t, r.Errors[0].Name)
			}
			if tc.keepNamespace {
				require.Equal(t, tc.namespace, r.Errors[0].Namespace)
			} else {
				require.Empty(t, r.Errors[0].Namespace)
			}
		})
	}
}
