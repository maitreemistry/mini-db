package btree

import "hash/fnv"

// EncodeInt maps an int32 to a uint32 whose unsigned order matches the
// signed order of the inputs: -2147483648 -> 0, -1 -> 0x7FFFFFFF,
// 0 -> 0x80000000, 2147483647 -> 0xFFFFFFFF.
//
// Why: tree keys are compared as unsigned numbers. In two's complement a
// negative number has its top bit set, so compared unsigned, -1
// (0xFFFFFFFF) would sort after 7. Flipping the sign bit moves negatives
// below positives and keeps the order within each half.
func EncodeInt(v int32) uint32 {
	return uint32(v) ^ 0x80000000
}

// DecodeInt reverses EncodeInt. Flipping the same bit twice restores it.
func DecodeInt(k uint32) int32 {
	return int32(k ^ 0x80000000)
}

// IndexKey builds a secondary index key: the indexed value's colKey in the
// high 32 bits and the row's encoded primary key in the low 32 bits.
//
// Why both: an index can hold many rows with the same value, but tree keys
// must be unique. With the pk in the low half, equal values give distinct
// keys that sit next to each other, so all rows with one value form one
// contiguous key range (see IndexRange), sorted by pk.
func IndexKey(colKey uint32, pk int32) uint64 {
	return uint64(colKey)<<32 | uint64(EncodeInt(pk))
}

// IndexPK returns the primary key stored in the low half of an index key.
func IndexPK(key uint64) int32 {
	return DecodeInt(uint32(key))
}

// IndexRange returns the smallest and largest index keys with the given
// colKey: every row whose indexed value has this colKey lies in [lo, hi].
func IndexRange(colKey uint32) (lo, hi uint64) {
	lo = uint64(colKey) << 32
	return lo, lo | 0xFFFFFFFF
}

// TextKey is the colKey of a TEXT value: its 32-bit FNV-1a hash. Different
// texts can share a hash, so an index lookup on a TEXT column can return
// rows whose value only hashes the same; the executor re-checks the real
// value. (Hashing loses order, which is why a TEXT index only serves "=".)
func TextKey(s string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(s)) // a hash.Hash's Write never returns an error
	return h.Sum32()
}
