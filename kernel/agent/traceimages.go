package agent

import (
	"bytes"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
)

// Trace images (docs/harness-settings.md — describe-only mode): the original
// pixels of every vision block a tool produced, persisted for the HUMAN run
// trace. The agent's context is a separate concern — in describe-only mode it
// gets a text inspection and the block is dropped here, in pixels mode it gets
// the block itself; either way the person reading the trace must be able to
// see what the agent actually saw (the user's ask: «показывать в трейсе
// оригинал картинки, хоть агенту уходит только описание»).
//
// Storage: <sandbox root>/trace-images/<project>/<run>/<op>-<n>.<ext> — the
// same host tree the storage file API serves from, swept by age like run
// scratch. Only metadata (name/mime/dimensions/bytes) rides the journal
// event; the blob stays on disk behind a project-scoped reader endpoint.

// TraceImageRef points at one persisted original of a vision block. Name is
// relative to the run's trace-images directory — never an absolute path.
type TraceImageRef struct {
	Name     string `json:"name"`
	MIMEType string `json:"mime_type"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Bytes    int    `json:"bytes,omitempty"`
}

// traceImagesDirName is the directory under the sandbox root holding every
// run's persisted originals. Not inside workspace/: the workspace is the
// agent-visible project filesystem, these are operator-side observability.
const traceImagesDirName = "trace-images"

// persistTraceImages writes the vision blocks of one tool result to the
// run's trace-images directory and returns their refs. Best-effort by
// contract: a persistence failure must never fail the tool — the trace simply
// shows no original, exactly as before this feature. Blocks are already
// bounded (imageEncodedCap) and named by sanitized operation id, so a retry
// of the same activity overwrites its own files instead of accumulating.
func (a *Activities) persistTraceImages(request ToolRequest, images []llm.ImageBlock) []TraceImageRef {
	if len(images) == 0 || !sandboxConfigured(a.Sandbox) {
		return nil
	}
	project := sanitizeFileToken(request.Project)
	run := sanitizeFileToken(request.RunID)
	if project == "" || run == "" {
		// Ad-hoc calls without a run identity have no trace to serve — and no
		// project scope to gate the read endpoint on.
		return nil
	}
	op := sanitizeFileToken(request.OperationID)
	if op == "" {
		op = "op"
	}
	dir := filepath.Join(a.Sandbox.SandboxRoot(), traceImagesDirName, project, run)
	refs := make([]TraceImageRef, 0, len(images))
	for i, block := range images {
		ext, ok := traceImageExt(block.MIMEType)
		if !ok || len(block.Data) == 0 {
			continue
		}
		name := fmt.Sprintf("%s-%d.%s", op, i, ext)
		if err := os.MkdirAll(dir, 0o777); err != nil {
			return refs
		}
		if err := os.WriteFile(filepath.Join(dir, name), block.Data, 0o666); err != nil {
			// One failed write must not drop the others' refs — keep going.
			continue
		}
		ref := TraceImageRef{Name: name, MIMEType: block.MIMEType, Bytes: len(block.Data)}
		if meta, err := decodeImageMeta(block.Data); err == nil {
			ref.Width, ref.Height = meta.width, meta.height
		}
		refs = append(refs, ref)
	}
	return refs
}

// traceImageExt maps a vision block's MIME type onto a file extension — the
// read endpoint derives Content-Type from it, so the set stays closed.
func traceImageExt(mime string) (string, bool) {
	switch mime {
	case "image/png":
		return "png", true
	case "image/jpeg":
		return "jpg", true
	case "image/webp":
		return "webp", true
	case "image/gif":
		return "gif", true
	}
	return "", false
}

// decodeImageMeta is the dimensions probe for an already-validated block:
// failure only drops the width/height hints, never the ref.
func decodeImageMeta(data []byte) (imageMeta, error) {
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return imageMeta{}, err
	}
	return imageMeta{width: config.Width, height: config.Height}, nil
}

// SweepTraceImages removes persisted trace-image trees whose newest file is
// older than ttl — the same age contract as SweepRunScratch, so the hourly
// sweeper keeps the disk bounded without knowing anything about runs.
func (a *Activities) SweepTraceImages(now time.Time, ttl time.Duration) (int, error) {
	var removed int
	if ttl <= 0 || !sandboxConfigured(a.Sandbox) {
		return 0, nil
	}
	base := filepath.Join(a.Sandbox.SandboxRoot(), traceImagesDirName)
	projects, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	for _, project := range projects {
		if !project.IsDir() {
			continue
		}
		runDirs, err := os.ReadDir(filepath.Join(base, project.Name()))
		if err != nil {
			continue
		}
		for _, run := range runDirs {
			if !run.IsDir() {
				continue
			}
			runDir := filepath.Join(base, project.Name(), run.Name())
			newest, ok := newestModTime(runDir, traceSweepMaxEntries)
			if !ok || newest.IsZero() || now.Sub(newest) <= ttl {
				continue
			}
			if err := os.RemoveAll(runDir); err == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// traceSweepMaxEntries bounds the per-run newest-mtime walk of the trace
// sweep — the same idea as scratchSweepMaxEntries, smaller: a run's trace
// images are a handful of files, never a Go module cache.
const traceSweepMaxEntries = 10_000

// traceImageContentType derives the serving Content-Type from the file
// extension persistTraceImages chose. Unknown extensions are never served —
// the set stays closed in one place (the writer's).
func TraceImageContentType(name string) (string, bool) {
	switch {
	case strings.HasSuffix(name, ".png"):
		return "image/png", true
	case strings.HasSuffix(name, ".jpg"):
		return "image/jpeg", true
	case strings.HasSuffix(name, ".webp"):
		return "image/webp", true
	case strings.HasSuffix(name, ".gif"):
		return "image/gif", true
	}
	return "", false
}

// traceImagesData shapes a tool result's trace-image refs for the journal
// event: nil for a result without images (the key is then omitted by the
// caller's contract — the journal must never carry "images": null).
func traceImagesData(result ToolResult) []TraceImageRef {
	if len(result.TraceImages) == 0 {
		return nil
	}
	return result.TraceImages
}
