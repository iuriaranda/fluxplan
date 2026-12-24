package cli

// renovate: datasource=git-refs packageName=https://github.com/yannh/kubernetes-json-schema currentValue=master
const kubernetesSchemaCommit = "d1c4696e4196b30341bd6831f1eaead0585ce936"

// renovate: datasource=git-refs packageName=https://github.com/datreeio/CRDs-catalog currentValue=main
const crdSchemaCommit = "949aa8790a8382b195262b7b0655f7c91989fb62"

func kubernetesSchemaLocation() string {
	return "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/" + kubernetesSchemaCommit + "/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json"
}

func crdCatalogLocation() string {
	return "https://raw.githubusercontent.com/datreeio/CRDs-catalog/" + crdSchemaCommit + "/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
}

func defaultSchemaLocations() []string {
	return []string{kubernetesSchemaLocation(), crdCatalogLocation()}
}
