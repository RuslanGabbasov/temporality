package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/kernel/storage"
)

// Folder archives over the file browser (docs/sandbox-storage.md §7.3): the
// download streams one area directory as .tar.gz, the upload extracts into a
// target directory. These tests pin the HTTP contract — round trip, the
// traversal/symlink defenses, role gating, the size caps — against the same
// fixture shape the sweeper tests use.

// newStorageArchiveTestServer mounts the file routes (which include the
// archive routes) with a reader/writer-capable gate; the audit store stays
// nil (best-effort by contract), the outbox captures journal events.
func newStorageArchiveTestServer(t *testing.T, root string, visible map[string][]string) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nwritertoken:writer:writer:*\noperatortoken:operator:operator:*")
	require.NoError(t, err)
	mux := http.NewServeMux()
	registerStorageFileRoutes(mux, gate, func(*http.Request) (map[string][]string, error) {
		return visible, nil
	}, root, nil, &captureProfileOutbox{})
	return httptest.NewServer(gate.Authenticate(mux))
}

// archiveGet downloads ?area=&path= with the given token.
func archiveGet(t *testing.T, server *httptest.Server, token, project, area, path string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet,
		server.URL+"/v1/workspace/storage/projects/"+project+"/files/archive?area="+area+"&path="+path, nil)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, body
}

// archivePost uploads body as the archive payload.
func archivePost(t *testing.T, server *httptest.Server, token, project, area, path, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost,
		server.URL+"/v1/workspace/storage/projects/"+project+"/files/archive?area="+area+"&path="+path,
		strings.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/gzip")
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(raw)
}

// writeArchiveFixture builds a small tree: two files, a nested file and an
// empty directory — everything the round trip must preserve.
func writeArchiveFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mk := func(rel, content string) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}
	mk("projects/alpha/prototype/main.py", "print('hello')\n")
	mk("projects/alpha/prototype/README.md", "# prototype\n")
	mk("projects/alpha/prototype/src/deep/util.ts", "export const x = 1\n")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "projects/alpha/prototype/empty-dir"), 0o755))
	return root
}

// tarMembersOf walks an extracted folder and returns its slash paths relative
// to it — every file and directory, all levels.
func tarMembersOf(t *testing.T, root, rel string) []string {
	t.Helper()
	base := filepath.Join(root, filepath.FromSlash(rel))
	var got []string
	require.NoError(t, filepath.WalkDir(base, func(p string, d os.DirEntry, err error) error {
		require.NoError(t, err)
		if p == base {
			return nil
		}
		got = append(got, filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(p, base), "/")))
		return nil
	}))
	return got
}

// tarGzWithMembers packs explicit member headers + file payloads into one
// gzipped tar — hostile shapes included, since nothing is sanitized here.
func tarGzWithMembers(t *testing.T, members []*tar.Header, payloads map[string]string) []byte {
	t.Helper()
	buf := &bytes.Buffer{}
	gz := gzip.NewWriter(buf)
	tw := tar.NewWriter(gz)
	for _, member := range members {
		require.NoError(t, tw.WriteHeader(member))
		if payload, ok := payloads[member.Name]; ok {
			_, err := io.WriteString(tw, payload)
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func TestStorageArchiveRoundTrip(t *testing.T) {
	root := writeArchiveFixture(t)
	server := newStorageArchiveTestServer(t, root, map[string][]string{"alpha": {}})
	defer server.Close()

	status, body := archiveGet(t, server, "readertoken", "alpha", "workspace", "prototype")
	require.Equal(t, 200, status, "GET failed: %s", body)
	require.True(t, bytes.HasPrefix(body, []byte{0x1f, 0x8b}), "body must be gzip")

	// Extract into a sibling folder via the upload route, then compare trees.
	status, raw := archivePost(t, server, "writertoken", "alpha", "workspace", "restored", string(body))
	require.Equal(t, 201, status, "POST failed: %s", raw)
	var view struct {
		Path    string `json:"path"`
		Files   int    `json:"files"`
		Dirs    int    `json:"dirs"`
		Skipped int    `json:"skipped"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &view))
	require.Equal(t, "restored", view.Path)
	require.Equal(t, 3, view.Files)
	require.Equal(t, 3, view.Dirs, "src, src/deep and empty-dir")
	require.Equal(t, 0, view.Skipped)

	require.ElementsMatch(t, []string{
		"main.py", "README.md", "src", "src/deep", "src/deep/util.ts", "empty-dir",
	}, tarMembersOf(t, root, "projects/alpha/restored"))
}

func TestStorageArchiveSparesTraversalAndLinks(t *testing.T) {
	root := writeArchiveFixture(t)
	server := newStorageArchiveTestServer(t, root, map[string][]string{"alpha": {}})
	defer server.Close()

	// One hostile archive: parent escape, absolute path, backslash name, a
	// symlink aimed outside — plus one legitimate file that must still land.
	// Every regular member declares a payload: tar.Writer requires the
	// announced bytes to be written even for the members that will be refused.
	malicious := tarGzWithMembers(t, []*tar.Header{
		{Typeflag: tar.TypeReg, Name: "ok.txt", Size: 4, Mode: 0o644},
		{Typeflag: tar.TypeReg, Name: "../escape.txt", Size: 4, Mode: 0o644},
		{Typeflag: tar.TypeReg, Name: "/tmp/evil.txt", Size: 4, Mode: 0o644},
		{Typeflag: tar.TypeReg, Name: `..\weird.txt`, Size: 4, Mode: 0o644},
		{Typeflag: tar.TypeSymlink, Name: "link", Linkname: "/etc/passwd"},
	}, map[string]string{"ok.txt": "fine", "../escape.txt": "nope", "/tmp/evil.txt": "nope", `..\weird.txt`: "nope"})

	status, raw := archivePost(t, server, "writertoken", "alpha", "workspace", "payload", string(malicious))
	require.Equal(t, 201, status, "extraction must survive hostile members: %s", raw)
	var view struct {
		Files   int `json:"files"`
		Skipped int `json:"skipped"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &view))
	require.Equal(t, 1, view.Files, "only ok.txt is safe")
	require.Equal(t, 4, view.Skipped, "escape, absolute, backslash and link members are skipped")

	// Only the safe file exists inside the target; nothing escaped anywhere.
	require.ElementsMatch(t, []string{"ok.txt"}, tarMembersOf(t, root, "projects/alpha/payload"))
	_, escapeErr := os.Stat(filepath.Join(root, "escape.txt"))
	require.True(t, os.IsNotExist(escapeErr))
	_, evilErr := os.Stat(filepath.Join(root, "projects/alpha/tmp/evil.txt"))
	require.True(t, os.IsNotExist(evilErr))
	_, linkErr := os.Lstat(filepath.Join(root, "projects/alpha/payload", "link"))
	require.True(t, os.IsNotExist(linkErr), "symlinks must never materialize")
}

func TestStorageArchiveGatingAndValidation(t *testing.T) {
	root := writeArchiveFixture(t)
	server := newStorageArchiveTestServer(t, root, map[string][]string{"alpha": {}})
	defer server.Close()

	// Writer token may download too.
	status, _ := archiveGet(t, server, "writertoken", "alpha", "workspace", "prototype")
	require.Equal(t, 200, status)
	// Reader token may NOT upload.
	status, _ = archivePost(t, server, "readertoken", "alpha", "workspace", "nope", "")
	require.Equal(t, 403, status)
	// An invisible project is 404.
	status, _ = archiveGet(t, server, "readertoken", "ghost", "workspace", "prototype")
	require.Equal(t, 404, status)
	// A missing path is 404.
	status, _ = archiveGet(t, server, "readertoken", "alpha", "workspace", "prototype/absent")
	require.Equal(t, 404, status)
	// A file is not a folder.
	status, _ = archiveGet(t, server, "readertoken", "alpha", "workspace", "prototype/README.md")
	require.Equal(t, 400, status)
	// Upload without a target path is rejected.
	status, _ = archivePost(t, server, "writertoken", "alpha", "workspace", "", "")
	require.Equal(t, 422, status)
	// Garbage body is a 400, not a 500.
	status, _ = archivePost(t, server, "writertoken", "alpha", "workspace", "junk", "this is not a tar")
	require.Equal(t, 400, status)
}

func TestStorageArchiveSizeCaps(t *testing.T) {
	root := writeArchiveFixture(t)
	server := newStorageArchiveTestServer(t, root, map[string][]string{"alpha": {}})
	defer server.Close()

	// Download: the pre-check refuses when the cached tree size exceeds the cap.
	previousDownloadCap := storage.MaxArchiveBytes
	storage.MaxArchiveBytes = 4 // the fixture holds more than 4 bytes
	defer func() { storage.MaxArchiveBytes = previousDownloadCap }()
	status, _ := archiveGet(t, server, "readertoken", "alpha", "workspace", "prototype")
	require.Equal(t, 413, status)

	// Upload: the decompressed stream stops at the same cap.
	big := tarGzWithMembers(t, []*tar.Header{
		{Typeflag: tar.TypeReg, Name: "blob.bin", Size: 64, Mode: 0o644},
	}, map[string]string{"blob.bin": strings.Repeat("x", 64)})
	previousCap := storage.MaxArchiveBytes
	storage.MaxArchiveBytes = 16
	defer func() { storage.MaxArchiveBytes = previousCap }()
	status, _ = archivePost(t, server, "writertoken", "alpha", "workspace", "flooded", string(big))
	require.Equal(t, 413, status)

	// Upload: the compressed request body stops at MaxArchiveUploadBytes.
	previousUploadCap := storage.MaxArchiveUploadBytes
	storage.MaxArchiveUploadBytes = 8
	defer func() { storage.MaxArchiveUploadBytes = previousUploadCap }()
	status, _ = archivePost(t, server, "writertoken", "alpha", "workspace", "flooded2", string(big))
	require.Equal(t, 413, status)
}

func TestStorageArchivePlainTarAndOverwrite(t *testing.T) {
	root := writeArchiveFixture(t)
	server := newStorageArchiveTestServer(t, root, map[string][]string{"alpha": {}})
	defer server.Close()

	// A plain (non-gzipped) tar is accepted too.
	plain := &bytes.Buffer{}
	tw := tar.NewWriter(plain)
	content := "v2 content"
	require.NoError(t, tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "main.py", Size: int64(len(content)), Mode: 0o644}))
	_, err := io.WriteString(tw, content)
	require.NoError(t, err)
	require.NoError(t, tw.Close())

	status, raw := archivePost(t, server, "writertoken", "alpha", "workspace", "prototype", plain.String())
	require.Equal(t, 201, status, "plain tar must extract: %s", raw)
	data, readErr := os.ReadFile(filepath.Join(root, "projects/alpha/prototype", "main.py"))
	require.NoError(t, readErr)
	require.Equal(t, content, string(data), "existing file must be overwritten")
}
