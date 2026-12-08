package cli

import (
	"regexp"
	"strings"
)

// Plain names keep kubeconform's schema URL inside the configured catalog:
// raw.githubusercontent.com answers ".." segments with a redirect to the
// cleaned path, so a kind or group containing "../" could load any repository.
var (
	plainKind    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)
	plainVersion = regexp.MustCompile(`^v[0-9]+((alpha|beta)[0-9]+)?$`)
	dnsLabel     = `[a-z0-9]([-a-z0-9]*[a-z0-9])?`
	plainGroup   = regexp.MustCompile(`^` + dnsLabel + `(\.` + dnsLabel + `)*$`)
)

// plainResourceName reports whether kind and apiVersion (group/version or
// version) are plain names that cannot change the schema URL path.
func plainResourceName(kind, apiVersion string) bool {
	if !plainKind.MatchString(kind) {
		return false
	}
	group, version, grouped := strings.Cut(apiVersion, "/")
	if grouped {
		if !plainGroup.MatchString(group) {
			return false
		}
	} else {
		version = group
	}
	return plainVersion.MatchString(version)
}
