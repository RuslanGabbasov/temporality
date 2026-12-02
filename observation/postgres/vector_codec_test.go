package postgres

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// The vector codec is what the semantic tier pays for on every read: a
// round-trip must be bit-exact (cosine compares floats, a lossy codec would
// silently reorder neighbors), legacy JSON rows must keep reading so the
// bytea migration can land at any moment, and corrupt rows of either shape
// must be reported rather than decoded into garbage.
func TestVectorCodecRoundTrip(t *testing.T) {
	vector := []float32{0, 1, -1, 0.5, -0.5, 1.5e-38, math.MaxFloat32, -math.MaxFloat32, float32(math.Pi), 1e-45}
	raw := encodeVector(vector)
	require.Len(t, raw, 4*len(vector))
	decoded, ok := decodeStoredVector(raw, len(vector))
	require.True(t, ok)
	require.Equal(t, vector, decoded)

	// Bit-exactness for specials: NaN payloads and infinities survive too.
	specials := []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1))}
	decoded, ok = decodeStoredVector(encodeVector(specials), len(specials))
	require.True(t, ok)
	require.True(t, math.IsNaN(float64(decoded[0])))
	require.Equal(t, specials[1:], decoded[1:])
}

func TestVectorCodecLayoutIsLittleEndianFloat32(t *testing.T) {
	// 1.0 = 0x3F800000 in IEEE 754 → little-endian bytes 00 00 80 3F.
	require.Equal(t, []byte{0x00, 0x00, 0x80, 0x3f}, encodeVector([]float32{1}))
	require.Equal(t, []byte{}, encodeVector(nil))
}

func TestVectorCodecReadsLegacyJSONRows(t *testing.T) {
	// Rows written before the bytea migration: a JSON float array. The
	// migration runs at boot, but an older binary may still be writing JSON
	// in a rolling deploy — those rows must read.
	legacy := []byte(`[0.1, -2.5, 3.25, 1e-8]`)
	decoded, ok := decodeStoredVector(legacy, 4)
	require.True(t, ok)
	require.Equal(t, []float32{0.1, -2.5, 3.25, 1e-8}, decoded)

	// A one-dimensional vector is the one case where the JSON array is
	// shorter than the binary — it still routes through the JSON path.
	single := []byte(`[0.5]`)
	decoded, ok = decodeStoredVector(single, 1)
	require.True(t, ok)
	require.Equal(t, []float32{0.5}, decoded)
}

func TestVectorCodecJSONShapedBinaryFallsBackToBinary(t *testing.T) {
	// A float32 whose least-significant mantissa byte is 0x5B ('[') makes the
	// binary row open like JSON. The JSON parse of raw binary fails and the
	// length check routes it back to the binary path. 0x3F80005B is a valid
	// float32 just above 1.0.
	bracket := math.Float32frombits(0x3f80005b)
	require.Equal(t, byte('['), encodeVector([]float32{bracket})[0])
	decoded, ok := decodeStoredVector(encodeVector([]float32{bracket}), 1)
	require.True(t, ok)
	require.Equal(t, bracket, decoded[0])

	// Same shape with more dimensions: the first byte is '[', the rest is not
	// JSON — the parse fails, the length matches, the binary read wins.
	raw := encodeVector([]float32{bracket, 2, 3})
	decoded, ok = decodeStoredVector(raw, 3)
	require.True(t, ok)
	require.Equal(t, []float32{bracket, 2, 3}, decoded)
}

func TestVectorCodecRejectsCorruptRows(t *testing.T) {
	// Truncated binary, a dimension mismatch, and non-vector JSON all report
	// false instead of yielding a vector the matcher would score.
	for name, tc := range map[string]struct {
		raw []byte
		dim int
	}{
		"truncated binary":  {encodeVector([]float32{1, 2, 3})[:5], 3},
		"length mismatch":   {encodeVector([]float32{1, 2}), 3},
		"json wrong length": {[]byte(`[1, 2]`), 3},
		"json object":       {[]byte(`{"a":1}`), 1},
		"empty":             {nil, 0},
		"garbage":           {[]byte("not a vector"), 4},
	} {
		_, ok := decodeStoredVector(tc.raw, tc.dim)
		require.False(t, ok, name)
	}
}

// The JSON float array the previous schema wrote must decode through the
// same path the migration reads it with — the test pins the legacy shape so
// a change to encoding/json's float formatting cannot surprise the migration.
func TestVectorCodecLegacyShapeMatchesJSONMarshal(t *testing.T) {
	vector := []float32{0.1, -2.5, 3.25, 1e-8}
	legacy, err := json.Marshal(vector)
	require.NoError(t, err)
	decoded, ok := decodeStoredVector(legacy, len(vector))
	require.True(t, ok)
	require.Equal(t, vector, decoded)
}
