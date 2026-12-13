package btree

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
