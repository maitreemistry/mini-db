// Package txn implements the write-ahead log file: record encoding,
// append, fsync and truncate. It deals only in page numbers and 4096-byte
// slices; the pager in package storage decides what to log and when.
package txn
