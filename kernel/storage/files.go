package storage

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// File-level access to one project's storage areas (the browser behind
// docs/sandbox-storage.md §7.1). The tree snapshot answers "how big is it";
// these helpers answer "what is in here" — directory listings, file reads,
// uploads and deletes — under the same strict path rules.

// Area roots inside the sandbox storage root (must match ProjectTreeSnapshot).
const (
	AreaWorkspace = "workspace"
	AreaCache     = "cache"
	// AreaScratch is the run-scoped scratch (<root>/scratch/<project>/<run>/).
	// It is NOT a file-browser area (no ResolveAreaPath/ListDir) — it exists for
	// the storage inventory and the retention sweep only.
	AreaScratch = "scratch"
	// AreaWorktrees is the sweep-only target for stale agent-created git
	// worktrees inside a project workspace (superapp-90520, bug90520/wt-fix, …).
	// Like AreaScratch it is NOT a file-browser area. See worktrees.go for the
	// structural rules that make unattended worktree deletion defensible.
	AreaWorktrees = "worktrees"
)

// ValidArea reports whether the area selector is one of the two known roots.
func ValidArea(area string) error {
	if area != AreaWorkspace && area != AreaCache {
		return fmt.Errorf("area must be %q or %q", AreaWorkspace, AreaCache)
	}
	return nil
}

// ValidSweepArea reports whether the area selector is a valid retention-sweep
// target: the two browsable areas plus the run-scoped scratch, the regenerable
// build output and the stale git worktrees (none of the three is a file-browser
// area, so ValidArea alone must not accept them).
func ValidSweepArea(area string) error {
	if area == AreaScratch || area == AreaArtifacts || area == AreaWorktrees {
		return nil
	}
	return ValidArea(area)
}

// ResolveAreaPath maps a slash-separated relative path inside an area to an
// absolute host path, refusing everything that could escape: absolute paths,
// backslashes, "..", empty components, NUL bytes. An empty rel is the area
// root itself. The project id is validated first — it is a path component
// here, not just an identifier.
func ResolveAreaPath(root, project, area, rel string) (string, error) {
	if err := ValidProjectID(project); err != nil {
		return "", err
	}
	if err := ValidArea(area); err != nil {
		return "", err
	}
	clean := path.Clean(strings.TrimPrefix(filepath.ToSlash(rel), "/"))
	if clean == "." {
		clean = ""
	}
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "\x00") {
		return "", fmt.Errorf("path %q escapes the %s area", rel, area)
	}
	// Absolute-looking paths and backslashes are refused outright, not
	// silently re-rooted — the browser should never guess what the caller meant.
	if strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return "", fmt.Errorf("path %q is not a relative area path", rel)
	}
	base := filepath.Join(root, "projects", project)
	if area == AreaCache {
		base = filepath.Join(root, "cache", project)
	}
	return filepath.Join(base, filepath.FromSlash(clean)), nil
}

// FileEntry is one directory row: what the browser lists.
type FileEntry struct {
	Name    string     `json:"name"`
	Path    string     `json:"path"` // slash-separated, relative to the area root
	Dir     bool       `json:"dir"`
	Bytes   int64      `json:"bytes"`
	ModAt   *time.Time `json:"mod_at,omitempty"`
	Entries int        `json:"entries,omitempty"` // directories: child count
}

// ListDir lists one directory inside an area, directories first, both groups
// alphabetical — the shape a Finder-style tree expects for lazy loading.
// A missing area directory is a normal state, not an error: a project's
// workspace materializes at its first run, so the listing answers empty.
func ListDir(root, project, area, rel string) ([]FileEntry, error) {
	dir, err := ResolveAreaPath(root, project, area, rel)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []FileEntry{}, nil
		}
		return nil, err
	}
	result := make([]FileEntry, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		childRel := strings.TrimPrefix(path.Join(cleanRel(rel), name), "/")
		info, err := entry.Info()
		if err != nil {
			continue // raced with a delete — skip instead of failing the listing
		}
		item := FileEntry{Name: name, Path: childRel, Dir: entry.IsDir(), ModAt: timePtr(info.ModTime())}
		if entry.IsDir() {
			if children, err := os.ReadDir(filepath.Join(dir, name)); err == nil {
				item.Entries = len(children)
			}
			// Deliberately NOT measured here: walking a multi-million-file
			// workspace synchronously turned the first paint into a 30s
			// spinner. Sizes arrive through DirSizesFor (dir-sizes route),
			// rendered in the background over the already-visible tree.
		} else {
			item.Bytes = info.Size()
		}
		result = append(result, item)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Dir != result[j].Dir {
			return result[i].Dir
		}
		return result[i].Name < result[j].Name
	})
	return result, nil
}

// StatFile resolves one file (or directory) for the preview/download/delete
// surface. exists=false reports a clean miss, other failures return errors.
func StatFile(root, project, area, rel string) (abs string, size int64, modAt time.Time, isDir bool, err error) {
	abs, err = ResolveAreaPath(root, project, area, rel)
	if err != nil {
		return "", 0, time.Time{}, false, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", 0, time.Time{}, false, err
	}
	return abs, info.Size(), info.ModTime(), info.IsDir(), nil
}

// DeletePath removes one file or directory inside an area. Refuses the area
// root itself — "wipe the whole workspace" is the sweeper's job with its own
// rules, not a browser misclick.
func DeletePath(root, project, area, rel string) error {
	if strings.TrimSpace(rel) == "" || path.Clean(filepath.ToSlash(rel)) == "." {
		return fmt.Errorf("deleting the whole %s area is not allowed from the browser", area)
	}
	abs, err := ResolveAreaPath(root, project, area, rel)
	if err != nil {
		return err
	}
	if abs == filepath.Clean(root) {
		return fmt.Errorf("refusing to delete the storage root")
	}
	if err := os.RemoveAll(abs); err != nil {
		return err
	}
	invalidateDirSizes(abs, root)
	return nil
}

// MaxPreviewBytes caps inline text preview reads; bigger files must be
// downloaded, not piped through JSON.
const MaxPreviewBytes = 512 << 10

// ReadPreview returns up to MaxPreviewBytes of a file as text-ish bytes plus
// whether the content was truncated.
func ReadPreview(abs string, size int64) ([]byte, bool, error) {
	limit := int64(MaxPreviewBytes)
	truncated := size > limit
	if truncated {
		size = limit
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	data := make([]byte, size)
	read, err := f.Read(data)
	if err != nil && read == 0 {
		return nil, truncated, err
	}
	return data[:read], truncated, nil
}

// StoreFile writes an uploaded file under rel (parent directories are
// created), refusing to clobber nothing silently: overwrite is explicit via
// the caller passing overwrite=true.
func StoreFile(root, project, area, rel string, data []byte, overwrite bool) error {
	if strings.TrimSpace(rel) == "" {
		return fmt.Errorf("file path is required")
	}
	abs, err := ResolveAreaPath(root, project, area, rel)
	if err != nil {
		return err
	}
	if _, err := os.Stat(abs); err == nil && !overwrite {
		return fmt.Errorf("%s already exists", rel)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(abs, data, 0o644); err != nil {
		return err
	}
	invalidateDirSizes(abs, root)
	return nil
}

// dirSizeCache memoizes recursive directory sizes for the lazy tree: the
// browser re-asks on every expand, and the first walk over a multi-million-
// file workspace must not repeat for each click. Entries expire after
// dirSizeTTL and are dropped eagerly when a write or delete touches the
// directory (invalidateDirSizes) — a browse session sees fresh numbers
// without re-walking gigabytes on every expand.
const dirSizeTTL = 5 * time.Minute

type dirSizeEntry struct {
	bytes int64
	at    time.Time
}

var dirSizeCache sync.Map // abs dir → dirSizeEntry

// DirSize returns the recursive size of a directory tree. Unreadable entries
// (permissions, races with the sweeper) contribute nothing instead of
// failing the whole listing.
func DirSize(abs string) int64 {
	if cached, ok := dirSizeCache.Load(abs); ok {
		entry := cached.(dirSizeEntry)
		if time.Since(entry.at) < dirSizeTTL {
			return entry.bytes
		}
	}
	var total int64
	_ = filepath.WalkDir(abs, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, infoErr := d.Info(); infoErr == nil {
			total += info.Size()
		}
		return nil
	})
	dirSizeCache.Store(abs, dirSizeEntry{bytes: total, at: time.Now()})
	return total
}

// DirSizeResult is one measured child directory of a level.
type DirSizeResult struct {
	Path  string `json:"path"` // slash-separated, relative to the area root
	Bytes int64  `json:"bytes"`
}

// DirSizesFor measures the child directories of one level — the async
// companion of ListDir: the tree paints immediately from the cheap listing
// and fills sizes in afterwards (each DirSize is cached, so a repeat walk of
// the same level is free).
func DirSizesFor(root, project, area, rel string) ([]DirSizeResult, error) {
	dir, err := ResolveAreaPath(root, project, area, rel)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []DirSizeResult{}, nil
		}
		return nil, err
	}
	sizes := make([]DirSizeResult, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		childRel := strings.TrimPrefix(path.Join(cleanRel(rel), entry.Name()), "/")
		sizes = append(sizes, DirSizeResult{Path: childRel, Bytes: DirSize(filepath.Join(dir, entry.Name()))})
	}
	return sizes, nil
}

// invalidateDirSizes drops the cached sizes of the mutated directory and its
// ancestors up to the storage root: an upload or delete shows up in the tree
// immediately, while unrelated branches keep their cached numbers.
func invalidateDirSizes(abs, root string) {
	root = filepath.Clean(root)
	current := filepath.Dir(abs)
	for {
		dirSizeCache.Delete(current)
		if current == root {
			return
		}
		parent := filepath.Dir(current)
		if parent == current {
			return
		}
		if parent != root && !strings.HasPrefix(parent, root+string(filepath.Separator)) {
			return
		}
		current = parent
	}
}

func cleanRel(rel string) string {
	clean := path.Clean(strings.TrimPrefix(filepath.ToSlash(rel), "/"))
	if clean == "." {
		return ""
	}
	return clean
}

func timePtr(t time.Time) *time.Time {
	value := t
	return &value
}
