package cli

// renovate: datasource=git-refs packageName=https://github.com/yannh/kubernetes-json-schema currentValue=master
const kubernetesSchemaCommit = "d1c4696e4196b30341bd6831f1eaead0585ce936"

// renovate: datasource=git-refs packageName=https://github.com/datreeio/CRDs-catalog currentValue=main
const crdSchemaCommit = "30883252474b5f2f5eba6a187d7bdc40da0678da"

func kubernetesSchemaLocation() string {
	return "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/" + kubernetesSchemaCommit + "/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json"
}

func crdCatalogLocation() string {
	return "https://raw.githubusercontent.com/datreeio/CRDs-catalog/" + crdSchemaCommit + "/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"
}

func defaultSchemaLocations() []string {
	return []string{kubernetesSchemaLocation(), crdCatalogLocation()}
}
