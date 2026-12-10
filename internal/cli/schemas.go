package cli

// renovate: datasource=git-refs packageName=https://github.com/yannh/kubernetes-json-schema currentValue=master
const kubernetesSchemaCommit = "8f3a9bddccbbf525cf0ec3580f752659011e1fa8"

// renovate: datasource=git-refs packageName=https://github.com/datreeio/CRDs-catalog currentValue=main
const crdSchemaCommit = "b47880ea17febcd167ee477066b2dee882a5c37a"

func defaultSchemaLocations() []string {
	return []string{
		"https://raw.githubusercontent.com/yannh/kubernetes-json-schema/" + kubernetesSchemaCommit + "/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json",
		"https://raw.githubusercontent.com/datreeio/CRDs-catalog/" + crdSchemaCommit + "/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json",
	}
}
