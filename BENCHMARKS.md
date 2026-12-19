# Benchmarks

What minidb's design choices cost and buy, measured. Numbers are from one laptop, so read them as orders of magnitude, not exact figures.

**Machine:** Intel Core Ultra 7 256V (8 cores), 8 GB RAM, Windows 11 running Ubuntu 24.04 in WSL2, on the Linux ext4 filesystem (real fsync). Go 1.27.4, SQLite 3.45.1.

## How to run them

```
go test -run '^$' -bench . -benchtime 3x -count 5 -benchmem ./internal/exec
go run ./bench/sqlitecompare
```

The first runs the `testing.B` benchmarks in [internal/exec/bench_test.go](internal/exec/bench_test.go). The second runs the same SQL on minidb and on SQLite. It needs the `sqlite3` command-line tool (`sudo apt install sqlite3` on Ubuntu), and without it, it prints only minidb's column.

Every statement in both goes through the same path as the REPL: the SQL text is parsed, planned and executed, so all the times include parsing.

The test table is `users (id INT, name TEXT(32), email TEXT(64), age INT, PRIMARY KEY (id))`. A row is 112 bytes, so 34 rows fit in a 4 KB leaf. The 100,000 rows are inserted in a shuffled id order, so leaves split all over the tree, as with real data, rather than only at the right edge. Every row has a different email.

## minidb results (`testing.B`)

The median of 5 runs, each of 3 iterations:

| Benchmark | One op is | Time per op | Throughput |
|---|---|---:|---:|
| `Insert100kOneTxn` | 100,000 INSERTs inside `BEGIN … COMMIT` | 336 ms | **298,000 rows/s** |
| `Insert1kAutoCommit` | 1,000 INSERTs, each its own transaction | 921 ms | **1,085 rows/s** |
| `PointLookup10k` | 10,000 `SELECT … WHERE id = ?` | 19.5 ms | **513,000 lookups/s** (1.9 µs each) |
| `FullScan100k` | one scan of 100,000 rows (`WHERE name = 'nobody'`) | 12.3 ms | **8.1 million rows/s** |
| `EmailLookup/no_index` | 100 `SELECT … WHERE email = ?`, no index | 1,197 ms | **84 lookups/s** (12 ms each) |
| `EmailLookup/index` | the same 100 queries, with `idx_email` | 0.38 ms | **262,000 lookups/s** (3.8 µs each) |

### What the numbers show

**One transaction instead of 100,000: about 275× faster.** Each auto-committed INSERT appends its pages to the write-ahead log and calls fsync, and the commit counts only once fsync returns. Here an fsync costs about 0.9 ms, which caps auto-commit at about 1,100 rows/s: 100,000 rows would take about 92 seconds. Inside one transaction the same 100,000 rows take 0.34 s. There is one WAL write and one fsync at COMMIT, plus the checkpoint that commit triggers, which copies the 4,257 pages into the `.db` file and fsyncs it once. This is the same reason real databases tell you to batch writes into transactions.

**The index makes an email lookup about 3,100× faster** (12 ms to 3.8 µs). Without it, every lookup is a full scan: it reads all 100,000 rows and checks the email on each. With it, the lookup is one `Seek` into the index tree, which lands on the key range `[hash(email)<<32, hash(email)<<32 | 0xFFFFFFFF]`. Then comes one primary-key lookup in the table, and a re-check of the real email value in case two emails hash the same. That is two tree descents, 5 page reads (the index tree is 2 levels deep, the table 3), instead of the table's roughly 4,200 leaf pages. A full scan grows with the table size; an index lookup grows with the tree depths.

**A point lookup costs 1.9 µs**, including parsing the SELECT. The tree is 3 levels deep, so a lookup reads 3 cached pages and does a binary search in each.

**Memory:** the full scan allocates 4 objects per row (the `Row` slice and its decoded strings), which shows in `-benchmem` as 400,000 allocations per scan. That is the main thing a faster minidb would change; see below.

## Side by side with SQLite

`go run ./bench/sqlitecompare`, the median of 3 runs:

| Workload | minidb | SQLite | minidb / SQLite |
|---|---:|---:|---:|
| 100k INSERTs in one transaction | 299.5 ms | 211.5 ms | 1.4× |
| 1,000 INSERTs, each auto-committed | 1,032.6 ms | 673.6 ms | 1.5× |
| 10k point lookups by id | 27.5 ms | 44.1 ms | 0.6× |
| 10 full scans of 100k rows | 125.3 ms | 26.5 ms | 4.7× |
| 100 email lookups, no index | 1,154.3 ms | 310.7 ms | 3.7× |
| CREATE INDEX on 100k rows | 119.4 ms | 51.1 ms | 2.3× |
| 100 email lookups, with index | 0.7 ms | 1.2 ms | 0.6× |

A ratio above 1 means minidb is slower.

**How it's measured:**

- Both sides get the identical SQL text, workload by workload, against a database file on disk.
- minidb runs in-process: open the file, run every statement, close it (which checkpoints).
- SQLite runs as one `sqlite3` process per workload, reading the statements from a pipe and writing its results to `/dev/null`. The start-up time of an empty `sqlite3` run (about 1 ms) is subtracted.
- SQLite is in WAL mode with `synchronous=FULL`, so it fsyncs on every commit, as minidb does.

**Reading it:**

- **Writes: minidb is within 1.5× of SQLite.** The bulk load is limited by building B+ tree pages, and auto-commit by the fsync per commit, for both. SQLite's per-commit cost is still lower (about 0.67 ms against 1 ms). I haven't profiled where the difference goes.
- **Full scans: SQLite is about 5× faster.** minidb decodes every row into Go values (allocating strings) before checking the WHERE. SQLite compares the value straight from the page bytes and decodes only the columns it needs.
- **Point and index lookups: minidb looks faster, but this is not a fair win.** minidb returns rows as Go values in the same process. `sqlite3` formats each result row as text and writes it to a pipe, which dominates when a query takes microseconds. What the table does show is that both are in the same range of a few microseconds per lookup. That's what a 3-level B+ tree predicts for either one.
- **CREATE INDEX** varied the most between runs (49–124 ms for minidb), most likely from Go garbage-collection pauses during the build.

## Limits of these numbers

- One machine, one run of each configuration, under WSL2. fsync costs on other disks and filesystems differ a lot, and the auto-commit rows depend on almost nothing else.
- minidb keeps every page it has read in memory (the cache never evicts), so after the first touch every read is a memory access. The 100k-row table is 4,257 pages (17 MB on disk; leaves end up about 70% full after random-order inserts), which fits easily. SQLite's default page cache is about 2 MB, and it reads the rest from the OS cache.
- These are single-client, single-table workloads. minidb has no concurrency, no joins and no query optimizer beyond its four plans, so there is nothing else to compare.
