//go:build !unix

package cli

import "io/fs"

// ownedBy always reports false: without a numeric owner, the sweep keeps every directory.
func ownedBy(fs.FileInfo, int) bool { return false }
