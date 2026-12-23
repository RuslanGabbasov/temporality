package storage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// The deletion every sweeper under the sandbox root uses: a tree the sandbox
// user cannot unlink must be made removable, not reported as removed. Agents
// export GOPATH/GOMODCACHE into /scratch and Go's module cache creates its
// directories mode 0555 — plain os.RemoveAll fails on those with EACCES, and
// the swallowed error is what let gigabytes of scratch accumulate while the
// kernel logged «removed 0».
func TestRemoveTreeWritableDeletesReadOnlyTrees(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes read-only directories anyway")
	}
	root := t.TempDir()
	tree := filepath.Join(root, "run-gomod")
	modDir := filepath.Join(tree, "go", "pkg", "mod", "example.com", "m@v1")
	require.NoError(t, os.MkdirAll(modDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(modDir, "lib.go"), []byte("package m"), 0o444))
	for _, dir := range []string{modDir, filepath.Dir(modDir), filepath.Join(tree, "go", "pkg", "mod")} {
		require.NoError(t, os.Chmod(dir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}

	// The plain removal fails on exactly this shape — the premise of the fix.
	require.Error(t, os.RemoveAll(tree), "a mode-0555 tree must defeat a plain RemoveAll")

	require.NoError(t, RemoveTreeWritable(tree))
	_, err := os.Stat(tree)
	require.True(t, os.IsNotExist(err), "the read-only tree must be gone")
}

// A missing tree is success, not an error: a sweep that races another sweep
// must not report a failure for work already done.
func TestRemoveTreeWritableOnMissingPathIsNil(t *testing.T) {
	require.NoError(t, RemoveTreeWritable(filepath.Join(t.TempDir(), "nope")))
}
