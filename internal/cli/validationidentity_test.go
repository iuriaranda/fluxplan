package cli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidationRejectionRecordsSafeResourceIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		doc  string
		want validationError
	}{
		{
			"variant identity key",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: variant-cm, namespace: demo}\nKIND: x\n",
			validationError{Kind: "ConfigMap", Namespace: "demo", Name: "variant-cm", Message: notPlainName},
		},
		{
			"kind is not a plain name",
			"apiVersion: v1\nkind: ../../outside/evil\nmetadata: {name: traversal-cm, namespace: demo}\n",
			validationError{Namespace: "demo", Name: "traversal-cm", Message: notPlainName},
		},
		{
			"name is not a plain name",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: \"../../nm\", namespace: demo}\nKIND: x\n",
			validationError{Kind: "ConfigMap", Namespace: "demo", Message: notPlainName},
		},
		{
			"kubeconform cannot convert the document",
			"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: inf-cm}\nx: .inf\n",
			validationError{Kind: "ConfigMap", Name: "inf-cm", Message: couldNotParse},
		},
		{
			"document is not a mapping",
			"- a\n- b\n",
			validationError{Message: couldNotParse},
		},
		{
			"duplicate kind with the same plain value",
			"apiVersion: v1\nkind: ConfigMap\nkind: ConfigMap\nmetadata: {name: dup-cm}\n",
			validationError{Kind: "ConfigMap", Name: "dup-cm", Message: notPlainName},
		},
		{
			"duplicate kind with different values",
			"apiVersion: v1\nkind: ConfigMap\nkind: Service\nmetadata: {name: dup-cm}\n",
			validationError{Name: "dup-cm", Message: notPlainName},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := validationOptions{version: "1.35.0", locations: []string{"testdata/schemas"}}.validate(strings.NewReader(tc.doc))
			require.Equal(t, 1, r.Checked)
			require.Equal(t, 1, r.Invalid, "%+v", r)
			require.Equal(t, []validationError{tc.want}, r.Errors)
		})
	}
}
