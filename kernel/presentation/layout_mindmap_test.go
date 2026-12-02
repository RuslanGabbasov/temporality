package presentation

import (
	"math"
	"os"
	"testing"
)

// The mindmap's static render mirrors the web client's Mermaid mindmap
// (PresentationView.mindmapMermaid): two-sided radial layout, one categorical
// band color per depth-1 branch, curved teal links, no arrowheads.

func mindmapSampleDoc(t *testing.T) Document {
	t.Helper()
	return mustValid(t, `{"version":"1.0","type":"presentation","content":[
		{"type":"mindmap","data":{"root":{"label":"Система","children":[
			{"label":"Backend","note":"Go services","children":[
				{"label":"API gateway","children":[{"label":"REST"},{"label":"gRPC"}]},
				{"label":"Workers"}
			]},
			{"label":"Frontend","children":[{"label":"Web"},{"label":"Mobile"}]},
			{"label":"Инфраструктура"}
		]}}}
	]}`)
}

func TestMindmapLayoutBranchesAndLinks(t *testing.T) {
	doc := mindmapSampleDoc(t)
	drawing := LayoutDocument(doc, LayoutOptions{Width: 640})
	theme := LightTheme()

	wantFills := map[string]bool{
		theme.MindmapRoot: false, // root circle
		theme.Accent:      false, // branch 0 (Backend)
		theme.Success:     false, // branch 1 (Frontend)
		theme.Warning:     false, // branch 2 (Инфраструктура)
	}
	rootDots, links, strokes := 0, 0, 0
	for _, op := range drawing.Ops {
		switch v := op.(type) {
		case Rect:
			if _, want := wantFills[v.Fill]; want {
				wantFills[v.Fill] = true
			}
		case Dot:
			if _, want := wantFills[v.Color]; want {
				wantFills[v.Color] = true
				rootDots++
			}
		case Poly:
			if _, want := wantFills[v.Fill]; want {
				wantFills[v.Fill] = true
			}
			if v.Fill == "" && v.Color != "" && len(v.Points) > 1 {
				links++
				if v.Width > 4 {
					strokes++ // the thick root-branch links
				}
			}
		case Glyph:
			if v.X < 0 || v.X > drawing.Width || v.Y < 0 {
				t.Fatalf("glyph %q outside the frame: (%.1f, %.1f)", v.Text, v.X, v.Y)
			}
		}
	}
	for fill, seen := range wantFills {
		if !seen {
			t.Fatalf("expected fill %s missing from the draw ops", fill)
		}
	}
	if rootDots != 1 {
		t.Fatalf("expected exactly 1 root circle, got %d", rootDots)
	}
	// Nine parent-child links, three of them root branches (Backend,
	// Frontend, Инфраструктура).
	if links != 9 {
		t.Fatalf("expected 9 curved links, got %d", links)
	}
	if strokes != 3 {
		t.Fatalf("expected 3 thick root links, got %d", strokes)
	}
}

func TestMindmapLayoutAlternatesSides(t *testing.T) {
	doc := mindmapSampleDoc(t)
	drawing := LayoutDocument(doc, LayoutOptions{Width: 640})
	// The root label glyphs sit near the horizontal center of the frame; the
	// branch labels land on both sides of it. The root is found by text, not
	// by weight: a map wider than the frame shrinks until no glyph keeps its
	// natural size.
	var rootX, minX, maxX float64
	rootX, minX, maxX = math.Inf(-1), math.Inf(1), math.Inf(-1)
	for _, op := range drawing.Ops {
		glyph, ok := op.(Glyph)
		if !ok {
			continue
		}
		if glyph.Text == "Система" && glyph.X > rootX {
			rootX = glyph.X
		}
		if glyph.X < minX {
			minX = glyph.X
		}
		if glyph.X > maxX {
			maxX = glyph.X
		}
	}
	if !(minX < rootX && rootX < maxX) {
		t.Fatalf("root (%.1f) is not between the left (%.1f) and right (%.1f) branches", rootX, minX, maxX)
	}
}

func TestMindmapLayoutFitsFrame(t *testing.T) {
	doc := mindmapSampleDoc(t)
	width := 320.0
	drawing := LayoutDocument(doc, LayoutOptions{Width: width})
	check := func(x, w float64, what string) {
		if x < -0.5 || x+w > width+0.5 {
			t.Fatalf("%s outside the %.0fpt frame (x=%.1f, w=%.1f)", what, width, x, w)
		}
	}
	for _, op := range drawing.Ops {
		switch v := op.(type) {
		case Rect:
			check(v.X, v.W, "rect")
		case Dot:
			check(v.CX-v.R, 2*v.R, "circle")
		case Poly:
			for _, p := range v.Points {
				check(p.X, 0, "polygon vertex")
			}
		case Glyph:
			check(v.X, 0, "glyph")
		}
	}
}

func TestMindmapLayoutRootOnly(t *testing.T) {
	doc := mustValid(t, `{"version":"1.0","type":"presentation","content":[
		{"type":"mindmap","data":{"root":{"label":"Только корень"}}}
	]}`)
	drawing := LayoutDocument(doc, LayoutOptions{Width: 640})
	if drawing.Height <= 0 {
		t.Fatal("root-only mindmap collapsed")
	}
	theme := LightTheme()
	dots := 0
	for _, op := range drawing.Ops {
		if dot, ok := op.(Dot); ok && dot.Color == theme.MindmapRoot {
			dots++
		}
	}
	if dots != 1 {
		t.Fatalf("root-only mindmap needs exactly 1 root circle, got %d", dots)
	}
}

func TestReadableOnFill(t *testing.T) {
	// The luminance rule mirrors the client's readableOnFill: yellow bands
	// take dark text, blue bands light text, non-hex fills default light.
	if got := readableOnFill("#f1c21b"); got != "#14201D" {
		t.Fatalf("yellow band: got %s", got)
	}
	if got := readableOnFill("#0f62fe"); got != "#FBF8F2" {
		t.Fatalf("blue band: got %s", got)
	}
	if got := readableOnFill("not-a-color"); got != "#FBF8F2" {
		t.Fatalf("non-hex: got %s", got)
	}
}

// TestDebugRenderMindmap writes the mindmap's static renders to /tmp for
// visual inspection during development. Skipped unless PRESENTATION_DEBUG=1.
func TestDebugRenderMindmap(t *testing.T) {
	if os.Getenv("PRESENTATION_DEBUG") == "" {
		t.Skip("set PRESENTATION_DEBUG=1 to write /tmp/presentation-debug-mindmap.png")
	}
	doc := mindmapSampleDoc(t)
	drawing := LayoutDocument(doc, LayoutOptions{IncludeTitle: true, Width: 640})
	raw, err := RenderPNG(drawing)
	if err != nil {
		t.Fatalf("png: %v", err)
	}
	if err := os.WriteFile("/tmp/presentation-debug-mindmap.png", raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if svg := RenderSVG(drawing); len(svg) == 0 {
		t.Fatal("empty svg")
	}
}
