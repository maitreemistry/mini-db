// Package storage implements the pager: fixed 4096-byte pages, the page
// cache, the database header on page 0, and transactions (Begin, Commit,
// Rollback, Checkpoint) logged through the WAL in package txn.
package storage
