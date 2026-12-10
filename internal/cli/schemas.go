package cli

// renovate: datasource=git-refs packageName=https://github.com/yannh/kubernetes-json-schema currentValue=master
const kubernetesSchemaCommit = "e62c03bd5a52fd34ff6ac28d083e2a300e0ae7c1"

// renovate: datasource=git-refs packageName=https://github.com/datreeio/CRDs-catalog currentValue=main
const crdSchemaCommit = "d2e317b7e8745be8edec578f8fab731be1a4a345"

func defaultSchemaLocations() []string {
	return []string{
		"https://raw.githubusercontent.com/yannh/kubernetes-json-schema/" + kubernetesSchemaCommit + "/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json",
		"https://raw.githubusercontent.com/datreeio/CRDs-catalog/" + crdSchemaCommit + "/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json",
	}
}
