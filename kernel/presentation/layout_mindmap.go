package presentation

import (
	"math"
)

// The mindmap block (docs/presentation-engine.md §6.4): the static render
// mirrors the web client's Mermaid mindmap — the root as a circle at the
// center, level-1 branches alternating right/left, every node a branch-
// colored rounded rect, links stroked in the branch color (thick on the
// root's branches, thin deeper). Converting the tree into the flow layout
// produced boxes and arrows — readable, but nothing a reader recognizes as
// the mind map the client shows, and the exported document must match it.
// The one deliberate deviation: the layout is a tidy two-sided tree, not
// mermaid's organic radial arrangement — deterministic, and it fits a fixed
// frame width.

const (
	mindLabelSize  = 11.0
	mindNoteSize   = 9.5
	mindRootSize   = 13.0
	mindPadX       = 14.0
	mindPadY       = 6.0
	mindRootPadX   = 18.0
	mindRootPadY   = 10.0
	mindLevelGap   = 34.0 // horizontal distance between level columns
	mindTrunkGap   = 26.0 // distance between the root and the first column
	mindSiblingGap = 12.0 // vertical distance between sibling subtrees
	mindNoteGap    = 3.0
	mindMaxNodeW   = 170.0
	mindMaxRootW   = 230.0
	mindOuterPad   = 6.0
)

func (l *layout) drawMindmapBlock(c Component, x, y, width float64) float64 {
	var data MindmapData
	_ = decodeStrict(c.Data, &data)
	frag := layoutMindmap(data.Root, width, l.theme)
	return l.drawFragmentWithOptionalTitle("", frag, x, y)
}

// mindBox is one laid-out mindmap node in signed coordinates: the root
// center is the origin, right-side columns grow toward +x, left-side toward
// -x. Everything is translated into frame coordinates at the end.
type mindBox struct {
	depth     int // root = 0
	branch    int // index among the root's children; the root itself is -1
	side      int // +1 right, -1 left; the root is 0
	x, y      float64
	w, h      float64
	lines     []string
	noteLines []string
	children  []*mindBox
}

// mindMeasure builds the box tree, measuring every node with the same font
// metrics the emitters draw with. Branch (color) and side are inherited from
// the depth-1 ancestor; the root's own children alternate right/left by
// index and start a new branch each.
func mindMeasure(node MindNode, depth, branch, side int) *mindBox {
	b := &mindBox{depth: depth, branch: branch, side: side}
	if depth == 0 {
		// The root renders as the client's `root((label))` circle: big enough
		// to hold its wrapped text block (a centered rectangle fits a circle
		// when its half-diagonal clears the radius).
		b.lines = wrapText(node.Label, mindRootSize, false, false, mindMaxRootW-2*mindRootPadX)
		tw := mindLinesWidth(b.lines, mindRootSize) + 2*mindRootPadX
		th := float64(len(b.lines))*lineHeight(mindRootSize) + 2*mindRootPadY
		r := math.Hypot(tw/2, th/2) + 8
		if r < 34 {
			r = 34
		}
		b.w, b.h = 2*r, 2*r
	} else {
		b.lines = wrapText(node.Label, mindLabelSize, false, false, mindMaxNodeW-2*mindPadX)
		if node.Note != "" {
			b.noteLines = wrapText(node.Note, mindNoteSize, false, false, mindMaxNodeW-2*mindPadX)
		}
		w := mindLinesWidth(b.lines, mindLabelSize)
		for _, line := range b.noteLines {
			if lw := measureText(mindNoteSize, false, false, line); lw > w {
				w = lw
			}
		}
		b.w = w + 2*mindPadX
		b.h = float64(len(b.lines))*lineHeight(mindLabelSize) + 2*mindPadY
		if len(b.noteLines) > 0 {
			b.h += mindNoteGap + float64(len(b.noteLines))*lineHeight(mindNoteSize)
		}
	}
	for i, child := range node.Children {
		childBranch, childSide := branch, side
		if depth == 0 {
			childBranch, childSide = i, 1
			if i%2 == 1 {
				childSide = -1
			}
		}
		b.children = append(b.children, mindMeasure(child, depth+1, childBranch, childSide))
	}
	return b
}

func mindLinesWidth(lines []string, size float64) float64 {
	w := 0.0
	for _, line := range lines {
		if lw := measureText(size, false, false, line); lw > w {
			w = lw
		}
	}
	return w
}

// mindSubtreeH is the vertical span a subtree reserves: its own height or
// the stacked children spans, whichever is taller.
func mindSubtreeH(b *mindBox) float64 {
	if len(b.children) == 0 {
		return b.h
	}
	sum := 0.0
	for _, child := range b.children {
		sum += mindSubtreeH(child)
	}
	sum += float64(len(b.children)-1) * mindSiblingGap
	if sum > b.h {
		return sum
	}
	return b.h
}

// mindPlaceY assigns vertical positions: children stack from yTop, the node
// centers on the span its children occupy.
func mindPlaceY(b *mindBox, yTop float64) {
	if len(b.children) == 0 {
		b.y = yTop
		return
	}
	cursor := yTop
	for _, child := range b.children {
		mindPlaceY(child, cursor)
		cursor += mindSubtreeH(child) + mindSiblingGap
	}
	first, last := b.children[0], b.children[len(b.children)-1]
	b.y = (first.y+last.y+last.h)/2 - b.h/2
}

// mindPlaceX assigns horizontal positions from the per-level column offsets:
// right-side boxes hang their left edge on the column, left-side boxes their
// right edge.
func mindPlaceX(b *mindBox, level int, offsets map[int]float64) {
	switch {
	case b.side > 0:
		b.x = offsets[level]
	case b.side < 0:
		b.x = -(offsets[level] + b.w)
	}
	for _, child := range b.children {
		mindPlaceX(child, level+1, offsets)
	}
}

// mindLevelWidths collects the widest node per level of one side's forest.
func mindLevelWidths(boxes []*mindBox, level int, widths map[int]float64) {
	for _, b := range boxes {
		if b.w > widths[level] {
			widths[level] = b.w
		}
		mindLevelWidths(b.children, level+1, widths)
	}
}

func layoutMindmap(root MindNode, width float64, theme Theme) Drawing {
	tree := mindMeasure(root, 0, -1, 0)
	var right, left []*mindBox
	for _, child := range tree.children {
		if child.side > 0 {
			right = append(right, child)
		} else {
			left = append(left, child)
		}
	}

	// Vertical placement: each side stacks its branches from the top; the
	// taller side sets the total height the root centers on.
	var placeSide func(boxes []*mindBox)
	placeSide = func(boxes []*mindBox) {
		cursor := 0.0
		for _, b := range boxes {
			mindPlaceY(b, cursor)
			cursor += mindSubtreeH(b) + mindSiblingGap
		}
	}
	placeSide(right)
	placeSide(left)
	totalH := tree.h
	if h := mindSideH(right); h > totalH {
		totalH = h
	}
	if h := mindSideH(left); h > totalH {
		totalH = h
	}
	tree.y = totalH/2 - tree.h/2
	tree.x = -tree.w / 2

	// Horizontal placement: column offsets per side, widest node per level.
	offsets := func(boxes []*mindBox) map[int]float64 {
		widths := map[int]float64{}
		mindLevelWidths(boxes, 1, widths)
		offs := map[int]float64{1: tree.w/2 + mindTrunkGap}
		for level := 2; ; level++ {
			if _, ok := widths[level-1]; !ok {
				break
			}
			offs[level] = offs[level-1] + widths[level-1] + mindLevelGap
		}
		return offs
	}
	offsR, offsL := offsets(right), offsets(left)
	for _, b := range right {
		mindPlaceX(b, 1, offsR)
	}
	for _, b := range left {
		mindPlaceX(b, 1, offsL)
	}

	ramp := [6]string{theme.Accent, theme.Success, theme.Warning, theme.Danger, theme.Purple, theme.Cyan}
	var ops []DrawOp
	// Links first: they run under the nodes. Mermaid paints each mindmap link
	// in the child's branch color, thick (11px) on the root's branches and
	// 3px deeper in — at the static render's 11pt type that is 7.5pt / 2pt.
	var walkEdges func(b *mindBox)
	walkEdges = func(b *mindBox) {
		for _, child := range b.children {
			x1, x2 := b.x+b.w, child.x
			if child.side < 0 {
				x1, x2 = b.x, child.x+child.w
			}
			width := 2.0
			if b.depth == 0 {
				width = 7.5
			}
			ops = append(ops, Poly{
				Points: mindCurve(x1, b.y+b.h/2, x2, child.y+child.h/2),
				Color:  ramp[child.branch%len(ramp)],
				Width:  width,
			})
			walkEdges(child)
		}
	}
	walkEdges(tree)

	rootFill := theme.MindmapRoot
	var walkNodes func(b *mindBox)
	walkNodes = func(b *mindBox) {
		if b.depth == 0 {
			ops = append(ops, Dot{CX: b.x + b.w/2, CY: b.y + b.h/2, R: b.w / 2, Color: rootFill})
			ops = mindText(ops, b, readableOnFill(rootFill))
		} else {
			fill := ramp[b.branch%len(ramp)]
			ops = mindRoundedRect(ops, b.x, b.y, b.w, b.h, fill)
			ops = mindText(ops, b, theme.TextPrimary)
		}
		for _, child := range b.children {
			walkNodes(child)
		}
	}
	walkNodes(tree)

	// Frame coordinates: scale the natural width down to the frame when the
	// map is wider than the block (the whole map shrinks uniformly, the way a
	// scaled SVG viewport does), then center what is left.
	minX, maxX := math.Inf(1), math.Inf(-1)
	top, bottom := math.Inf(1), math.Inf(-1)
	var walkExtent func(b *mindBox)
	walkExtent = func(b *mindBox) {
		if b.x < minX {
			minX = b.x
		}
		if b.x+b.w > maxX {
			maxX = b.x + b.w
		}
		if b.y < top {
			top = b.y
		}
		if b.y+b.h > bottom {
			bottom = b.y + b.h
		}
		for _, child := range b.children {
			walkExtent(child)
		}
	}
	walkExtent(tree)
	naturalW := maxX - minX
	s := 1.0
	if naturalW+2*mindOuterPad > width {
		s = width / (naturalW + 2*mindOuterPad)
		if s < 0 {
			s = 0
		}
		for i, op := range ops {
			ops[i] = scaleOp(op, s)
		}
	}
	dx := (width-naturalW*s)/2 - minX*s
	dy := mindOuterPad - top*s
	for i, op := range ops {
		ops[i] = translateOp(op, dx, dy)
	}
	return Drawing{Width: width, Height: (bottom-top)*s + 2*mindOuterPad, Ops: ops}
}

func mindSideH(boxes []*mindBox) float64 {
	sum := 0.0
	for i, b := range boxes {
		if i > 0 {
			sum += mindSiblingGap
		}
		sum += mindSubtreeH(b)
	}
	return sum
}

// mindRoundedRect appends one filled rounded rectangle — the client's node
// shape (rect rx=5) — as a closed polygon: the PNG rasterizer has no
// rounded-rect primitive, and a polygon fill renders identically in both
// emitters.
func mindRoundedRect(ops []DrawOp, x, y, w, h float64, color string) []DrawOp {
	const r = 5.0
	if 2*r > w || 2*r > h {
		ops = append(ops, Rect{X: x, Y: y, W: w, H: h, Fill: color})
		return ops
	}
	pts := []Point{{X: x + r, Y: y}, {X: x + w - r, Y: y}}
	arc := func(cx, cy, a0, a1 float64) {
		for i := 0; i <= 2; i++ {
			a := a0 + (a1-a0)*float64(i)/2
			pts = append(pts, Point{X: cx + r*math.Cos(a), Y: cy + r*math.Sin(a)})
		}
	}
	arc(x+w-r, y+r, -math.Pi/2, 0)
	arc(x+w-r, y+h-r, 0, math.Pi/2)
	arc(x+r, y+h-r, math.Pi/2, math.Pi)
	arc(x+r, y+r, math.Pi, math.Pi*1.5)
	return append(ops, Poly{Points: pts, Fill: color})
}

// mindText centers the label (and the optional note, smaller) inside a box.
func mindText(ops []DrawOp, b *mindBox, color string) []DrawOp {
	size := mindLabelSize
	if b.depth == 0 {
		size = mindRootSize
	}
	lh := lineHeight(size)
	textH := float64(len(b.lines)) * lh
	if len(b.noteLines) > 0 {
		textH += mindNoteGap + float64(len(b.noteLines))*lineHeight(mindNoteSize)
	}
	cx := b.x + b.w/2
	y := b.y + (b.h-textH)/2
	for _, line := range b.lines {
		ops = append(ops, Glyph{X: cx, Y: y + size*0.93, Size: size, Color: color, Anchor: "middle", Text: line})
		y += lh
	}
	if len(b.noteLines) > 0 {
		y += mindNoteGap
		for _, line := range b.noteLines {
			ops = append(ops, Glyph{X: cx, Y: y + mindNoteSize*0.93, Size: mindNoteSize, Color: color, Anchor: "middle", Text: line})
			y += lineHeight(mindNoteSize)
		}
	}
	return ops
}

// mindCurve samples the cubic Bezier between a parent's side edge and a
// child's inner edge — the smooth S-curve of a mind map link (no arrowheads:
// mind map links carry no direction).
func mindCurve(x1, y1, x2, y2 float64) []Point {
	const segments = 16
	dx := (x2 - x1) * 0.45
	c1x, c2x := x1+dx, x2-dx
	pts := make([]Point, segments+1)
	for i := 0; i <= segments; i++ {
		t := float64(i) / segments
		u := 1 - t
		pts[i] = Point{
			X: u*u*u*x1 + 3*u*u*t*c1x + 3*u*t*t*c2x + t*t*t*x2,
			Y: u*u*u*y1 + 3*u*u*t*y1 + 3*u*t*t*y2 + t*t*t*y2,
		}
	}
	return pts
}

// readableOnFill picks the label color for text painted ON a fill — the same
// luminance rule the client applies to mermaid band labels: yellow bands get
// dark text, blue bands light text.
func readableOnFill(fill string) string {
	r, g, b, ok := parseHexColor(fill)
	if !ok {
		return "#FBF8F2"
	}
	linear := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	luminance := 0.2126*linear(r) + 0.7152*linear(g) + 0.0722*linear(b)
	if luminance > 0.45 {
		return "#14201D"
	}
	return "#FBF8F2"
}

// scaleOp multiplies one draw op's geometry by s. The mindmap uses it to fit
// a map wider than the frame: text and strokes shrink with the geometry,
// exactly like a scaled SVG viewport.
func scaleOp(op DrawOp, s float64) DrawOp {
	switch v := op.(type) {
	case Rect:
		v.X, v.Y, v.W, v.H = v.X*s, v.Y*s, v.W*s, v.H*s
		v.Radius, v.StrokeWidth = v.Radius*s, v.StrokeWidth*s
		return v
	case Segment:
		v.X1, v.Y1, v.X2, v.Y2 = v.X1*s, v.Y1*s, v.X2*s, v.Y2*s
		v.Width *= s
		return v
	case Glyph:
		v.X, v.Y, v.Size = v.X*s, v.Y*s, v.Size*s
		return v
	case Wedge:
		v.CX, v.CY, v.R, v.Inner = v.CX*s, v.CY*s, v.R*s, v.Inner*s
		return v
	case Poly:
		pts := make([]Point, len(v.Points))
		copy(pts, v.Points)
		for i := range pts {
			pts[i].X *= s
			pts[i].Y *= s
		}
		v.Points = pts
		v.Width *= s
		return v
	case Dot:
		v.CX, v.CY, v.R = v.CX*s, v.CY*s, v.R*s
		return v
	case Arrow:
		v.X, v.Y, v.Size = v.X*s, v.Y*s, v.Size*s
		return v
	default:
		return op
	}
}
