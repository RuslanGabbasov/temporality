package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/temporality-project/temporality/kernel/llm"
)

// pngBytes is a minimal valid 1x1 PNG — enough for DecodeConfig and for the
// byte-identical round-trip through disk.
func pngBytes() []byte {
	return []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x62, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
}

func traceImageRequest(root string) ToolRequest {
	return ToolRequest{
		RunID: "run-42", OperationID: "frame-1/call-7", Project: "proj-a",
		Name: "browser",
	}
}

// The core promise of the feature: in describe-only mode the vision blocks
// are dropped from the RESULT (the agent never sees pixels) — but the
// original must survive on disk for the human trace, and the ref must ride
// the result so the workflow can journal it.
func TestRunToolDescribeOnlyPersistsOriginalForTrace(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "projects", "proj-a")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &Activities{Sandbox: &rootOnlySandbox{root: root}, MCP: nil}

	// A tool result carrying a vision block, as browser screenshot builds it.
	result := ToolResult{
		Content: "image attached: image/png 1x1, 70 bytes",
		Images:  []llm.ImageBlock{{MIMEType: "image/png", Data: pngBytes()}},
	}
	request := traceImageRequest(root)
	request.VisionDescribe = true

	// Run the same choke point RunTool's defer runs.
	if len(result.Images) > 0 {
		result.TraceImages = a.persistTraceImages(request, result.Images)
	}
	if request.VisionDescribe && len(result.Images) > 0 {
		result = a.describeToolImages(context.Background(), result)
	}

	// The agent side: pixels gone, text inspection present.
	if len(result.Images) != 0 {
		t.Fatal("describe-only mode must drop the vision blocks from the result")
	}
	if !strings.Contains(result.Content, "describe-only mode") {
		t.Fatalf("result content must carry the inspection notice, got %q", result.Content)
	}
	// The trace side: the original persisted, ref attached.
	if len(result.TraceImages) != 1 {
		t.Fatalf("expected one trace image ref, got %+v", result.TraceImages)
	}
	ref := result.TraceImages[0]
	if ref.MIMEType != "image/png" || ref.Width != 1 || ref.Height != 1 || ref.Bytes != len(pngBytes()) {
		t.Fatalf("ref metadata wrong: %+v", ref)
	}
	saved := filepath.Join(root, "trace-images", "proj-a", "run-42", ref.Name)
	onDisk, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("original not persisted at %s: %v", saved, err)
	}
	if string(onDisk) != string(pngBytes()) {
		t.Fatal("persisted bytes differ from the vision block — the trace must show the true original")
	}
}

// In pixels mode the same persistence happens (the trace shows what the
// agent saw there too) and the blocks stay in the result for the model.
func TestRunToolPixelsModeAlsoPersistsOriginal(t *testing.T) {
	root := t.TempDir()
	a := &Activities{Sandbox: &rootOnlySandbox{root: root}}
	result := ToolResult{Content: "attached", Images: []llm.ImageBlock{{MIMEType: "image/png", Data: pngBytes()}}}
	request := traceImageRequest(root)
	result.TraceImages = a.persistTraceImages(request, result.Images)
	if len(result.Images) != 1 {
		t.Fatal("pixels mode must keep the vision block for the model")
	}
	if len(result.TraceImages) != 1 {
		t.Fatalf("pixels mode must persist the original too, got %+v", result.TraceImages)
	}
}

// No run identity → no persistence: an ad-hoc call has no trace to serve and
// no project scope to gate the read endpoint on.
func TestPersistTraceImagesSkipsWithoutRunIdentity(t *testing.T) {
	root := t.TempDir()
	a := &Activities{Sandbox: &rootOnlySandbox{root: root}}
	request := ToolRequest{Project: "proj-a"} // no RunID
	refs := a.persistTraceImages(request, []llm.ImageBlock{{MIMEType: "image/png", Data: pngBytes()}})
	if refs != nil {
		t.Fatalf("expected no refs without a run id, got %+v", refs)
	}
	if _, err := os.Stat(filepath.Join(root, "trace-images")); !os.IsNotExist(err) {
		t.Fatal("nothing must be written without a run identity")
	}
}

// An unknown mime never lands on disk — the serving set is closed.
func TestPersistTraceImagesRejectsUnknownMIME(t *testing.T) {
	root := t.TempDir()
	a := &Activities{Sandbox: &rootOnlySandbox{root: root}}
	refs := a.persistTraceImages(traceImageRequest(root), []llm.ImageBlock{{MIMEType: "image/tiff", Data: []byte("II*")}})
	if len(refs) != 0 {
		t.Fatalf("unknown mime must be skipped, got %+v", refs)
	}
}

// The age sweep mirrors SweepRunScratch: old trees go, fresh ones stay.
func TestSweepTraceImages(t *testing.T) {
	root := t.TempDir()
	a := &Activities{Sandbox: &rootOnlySandbox{root: root}}
	refs := a.persistTraceImages(traceImageRequest(root), []llm.ImageBlock{{MIMEType: "image/png", Data: pngBytes()}})
	if len(refs) != 1 {
		t.Fatalf("setup: %+v", refs)
	}
	// Fresh: kept.
	if removed, err := a.SweepTraceImages(time.Now(), time.Hour); err != nil || removed != 0 {
		t.Fatalf("fresh tree must survive: removed=%d err=%v", removed, err)
	}
	// Age the file AND its run directory beyond the TTL — a genuinely old
	// tree has both mtimes old (the directory mtime only moves when entries
	// are added or removed).
	old := time.Now().Add(-48 * time.Hour)
	runDir := filepath.Join(root, "trace-images", "proj-a", "run-42")
	saved := filepath.Join(runDir, refs[0].Name)
	if err := os.Chtimes(saved, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(runDir, old, old); err != nil {
		t.Fatal(err)
	}
	removed, err := a.SweepTraceImages(time.Now(), time.Hour)
	if err != nil || removed != 1 {
		t.Fatalf("stale tree must be swept: removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(root, "trace-images", "proj-a", "run-42")); !os.IsNotExist(err) {
		t.Fatal("stale run directory must be gone")
	}
}

// The journal event must carry the refs — and never a null images key.
func TestTraceImagesDataShapesEventField(t *testing.T) {
	if got := traceImagesData(ToolResult{}); got != nil {
		t.Fatalf("empty result must shape to nil, got %+v", got)
	}
	refs := []TraceImageRef{{Name: "op-0.png"}}
	got := traceImagesData(ToolResult{TraceImages: refs})
	if len(got) != 1 || got[0].Name != "op-0.png" {
		t.Fatalf("refs must pass through, got %+v", got)
	}
}
