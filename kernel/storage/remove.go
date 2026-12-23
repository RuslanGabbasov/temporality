package storage

import (
	"io/fs"
	"os"
	"path/filepath"
)

// RemoveTreeWritable deletes a disposable tree, retrying once after making it
// owner-writable. Every deletion path under the sandbox root needs this — the
// periodic run-scratch sweep, the operator's manual sweep and the retention
// sweeper — because os.RemoveAll alone fails on trees the sandbox user cannot
// unlink, and a deletion that fails every time is indistinguishable from one
// that was never attempted.
//
// The case that motivated it: agents routinely export GOPATH/GOMODCACHE into
// /scratch, and Go's module cache creates its directories mode 0555. Every
// removal of such a tree failed with EACCES, silently, on every pass, while
// the kernel logged «removed 0» and the disk filled up with gigabytes of it.
//
// Only directories block the removal of their contents, and everything under
// the sandbox root that reaches this function is disposable by contract, so
// widening the mode before the retry cannot lose anything meant to survive. A
// tree that still will not go (root-owned files from a sysbox run) returns its
// real error for the caller to log and count, instead of being reported as
// removed.
func RemoveTreeWritable(path string) error {
	err := os.RemoveAll(path)
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		switch {
		case d.IsDir():
			_ = os.Chmod(p, 0o700)
		case d.Type().IsRegular():
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	if retryErr := os.RemoveAll(path); retryErr != nil && !os.IsNotExist(retryErr) {
		return retryErr
	}
	return nil
}
