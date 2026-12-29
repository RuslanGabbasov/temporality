package storage

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Folder archives over the file browser (docs/sandbox-storage.md §7.3): the
// download side streams a gzipped tar of one area directory — no temp file on
// the kernel host, the bytes go straight from the sandbox to the caller — and
// the upload side extracts an uploaded tar (gzip detected by magic, plain tar
// accepted) into a target directory. Extraction is deliberately conservative:
// no symlinks/hardlinks are ever created (the classic archive-traversal
// vector), entry names are re-cleaned independently of ResolveAreaPath, and
// the caps below bound both directions so a stray archive cannot fill the
// sandbox disk or exhaust inodes.

// MaxArchiveBytes bounds the UNCOMPRESSED payload of one archive — checked
// before streaming a download (via the cached DirSize) and counted while
// extracting an upload. Tests lower it; production keeps the default.
var MaxArchiveBytes int64 = 16 << 30

// MaxArchiveUploadBytes bounds the COMPRESSED request body of an upload
// (http.MaxBytesReader): an attacker-controlled tar.gz must not ride in on an
// unlimited transport even though extraction would stop at MaxArchiveBytes.
var MaxArchiveUploadBytes int64 = 8 << 30

// MaxArchiveEntries bounds how many entries one extraction may create — the
// inode-exhaustion guard for tar bombs made of millions of empty files.
var MaxArchiveEntries = 200_000

// Sentinel errors mapped by the route handlers: 413 for the caps, 400 for a
// malformed stream.
var (
	ErrArchiveTooBig         = errors.New("archive exceeds the size cap")
	ErrArchiveTooManyEntries = errors.New("archive exceeds the entry cap")
	ErrArchiveMalformed      = errors.New("malformed archive")
)

// ArchiveStats is what an archive operation reports back to the UI/journal.
type ArchiveStats struct {
	Files   int    `json:"files"`
	Dirs    int    `json:"dirs"`
	Skipped int    `json:"skipped"` // symlinks, special files, unsafe names
	Bytes   int64  `json:"bytes"`
	Note    string `json:"note,omitempty"`
}

// ArchiveDir streams a gzipped tar of the directory at rel (relative to an
// area root) into w. The archive root itself is not a member: its children
// land at the top level, so extracting the archive elsewhere reproduces the
// folder's CONTENT — the same shape `tar -czf x.tgz -C dir .` produces.
// Entries that vanish mid-walk (the tree is live, agents keep working) and
// non-regular entries (symlinks, devices) are skipped, not fatal. An error
// after streaming started leaves a truncated download: the caller already
// committed the status line, so the pre-download DirSize cap is the real
// guard and this is belt-and-braces.
func ArchiveDir(root, project, area, rel string, w io.Writer) (ArchiveStats, error) {
	var stats ArchiveStats
	dir, err := ResolveAreaPath(root, project, area, rel)
	if err != nil {
		return stats, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return stats, err
	}
	if !info.IsDir() {
		return stats, ErrNotDirectory
	}
	gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed) // BestSpeed: multi-GB trees must not burn kernel CPU on compression
	tw := tar.NewWriter(gz)
	base := filepath.Clean(dir)
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // raced with a delete/sweep — skip instead of failing the archive
		}
		if p == base {
			return nil // the folder itself is not a member (see above)
		}
		name, nameErr := filepath.Rel(base, p)
		if nameErr != nil {
			return nil
		}
		name = filepath.ToSlash(name)
		if d.IsDir() {
			modAt := archiveModTime(d)
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o755, ModTime: modAt}); err != nil {
				return err
			}
			stats.Dirs++
			return nil
		}
		if !d.Type().IsRegular() {
			stats.Skipped++
			return nil
		}
		fileInfo, infoErr := d.Info()
		if infoErr != nil {
			stats.Skipped++
			return nil
		}
		size := fileInfo.Size()
		if stats.Bytes+size > MaxArchiveBytes {
			return ErrArchiveTooBig
		}
		file, openErr := os.Open(p)
		if openErr != nil {
			stats.Skipped++
			return nil
		}
		defer file.Close()
		hdr := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     name,
			Size:     size,
			Mode:     int64(fileInfo.Mode().Perm()),
			ModTime:  fileInfo.ModTime(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := io.Copy(tw, file); err != nil {
			return err
		}
		stats.Bytes += size
		stats.Files++
		return nil
	})
	closeErr := errors.Join(tw.Close(), gz.Close())
	if walkErr != nil {
		return stats, walkErr
	}
	return stats, closeErr
}

// ErrNotDirectory marks a single-file path handed to the archive routes.
var ErrNotDirectory = errors.New("not a directory")

// ExtractArchive unpacks a tar (gzip detected by magic bytes; a plain tar is
// accepted) into the directory at rel, creating it like StoreFile creates
// parents. Existing files are overwritten — archive semantics. Symlinks,
// hardlinks and special members are skipped and counted, never materialized.
func ExtractArchive(root, project, area, rel string, src io.Reader) (ArchiveStats, error) {
	var stats ArchiveStats
	target, err := ResolveAreaPath(root, project, area, rel)
	if err != nil {
		return stats, err
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		return stats, err
	}
	buffered := bufio.NewReader(src)
	stream, err := archiveTarReader(buffered)
	if err != nil {
		return stats, fmt.Errorf("%w: %w", ErrArchiveMalformed, err)
	}
	defer stream.cleanup()
	counter := &cappedReader{r: stream.r, cap: MaxArchiveBytes}
	tarReader := tar.NewReader(counter)
	for {
		hdr, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if errors.Is(err, ErrArchiveTooBig) || errors.Is(err, ErrArchiveTooManyEntries) {
				return stats, err
			}
			// Double %w keeps transport errors (*http.MaxBytesError) reachable
			// through errors.As even after the malformed wrap.
			return stats, fmt.Errorf("%w: %w", ErrArchiveMalformed, err)
		}
		if counter.past() {
			return stats, ErrArchiveTooBig
		}
		if stats.Files+stats.Dirs >= MaxArchiveEntries {
			return stats, ErrArchiveTooManyEntries
		}
		name := cleanArchiveEntry(hdr.Name)
		if name == "" {
			stats.Skipped++
			continue
		}
		final := filepath.Join(target, filepath.FromSlash(name))
		if !strings.HasPrefix(final, target+string(filepath.Separator)) {
			stats.Skipped++ // paranoia after the clean — never actually reachable
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(final, 0o755); err != nil {
				return stats, err
			}
			stats.Dirs++
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
				return stats, err
			}
			file, openErr := os.OpenFile(final, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, hdr.FileInfo().Mode().Perm()&0o755)
			if openErr != nil {
				return stats, openErr
			}
			written, copyErr := io.Copy(file, tarReader)
			closeErr := file.Close()
			if copyErr != nil {
				if errors.Is(copyErr, ErrArchiveTooBig) {
					return stats, copyErr
				}
				return stats, fmt.Errorf("%w: %v", ErrArchiveMalformed, copyErr)
			}
			if closeErr != nil {
				return stats, closeErr
			}
			if !hdr.ModTime.IsZero() {
				_ = os.Chtimes(final, hdr.ModTime, hdr.ModTime)
			}
			stats.Files++
			stats.Bytes += written
		default:
			stats.Skipped++ // symlinks/hardlinks/fifos/devices: never created
		}
	}
	if counter.past() {
		return stats, ErrArchiveTooBig
	}
	invalidateDirSizes(target, root)
	return stats, nil
}

// archiveTarReader sniffs the gzip magic and returns the raw (still
// compressed) tar byte stream plus a cleanup that closes the gzip layer.
type archiveTarStream struct {
	r       io.Reader
	cleanup func()
}

func archiveTarReader(buffered *bufio.Reader) (archiveTarStream, error) {
	magic, err := buffered.Peek(2)
	if err == nil && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, gzErr := gzip.NewReader(buffered)
		if gzErr != nil {
			return archiveTarStream{}, gzErr
		}
		return archiveTarStream{r: gz, cleanup: func() { _ = gz.Close() }}, nil
	}
	// Not gzip: a plain tar (or garbage — tar's header check errors out and
	// the route maps it to 400 either way).
	return archiveTarStream{r: buffered, cleanup: func() {}}, nil
}

// cappedReader counts bytes flowing through the tar stream and trips past
// cap — the decompression-bomb guard for the upload side.
type cappedReader struct {
	r   io.Reader
	n   int64
	cap int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if c.n > c.cap {
		return n, ErrArchiveTooBig
	}
	return n, err
}

func (c *cappedReader) past() bool { return c.n > c.cap }

// cleanArchiveEntry re-validates one member name independently of any trust in
// the producer: absolute paths, backslashes, "..", and "." noise are refused
// (empty result = skip the entry).
func cleanArchiveEntry(name string) string {
	if strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
		return ""
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return ""
	}
	return clean
}

// archiveModTime best-effort reads a directory's mtime for a tar header;
// unreadable entries default to zero (tar treats zero as "now").
func archiveModTime(d fs.DirEntry) time.Time {
	if info, err := d.Info(); err == nil {
		return info.ModTime()
	}
	return time.Time{}
}
