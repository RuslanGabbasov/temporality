package presentation

// Zero-baseline heuristic for the classic chart block (mirrors the web
// renderer's XYChart): a y-domain that starts at the data minimum draws bars
// as relative slivers and exaggerates noise. All non-negative series start
// at 0 — mirrored for all-negative ones — with ~6% headroom above the peak.

import (
	"sort"
	"strconv"
	"testing"
)

func chartDrawing(t *testing.T, chartType string, values string) Drawing {
	t.Helper()
	doc := mustValid(t, vizDoc(`{"type":"chart","props":{"chartType":"` + chartType + `"},"data":{"labels":["a","b"],"values":[` + values + `]}}`))
	return LayoutDocument(doc, LayoutOptions{})
}

// yTicks collects the numeric y-axis labels: they sit in the left margin with
// Anchor "end"; x labels, titles and legends use other anchors.
func yTicks(frag Drawing) []float64 {
	var ticks []float64
	for _, op := range frag.Ops {
		g, ok := op.(Glyph)
		if !ok || g.Anchor != "end" {
			continue
		}
		if v, err := strconv.ParseFloat(g.Text, 64); err == nil {
			ticks = append(ticks, v)
		}
	}
	return ticks
}

func TestChartZeroBaselineStartsAxisAtZero(t *testing.T) {
	frag := chartDrawing(t, "bar", "87,93")

	sawZeroTick := false
	maxTick := 0.0
	for _, v := range yTicks(frag) {
		if v == 0 {
			sawZeroTick = true
		}
		if v > maxTick {
			maxTick = v
		}
	}
	if !sawZeroTick {
		t.Fatal("non-negative bar values must render a 0 tick — the axis must not start at the data minimum")
	}
	if maxTick < 93 || maxTick > 93*1.2 {
		t.Fatalf("top tick %v must be the peak (93) plus small headroom", maxTick)
	}
}

func TestChartZeroBaselineBarHeightsAreProportional(t *testing.T) {
	frag := chartDrawing(t, "bar", "87,93")

	var heights []float64
	for _, op := range frag.Ops {
		r, ok := op.(Rect)
		if !ok {
			continue
		}
		// Skip the page-background rect spanning the whole frame.
		if r.H >= frag.Height*0.9 {
			continue
		}
		heights = append(heights, r.H)
	}
	if len(heights) < 2 {
		t.Fatalf("expected two bars, got %v", heights)
	}
	// The Ops also carry small legend chips — the bars are the two tallest
	// rects. From a zero baseline the 87 bar is 87/93 ≈ 93.5% of the 93 bar;
	// from the old data-minimum domain it collapsed to 0%.
	sort.Float64s(heights)
	top2 := heights[len(heights)-2:]
	ratio := top2[0] / top2[1]
	if ratio < 0.9 || ratio > 1.0 {
		t.Fatalf("bar heights must be proportional to values from the zero baseline: h(87)/h(93) = %v (rects %v)", ratio, heights)
	}
}

func TestChartZeroBaselineAllNegativeMirrorsToZero(t *testing.T) {
	frag := chartDrawing(t, "bar", "-120,-500")

	sawZeroTick := false
	for _, v := range yTicks(frag) {
		if v == 0 {
			sawZeroTick = true
		}
	}
	if !sawZeroTick {
		t.Fatal("all-negative bar values must render a 0 tick — bars fall from the zero baseline")
	}
}

func TestChartMixedSignKeepsDataDomain(t *testing.T) {
	// profit/loss data spans both signs: 0 is already inside [min,max] — the
	// heuristic must not distort anything, and the ticks must still cover it.
	frag := chartDrawing(t, "bar", "500,-120")

	ticks := yTicks(frag)
	if len(ticks) == 0 {
		t.Fatal("expected y ticks")
	}
	minTick, maxTick := ticks[0], ticks[0]
	for _, v := range ticks {
		if v < minTick {
			minTick = v
		}
		if v > maxTick {
			maxTick = v
		}
	}
	if minTick > 0 || maxTick < 0 {
		t.Fatalf("mixed-sign domain must span zero: ticks %v..%v", minTick, maxTick)
	}
}

func TestChartLineZoomsIntoCloseLargeValues(t *testing.T) {
	// 87..93 is a 6.5% spread: on a zero-based axis the whole variation
	// compresses into the top 6% of the plot. Lines encode by position —
	// they zoom into the spread instead of forcing the zero baseline.
	frag := chartDrawing(t, "line", "87,93")

	ticks := yTicks(frag)
	if len(ticks) == 0 {
		t.Fatal("expected y ticks")
	}
	minTick, maxTick := ticks[0], ticks[0]
	sawZero := false
	for _, v := range ticks {
		if v == 0 {
			sawZero = true
		}
		if v < minTick {
			minTick = v
		}
		if v > maxTick {
			maxTick = v
		}
	}
	if sawZero {
		t.Fatalf("a line over close large values must zoom, not force the zero baseline: ticks %v", ticks)
	}
	if minTick < 80 || maxTick > 100 {
		t.Fatalf("zoomed ticks must hug the data (87..93): got %v..%v", minTick, maxTick)
	}
}

func TestChartLineKeepsZeroBaselineOnWideSpread(t *testing.T) {
	// 10..1000 is a huge relative spread — the zero baseline stays (honest
	// default); the zoom exception is only for close large values.
	frag := chartDrawing(t, "line", "10,1000")

	sawZero := false
	for _, v := range yTicks(frag) {
		if v == 0 {
			sawZero = true
		}
	}
	if !sawZero {
		t.Fatal("a line with a wide relative spread must keep the zero baseline")
	}
}
