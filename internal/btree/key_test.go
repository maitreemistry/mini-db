package btree

import (
	"math"
	"testing"
)

func TestEncodeIntKnownValues(t *testing.T) {
	tests := []struct {
		v    int32
		want uint32
	}{
		{math.MinInt32, 0x00000000},
		{-1, 0x7FFFFFFF},
		{0, 0x80000000},
		{1, 0x80000001},
		{math.MaxInt32, 0xFFFFFFFF},
	}
	for _, tt := range tests {
		if got := EncodeInt(tt.v); got != tt.want {
			t.Errorf("EncodeInt(%d) = %#08x, want %#08x", tt.v, got, tt.want)
		}
		if got := DecodeInt(tt.want); got != tt.v {
			t.Errorf("DecodeInt(%#08x) = %d, want %d", tt.want, got, tt.v)
		}
	}
}

// Encoding must keep the order: a < b exactly when EncodeInt(a) < EncodeInt(b).
func TestEncodeIntKeepsOrder(t *testing.T) {
	values := []int32{math.MinInt32, math.MinInt32 + 1, -1000, -5, -1, 0, 1, 5, 7, 1000, math.MaxInt32 - 1, math.MaxInt32}
	for i, a := range values {
		if DecodeInt(EncodeInt(a)) != a {
			t.Errorf("round trip of %d failed", a)
		}
		for _, b := range values[i+1:] {
			if EncodeInt(a) >= EncodeInt(b) {
				t.Errorf("%d < %d but EncodeInt gives %#x >= %#x", a, b, EncodeInt(a), EncodeInt(b))
			}
		}
	}
	// Without the encoding, unsigned order puts -5 after 7: the bug the
	// encoding exists to prevent.
	neg, pos := int32(-5), int32(7)
	if uint32(neg) < uint32(pos) {
		t.Error("expected raw uint32(-5) > uint32(7)")
	}
}

func TestTextKeyKnownValues(t *testing.T) {
	// FNV-1a 32-bit reference values.
	for s, want := range map[string]uint32{
		"":       0x811c9dc5,
		"a":      0xe40c292c,
		"foobar": 0xbf9cf968,
	} {
		if got := TextKey(s); got != want {
			t.Errorf("TextKey(%q) = %#x, want %#x", s, got, want)
		}
	}
}

func TestIndexKey(t *testing.T) {
	pks := []int32{math.MinInt32, -1, 0, 1, 42, math.MaxInt32}
	for _, colKey := range []uint32{0, 1, EncodeInt(-5), TextKey("bob"), math.MaxUint32} {
		lo, hi := IndexRange(colKey)
		prev := uint64(0)
		for i, pk := range pks {
			k := IndexKey(colKey, pk)
			if IndexPK(k) != pk {
				t.Errorf("IndexPK(IndexKey(%#x, %d)) = %d", colKey, pk, IndexPK(k))
			}
			if k < lo || k > hi {
				t.Errorf("key %#x outside IndexRange(%#x) = [%#x, %#x]", k, colKey, lo, hi)
			}
			// Within one value, keys are sorted by pk (signed order).
			if i > 0 && k <= prev {
				t.Errorf("IndexKey(%#x, %d) not after the previous pk", colKey, pk)
			}
			prev = k
		}
	}
	// Ranges of neighbouring values don't overlap, and their order is the
	// colKey order (so INT values keep their signed order).
	if _, hi := IndexRange(EncodeInt(-1)); hi >= IndexKey(EncodeInt(0), math.MinInt32) {
		t.Error("ranges of -1 and 0 overlap or are out of order")
	}
}
