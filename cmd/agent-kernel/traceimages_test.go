package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/temporality-project/temporality/controlplane"
)

func traceImageServer(t *testing.T, root string) *httptest.Server {
	t.Helper()
	gate, err := controlplane.NewGate("readertoken:reader:reader:*\nprojecttoken:scoped:reader:proj-a")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerTraceImageRoutes(mux, gate, nil, root)
	server := httptest.NewServer(gate.Authenticate(mux))
	t.Cleanup(server.Close)
	return server
}

func writeTraceImage(t *testing.T, root, project, run, name string, content []byte) {
	t.Helper()
	dir := filepath.Join(root, "trace-images", project, run)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o666); err != nil {
		t.Fatal(err)
	}
}

// pngBytes1x1 is the same minimal PNG the agent-side tests use.
func pngBytes1x1() []byte {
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

// The happy path: a reader with the project in scope gets the exact bytes
// the activity persisted, with the image content type.
func TestTraceImageRouteServesPersistedOriginal(t *testing.T) {
	root := t.TempDir()
	writeTraceImage(t, root, "proj-a", "run-42", "frame-1call-7-0.png", pngBytes1x1())
	server := traceImageServer(t, root)

	request, _ := http.NewRequest("GET", server.URL+"/v1/agent/runs/run-42/trace-images/frame-1call-7-0.png?project=proj-a", nil)
	request.Header.Set("Authorization", "Bearer readertoken")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if ct := response.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("content-type = %q, want image/png", ct)
	}
	body := make([]byte, 128)
	n, _ := response.Body.Read(body)
	if string(body[:n]) != string(pngBytes1x1()) {
		t.Fatal("served bytes differ from the persisted original")
	}
}

// Project scope is the read boundary: a scoped token of another project must
// not read this project's trace images (403/404, never 200).
func TestTraceImageRouteRejectsForeignProjectScope(t *testing.T) {
	root := t.TempDir()
	writeTraceImage(t, root, "proj-b", "run-42", "op-0.png", pngBytes1x1())
	server := traceImageServer(t, root)

	request, _ := http.NewRequest("GET", server.URL+"/v1/agent/runs/run-42/trace-images/op-0.png?project=proj-b", nil)
	request.Header.Set("Authorization", "Bearer projecttoken") // scoped to proj-a only
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode == 200 {
		t.Fatal("a proj-a-scoped reader must not read proj-b trace images")
	}
}

// Path traversal is refused before any filesystem access.
func TestTraceImageRouteRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	writeTraceImage(t, root, "proj-a", "run-42", "op-0.png", pngBytes1x1())
	// A file OUTSIDE the run directory that a traversal would reach.
	secret := filepath.Join(root, "trace-images", "proj-a", "secret.png")
	if err := os.WriteFile(secret, []byte("secret"), 0o666); err != nil {
		t.Fatal(err)
	}
	server := traceImageServer(t, root)

	for _, target := range []string{
		"/v1/agent/runs/run-42/trace-images/..%2Fsecret.png?project=proj-a",
		"/v1/agent/runs/..%2Fproj-a/trace-images/op-0.png?project=proj-a",
		"/v1/agent/runs/run-42/trace-images/%2e%2e?project=proj-a",
	} {
		request, _ := http.NewRequest("GET", server.URL+target, nil)
		request.Header.Set("Authorization", "Bearer readertoken")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body := make([]byte, 64)
		n, _ := response.Body.Read(body)
		response.Body.Close()
		if response.StatusCode == 200 && strings.Contains(string(body[:n]), "secret") {
			t.Fatalf("traversal %q escaped the run directory", target)
		}
	}
}

// A swept-away image answers 404 with the honest reason, not a 500.
func TestTraceImageRouteMissingImage404(t *testing.T) {
	root := t.TempDir()
	server := traceImageServer(t, root)
	request, _ := http.NewRequest("GET", server.URL+"/v1/agent/runs/run-42/trace-images/op-0.png?project=proj-a", nil)
	request.Header.Set("Authorization", "Bearer readertoken")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 404 {
		t.Fatalf("status = %d, want 404", response.StatusCode)
	}
}

// Unknown extensions are never served — the set is closed.
func TestTraceImageRouteRejectsUnknownExtension(t *testing.T) {
	root := t.TempDir()
	writeTraceImage(t, root, "proj-a", "run-42", "op-0.exe", []byte("MZ"))
	server := traceImageServer(t, root)
	request, _ := http.NewRequest("GET", server.URL+"/v1/agent/runs/run-42/trace-images/op-0.exe?project=proj-a", nil)
	request.Header.Set("Authorization", "Bearer readertoken")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 404 {
		t.Fatalf("status = %d, want 404 for a non-image extension", response.StatusCode)
	}
}
