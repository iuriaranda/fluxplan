package cli

// renovate: datasource=git-refs packageName=https://github.com/yannh/kubernetes-json-schema currentValue=master
const kubernetesSchemaCommit = "e62c03bd5a52fd34ff6ac28d083e2a300e0ae7c1"

// renovate: datasource=git-refs packageName=https://github.com/datreeio/CRDs-catalog currentValue=main
const crdSchemaCommit = "b47880ea17febcd167ee477066b2dee882a5c37a"

func kubernetesSchemaLocation() string {
	return "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/" + kubernetesSchemaCommit + "/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json"
}

func crdCatalogLocation() string {
	return "https://raw.githubusercontent.com/datreeio/CRDs-catalog/" + crdSchemaCommit + "/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
}

func defaultSchemaLocations() []string {
	return []string{kubernetesSchemaLocation(), crdCatalogLocation()}
}
