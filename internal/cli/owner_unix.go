//go:build unix

package cli

import (
	"io/fs"
	"syscall"
)

// ownedBy reports whether the user owns the file.
func ownedBy(info fs.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid
}
