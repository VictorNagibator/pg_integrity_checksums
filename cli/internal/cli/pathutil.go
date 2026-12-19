package cli

import (
	"os"
	"path/filepath"
)

// sameFilePath reports whether two output/input paths resolve to the same
// file. It prevents opening a report path that would truncate a baseline.
func sameFilePath(a, b string) bool {
	if a == "" || a == "-" || b == "" || b == "-" {
		return false
	}
	aa, errA := filepath.Abs(a)
	bb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	if filepath.Clean(aa) == filepath.Clean(bb) {
		return true
	}
	// Two names of one file: a symbolic or hard link.
	infoA, errA := os.Stat(aa)
	infoB, errB := os.Stat(bb)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}
