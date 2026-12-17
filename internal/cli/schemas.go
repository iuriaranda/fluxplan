package cli

// renovate: datasource=git-refs packageName=https://github.com/yannh/kubernetes-json-schema currentValue=master
const kubernetesSchemaCommit = "e62c03bd5a52fd34ff6ac28d083e2a300e0ae7c1"

// renovate: datasource=git-refs packageName=https://github.com/datreeio/CRDs-catalog currentValue=main
const crdSchemaCommit = "3b743852b824013b4c6f16fbe7668882adb3e9af"

func kubernetesSchemaLocation() string {
	return "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/" + kubernetesSchemaCommit + "/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json"
}

func crdCatalogLocation() string {
	return "https://raw.githubusercontent.com/datreeio/CRDs-catalog/" + crdSchemaCommit + "/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
}

func defaultSchemaLocations() []string {
	return []string{kubernetesSchemaLocation(), crdCatalogLocation()}
}
