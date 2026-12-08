package cli

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPlainResourceNames(t *testing.T) {
	for _, tt := range []struct {
		kind, apiVersion string
		ok               bool
	}{
		{"ConfigMap", "v1", true},
		{"Deployment", "apps/v1", true},
		{"Kustomization", "kustomize.toolkit.fluxcd.io/v1", true},
		{"Widget", "example.org/v1beta1", true},
		{"Widget", "example.org/v2alpha3", true},
		{"../../../../../datreeio/CRDs-catalog/main/kustomize.toolkit.fluxcd.io/kustomization", "x/v1", false},
		{"ConfigMap", "../../v1", false},
		{"ConfigMap", "..%2f..%2fv1", false},
		{"Config Map", "v1", false},
		{"", "v1", false},
		{"ConfigMap", "", false},
		{"ConfigMap", "v1/extra/v2", false},
		{"ConfigMap", "Example.org/v1", false},
		{"ConfigMap", "example..org/v1", false},
		{"ConfigMap", "1", false},
	} {
		require.Equal(t, tt.ok, plainResourceName(tt.kind, tt.apiVersion), "%q %q", tt.kind, tt.apiVersion)
	}
}
