package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporality-project/temporality/controlplane"
	"github.com/temporality-project/temporality/observation"
)

// embeddingStoreFake records the last upsert; the handler type-asserts the
// store to the embeddingsStore interface, so the fake must satisfy exactly it.
type embeddingStoreFake struct {
	observation.Store // panics on use — only the embeddings surface is real
	stored            map[string][]float32
	model             string
}

func (f *embeddingStoreFake) UpsertKnowledgeEmbeddings(_ context.Context, model string, items map[string][]float32) error {
	f.model = model
	f.stored = items
	return nil
}

func (f *embeddingStoreFake) ListKnowledgeEmbeddingGaps(context.Context, string, int) ([]observation.KnowledgeEmbeddingGap, error) {
	return nil, nil
}

// A realistic vector batch (256 × 384 float32 as JSON) is several megabytes —
// well past the default 1 MiB decode cap. The batch endpoint must accept it:
// a cap-truncated body decoded as "unexpected EOF" and every backfill pass
// failed with HTTP 400 (kernel log: embedding backfill: publish).
func TestPutKnowledgeEmbeddingsLargeBatch(t *testing.T) {
	store := &embeddingStoreFake{}
	gate, err := controlplane.NewGate("writertoken-1234567890:kernel:writer:*")
	require.NoError(t, err)
	handler := New(store, slog.New(slog.NewTextHandler(io.Discard, nil)), gate)

	const count, dim = 512, 384
	items := make(map[string][]float32, count)
	for i := 0; i < count; i++ {
		vector := make([]float32, dim)
		for j := range vector {
			// Full-precision mantissas: a float32 marshals with up to ~17
			// significant digits, which is exactly how real embeddings travel.
			vector[j] = float32(i*7+j%53)/53.0 + float32(j%11)*0.1234567890123
		}
		items[strconv.Itoa(i)] = vector
	}
	payload, err := json.Marshal(map[string]any{"model": "e5-small", "items": items})
	require.NoError(t, err)
	require.Greater(t, len(payload), 1<<20, "the fixture must exceed the default decode cap for the test to mean anything")

	request := httptest.NewRequest(http.MethodPut, "/v1/observations/knowledge/embeddings", strings.NewReader(string(payload)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer writertoken-1234567890")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, "body = %s", recorder.Body.String())
	require.Len(t, store.stored, count)
	require.Equal(t, "e5-small", store.model)
}

// neighborStoreFake serves a fixed vector corpus through the same interface the
// handler type-asserts; everything else panics.
type neighborStoreFake struct {
	embeddingStoreFake
	vectors map[string][]float32
}

func (f *neighborStoreFake) ListKnowledgeEmbeddings(context.Context, string, []string) (map[string][]float32, error) {
	return f.vectors, nil
}

// topNeighbors must return exactly the K best candidates, best first — the
// heap is an optimization of the old full sort, not a change of answer.
func TestTopNeighborsMatchesNaiveSort(t *testing.T) {
	const n = 1000
	src := rand.New(rand.NewSource(7))
	candidates := make([]neighbor, n)
	for i := range candidates {
		candidates[i] = neighbor{ID: strconv.Itoa(i), Score: float32(src.Float64())}
	}
	want := append([]neighbor(nil), candidates...)
	sort.SliceStable(want, func(i, j int) bool { return want[i].Score > want[j].Score })
	want = want[:neighborLimit]

	got := topNeighbors(candidates, 0)
	require.Equal(t, want, got)
}

// The min_score floor is applied inside the selection, and a short corpus
// returns fewer than K rather than padding.
func TestTopNeighborsRespectsFloorAndShortCorpus(t *testing.T) {
	candidates := []neighbor{
		{ID: "a", Score: 0.9}, {ID: "b", Score: 0.5}, {ID: "c", Score: 0.2}, {ID: "d", Score: 0.36},
	}
	got := topNeighbors(candidates, 0.35)
	require.Equal(t, []neighbor{{ID: "a", Score: 0.9}, {ID: "b", Score: 0.5}, {ID: "d", Score: 0.36}}, got)
	require.Empty(t, topNeighbors(candidates, 0.95))
}

// End to end: the handler answers neighbors of the queried id in descending
// score order, excludes the id itself, and honours min_score.
func TestKnowledgeEmbeddingNeighbors(t *testing.T) {
	store := &neighborStoreFake{vectors: map[string][]float32{
		"q":  {1, 0},
		"x":  {1, 0},    // identical → 1.0
		"y":  {1, 1},    // ~0.707
		"z":  {0, 1},    // orthogonal → 0, below floor
		"dd": {1, 0, 0}, // other dimension → skipped
	}}
	gate, err := controlplane.NewGate("readertoken-1234567890:kernel:reader:*")
	require.NoError(t, err)
	handler := New(store, slog.New(slog.NewTextHandler(io.Discard, nil)), gate)

	request := httptest.NewRequest(http.MethodGet, "/v1/observations/knowledge/embeddings/neighbors?id=q", nil)
	request.Header.Set("Authorization", "Bearer readertoken-1234567890")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, "body = %s", recorder.Body.String())

	var body struct {
		Neighbors []neighbor `json:"neighbors"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, []neighbor{{ID: "x", Score: 1}, {ID: "y", Score: float32(1 / math.Sqrt2)}}, body.Neighbors)
}
