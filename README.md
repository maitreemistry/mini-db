# minidb

A small relational database in the style of SQLite, written from scratch in Go.

minidb stores tables in B+ trees on 4 KB pages in a single file. It takes SQL through its own tokenizer and recursive-descent parser, plans each query to read as few rows as it can, and makes every transaction atomic and durable with a write-ahead log that survives crashes. It uses **no external database, storage or parser libraries**: everything is hand-written on the Go standard library.

```
minidb> CREATE TABLE users (id INT, name TEXT(32), email TEXT(64), PRIMARY KEY (id))
Created table users.
minidb> INSERT INTO users VALUES (1, 'alice', 'alice@example.com')
Inserted 1 row.
minidb> INSERT INTO users VALUES (2, 'bob', 'bob@example.com')
Inserted 1 row.
minidb> CREATE INDEX idx_email ON users (email)
Created index idx_email on users (2 rows).
minidb> EXPLAIN SELECT * FROM users WHERE email = 'bob@example.com'
INDEX LOOKUP idx_email (email = 'bob@example.com')
minidb> SELECT id, name FROM users WHERE email = 'bob@example.com'
 id | name
----+------
  2 | bob
(1 row)
minidb> BEGIN
Transaction started.
minidb> DELETE FROM users
Deleted 2 rows.
minidb> ROLLBACK
Rolled back.
```

**Highlights**

- **B+ trees** with leaf and internal node splits, root splits that keep the root's page number, and cursors that walk leaves through sibling links.
- **SQL**: `CREATE TABLE`, `CREATE INDEX`, `DROP TABLE`, `INSERT`, `SELECT` with projection and `WHERE`, `UPDATE`, `DELETE`, `EXPLAIN`, `BEGIN` / `COMMIT` / `ROLLBACK`. Errors give a line and column.
- **A query planner** that picks a point lookup, a secondary-index lookup, a primary-key range scan or a full scan. It can read extra rows but never skips one: the full `WHERE` is re-checked on every row it reads.
- **Transactions and crash recovery**: before-images for rollback, a write-ahead log with per-transaction CRC32 checksums, fsync before a commit is reported, and recovery that replays only complete transactions.
- **Tested layer by layer**: 156 test functions (660 with subtests), including crash tests that cut the log at every byte and flip every byte, a parser fuzz test, and checks that 3,000 random queries return the same rows whatever plan the planner picks.

> **📖 Full documentation:** [DOCUMENTATION.md](DOCUMENTATION.md) is the complete reference. It covers installation, the REPL and every meta command, the full SQL syntax and grammar, transactions, query planning and `EXPLAIN`, indexes, limits, every error message, files and backups, the on-disk formats and the Go API.

## Contents

- [Full documentation (DOCUMENTATION.md)](DOCUMENTATION.md)
- [Why this project exists](#why-this-project-exists)
- [Architecture](#architecture)
- [Storage format](#storage-format)
- [How B+ tree splits work](#how-b-tree-splits-work)
- [How transactions and crash recovery work](#how-transactions-and-crash-recovery-work)
- [How queries are planned](#how-queries-are-planned)
- [Supported SQL](#supported-sql)
- [Benchmarks](#benchmarks)
- [Build and run](#build-and-run)
- [Tests](#tests)
- [Project layout](#project-layout)
- [Limitations](#limitations)

## Why this project exists

Most developers use databases every day without knowing what happens below the SQL. I built minidb to find out:

- how rows are laid out in fixed-size pages on disk, and how a page cache sits on top of the file;
- how a B+ tree stays balanced as it grows;
- how SQL text becomes tokens, then a syntax tree, then a plan;
- how a write-ahead log makes a crash harmless;
- how much an index is actually worth, measured.

Every on-disk format was written down before any code, and every layer is tested on its own through its Go API. The project was built in eight phases, each finished only when all its tests passed:

| Phase | What it added |
|---|---|
| 1 | REPL and an in-memory table |
| 2 | Pager: 4096-byte pages, a page cache, data saved to a file |
| 3 | B+ tree leaf nodes, key encoding, cursors |
| 4 | Node splitting, internal nodes, delete and update |
| 5 | SQL tokenizer and recursive-descent parser |
| 6 | Catalog of tables, executor and query planner |
| 7 | Transactions, write-ahead log and crash recovery |
| 8 | Secondary indexes, `EXPLAIN`, benchmarks |

## Architecture

```
REPL  ->  Tokenizer  ->  Parser  ->  AST
                                     |
                         Planner / Executor
                                     |
                         Catalog (tables, schemas, indexes)
                                     |
                         B+ Tree (one per table / index)
                                     |
                         Pager (4096-byte pages, page cache, transactions)
                                     |                 |
                         data file (<name>.db)    write-ahead log (<name>.db-wal)
```

Each layer talks only to the layer directly below it. The executor never touches raw pages, and the B+ tree knows nothing about SQL. The one exception is `BEGIN` / `COMMIT` / `ROLLBACK`, for which the executor calls the pager directly.

| Layer | Package | What it does |
|---|---|---|
| REPL | `internal/repl` | Reads one statement per line, prints results as aligned tables, runs meta commands (`.tables`, `.schema`, `.btree` …) |
| Parser | `internal/sql`, `internal/sql/ast` | Turns SQL text into tokens, then a syntax tree, with `line, column` error positions |
| Executor | `internal/exec` | Type-checks statements, plans them, reads and writes rows, keeps indexes in step |
| Catalog | `internal/catalog` | Stores table and index definitions in their own B+ tree, cached in memory |
| B+ tree | `internal/btree` | Ordered `uint64` keys with fixed-size values: search, insert with splits, delete, update, cursors |
| Pager | `internal/storage` | Reads and caches 4 KB pages; begin, commit, rollback, checkpoint and recovery |
| Log | `internal/txn` | The write-ahead log file: record format, append, fsync, replay |

## Storage format

Everything is big-endian and every page is 4096 bytes. Page `n` lives at byte offset `n × 4096` of `<name>.db`. Pages are never freed: deleted data just leaves unused space.

### Page 0: the header

| Offset | Size | Field |
|---|---|---|
| 0 | 8 | magic `"MINIDB01"` |
| 8 | 4 | page size (4096) |
| 12 | 4 | page count, including page 0 |
| 16 | 4 | root page of the catalog tree |

The page count lives only here, so allocating a page changes page 0, and page 0 goes through transactions and the log like any other page.

### B+ tree pages

Every tree page starts with `[node type: 1 byte][is root: 1 byte]`.

| Leaf page | | Internal page | |
|---|---|---|---|
| `2` num_cells (4) | | `2` num_keys (4) | |
| `6` next_leaf page (4) | | `6` right_child page (4) | |
| `10` cells: `[key uint64][value]` × n, sorted | | `10` cells: `[child page uint32][key uint64]` × n, sorted | |

- **Internal keys** are upper bounds: every key under `child[i]` is ≤ `key[i]` and greater than `key[i-1]`. Keys above the last `key` are under `right_child`.
- **Capacities:**
  - a leaf holds `(4096 − 10) / (8 + value size)` cells, for example 34 rows of 112 bytes;
  - an internal node holds 340 keys, so it has up to 341 children.
- **There are no parent pointers.** An insert remembers the pages it passed through on the way down, and uses that path to update parents after a split.

### Keys

Every key is a `uint64`. Integers are stored with their sign bit flipped (`uint32(v) ^ 0x80000000`), so that unsigned order is signed order: −5 < 0 < 7.

| Tree | Key |
|---|---|
| Table | the encoded primary key |
| Catalog | the object id (1, 2, 3 …) |
| Secondary index | `colKey << 32 \| encoded primary key`: `colKey` is the encoded value for `INT` columns, or the 32-bit FNV-1a hash for `TEXT` |

Putting the primary key in an index key's low half makes every key unique even when many rows share a value. All rows with one value then sit in a single key range, `[colKey<<32, colKey<<32 | 0xFFFFFFFF]`. Two texts can share a hash, so every index lookup re-checks the real value.

### Rows

Rows have a fixed size per table, with columns in schema order:

- `INT`: a 4-byte two's-complement value;
- `TEXT(n)`: a 4-byte length followed by `n` bytes, zero-padded (`n` counts bytes, default 255).

A row can be at most 1354 bytes, so that at least 3 rows fit in a leaf. The whole row, primary key included, is the table tree's value.

### Catalog

The catalog is a B+ tree of 704-byte rows, one per table or index. Each row holds the kind, the name, the root page, and either the owning table and indexed column (for an index) or up to 16 column definitions and the primary key column (for a table). It is loaded into memory when the database opens, and reloaded after a rollback.

### Write-ahead log (`<name>.db-wal`)

The log is a sequence of records with no file header:

| Record | Layout | Size |
|---|---|---|
| BEGIN | `[type=1][txid uint64]` | 9 |
| PAGE | `[type=2][txid uint64][page number uint32][4096 bytes]` | 4109 |
| COMMIT | `[type=3][txid uint64][crc32 uint32]` | 13 |

The CRC is `crc32.ChecksumIEEE` over every byte of the transaction, from the start of BEGIN up to the CRC field.

## How B+ tree splits work

A split keeps the **lower half** of the cells on the original page and moves the upper half to a new page. The cells are split as a Go slice in memory: a full node plus one more cell doesn't fit in the page.

Here is an example with a leaf capacity of 4. The tree is a single leaf, which is also the root:

```
page 1 (root leaf)  [1 2 3 4]
```

**INSERT 5.** Five cells don't fit, so the root splits. The root keeps its page number, so the catalog never has to change where a tree starts:

1. Copy the root's cells into a new page 2, and turn page 1 into an internal node whose only child (`right_child`) is page 2.
2. Split page 2. It keeps `ceil(5/2) = 3` cells, and a new page 3 takes the rest. Page 2's `next_leaf` now points to page 3.
3. The largest key left on page 2, 3, goes up into the parent as the separator. Page 2 was the parent's `right_child`, so the parent gains the cell `[page 2, key 3]` and `right_child` becomes page 3.

```
             page 1 (root)  [ 3 ]
                          /       \
      page 2  [1 2 3]  ------>  page 3  [4 5]      (-----> is next_leaf)
```

**INSERT 6, 7, 8.** Page 3 fills up as `[4 5 6 7]`, and key 8 splits it the same way: page 3 keeps `[4 5 6]` and a new page 4 gets `[7 8]`. The parent gains `[page 3, key 6]`.

```
               page 1 (root)  [ 3 | 6 ]
              /             |          \
   page 2 [1 2 3] --> page 3 [4 5 6] --> page 4 [7 8]
```

When an internal node overflows, it splits by the same rule. With keys `k0 … kn`, the middle key `k[n/2]` moves up to the parent instead of staying in either half. The split then repeats up the remembered path, and a root split adds a level. With 341 children per internal node, 100,000 rows need only 3 levels.

**Delete** removes the cell and never merges nodes. Leaves may become empty, and parent keys stay as they were: an old upper bound is still a correct upper bound. Cursors skip empty leaves as they walk.

## How transactions and crash recovery work

**Changes happen in memory first.** The page cache never evicts a page. In a transaction, the first change to a page saves a copy of it, the before-image.

- **`ROLLBACK`** copies the before-images back and drops pages allocated in the transaction. The page count is rolled back for free, because it lives in page 0, which also has a before-image.
- **`COMMIT`** writes the transaction to the log: one BEGIN, one PAGE per changed page, then a COMMIT carrying the CRC. It then fsyncs the log, and reports success only after that fsync returns. Nothing is written to the `.db` file during a transaction.
- **A transaction that changed nothing**, such as every auto-committed `SELECT`, writes nothing and doesn't fsync.
- **A checkpoint** copies the committed pages from the cache into the `.db` file, fsyncs it, then truncates the log. It runs when the database closes, after recovery, and after a commit that leaves more than 1000 page records in the log.
- **Statements outside `BEGIN … COMMIT`** commit on their own. A statement that fails is rolled back, so it never leaves partial changes. An error inside a transaction rolls back the whole transaction.

**Recovery on open:**

1. Read page 0 of the `.db` file and check its magic, so a file that isn't a minidb database is rejected before its "log" is touched.
2. Replay the log. A transaction is applied only if its COMMIT record is complete and its CRC matches, with later transactions winning. Replay **stops at the first torn or damaged transaction**, because later transactions may build on it: a page split it made, a row it inserted.
3. Checkpoint, which also empties a log that held only a torn transaction.
4. Only now check that the file size is a whole number of pages. A crash during an earlier checkpoint can leave a half-written last page, but its full image is in the log, so step 3 rewrote it.

**If the power fails…**

| …at this point | What the next open finds |
|---|---|
| before `COMMIT` | Changes were only in memory. The last committed state. |
| while the log is being written | A torn transaction, or one whose CRC fails (the OS may write a COMMIT before the pages before it), so it's discarded. `COMMIT` hadn't returned, so nothing promised is lost. |
| after the log fsync | The transaction is in the log. Recovery replays it, even though `.db` never saw it. |
| during a checkpoint | `.db` may hold a mix of old and new pages, or a torn last page. The log is still complete, so recovery replays it. Writing the same full page twice gives the same result, so replaying again is harmless. |

## How queries are planned

The planner looks at the `WHERE` clause's top-level `AND` terms. Each of them must be true for a row to match, so any single one can narrow the search. In order of preference:

| Plan | Used for | Reads |
|---|---|---|
| `POINT LOOKUP users (id = 5)` | `pk = value` | one row |
| `INDEX LOOKUP idx_email (email = 'a@b.c')` | `col = value` on an indexed column | the rows the index lists for that value |
| `RANGE SCAN users (id >= 4 AND id <= 9)` | `pk < <= > >= value`, combined | one key range |
| `FULL SCAN users` | anything else, including any `OR` at the top level | every row |

A term under an `OR` is never used: in `id = 1 OR id = 2`, neither side has to be true, so narrowing on one would lose the other's rows. The full `WHERE` is re-checked on every row a plan reads, so a plan may read too much (a hash collision, a loose range) but never too little.

Type errors, out-of-range integers and non-boolean conditions are rejected before any row is read. `EXPLAIN` shows the plan without running the statement.

## Supported SQL

A summary. The complete syntax, rules, examples and error messages for every statement are in the [SQL reference](DOCUMENTATION.md#9-sql-statements) in DOCUMENTATION.md.

```
CREATE TABLE name (column INT | TEXT[(n)], ..., PRIMARY KEY (column))
CREATE INDEX name ON table (column)
DROP TABLE name

INSERT INTO table [(column, ...)] VALUES (value, ...)
SELECT * | column, ... FROM table [WHERE condition]
UPDATE table SET column = value, ... [WHERE condition]
DELETE FROM table [WHERE condition]

EXPLAIN SELECT ... | UPDATE ... | DELETE ...
BEGIN
COMMIT
ROLLBACK
```

**Values:**

- integers from −2147483648 to 2147483647;
- strings in single quotes, with `''` for a quote inside: `'it''s'`.

**Conditions:**

- comparisons `=`, `!=`, `<`, `<=`, `>`, `>=` between columns and values of the same type;
- combined with `NOT`, `AND` and `OR`, binding in that order, with parentheses to group;
- text compares byte by byte.

**Rules:**

- One statement per line in the REPL, with an optional trailing `;`.
- Keywords and names are case-insensitive. Names start with a letter or `_` and may contain digits.
- Every table needs exactly one `PRIMARY KEY`, and it must be an `INT` column. The primary key can't be changed with `UPDATE`.
- There are no `NULL`s, so `INSERT` must give a value for every column. `SET` values are literals.
- Rows come back in primary key order. Indexes cover one non-primary-key column, and a lookup uses them for `=` only.

**Limits:**

| | |
|---|---|
| columns per table | 16 |
| column name | 32 bytes |
| table or index name | 64 bytes |
| row size | 1354 bytes |
| `TEXT(n)` | `n` bytes (not characters), default 255 |

**Meta commands:**

| | |
|---|---|
| `.tables` | list the tables |
| `.schema [table]` | show the `CREATE TABLE` and `CREATE INDEX` statements |
| `.btree <table>` | print a table's B+ tree pages |
| `.constants` | print the storage layout sizes |
| `.help` | list everything |
| `.exit` | quit (the database is checkpointed and closed) |

## Benchmarks

These are for 100,000 rows of 112 bytes on a laptop (Intel Core Ultra 7, WSL2, ext4), with every statement parsed and executed. The full method, the medians of repeated runs and a side-by-side comparison with SQLite 3.45 are in **[BENCHMARKS.md](BENCHMARKS.md)**.

| Workload | Result |
|---|---|
| 100,000 INSERTs in one transaction | **336 ms** (298,000 rows/s) |
| INSERTs auto-committed, one fsync each | **1,085 rows/s**: the same 100,000 rows would take about 92 s, 275× slower |
| point lookup by primary key | **1.9 µs** |
| full scan of 100,000 rows | **12.3 ms** |
| email lookup without an index (full scan) | **12 ms** |
| email lookup with an index | **3.8 µs**, about 3,100× faster |

Against SQLite on the same SQL, minidb is within 1.5× on writes and about 5× slower on full scans, because it decodes every row into Go values before checking it. Lookups through a primary key or an index are in the same few-microsecond range for both.

## Build and run

You need **Go 1.27** or newer. Nothing else is required: minidb uses only the standard library.

**Linux and macOS:**

```bash
git clone https://github.com/maitreemistry/mini-db.git
cd mini-db
go build -o minidb ./cmd/minidb
./minidb test.db
```

**Windows (PowerShell):**

```powershell
git clone https://github.com/maitreemistry/mini-db.git
cd mini-db
go build -o minidb.exe ./cmd/minidb
.\minidb.exe test.db
```

`go run ./cmd/minidb test.db` also works on every platform. The database is the file you name (`test.db`), and while it is open there is also a write-ahead log next to it (`test.db-wal`). Type `.help` for the commands and `.exit` to quit. See [DOCUMENTATION.md](DOCUMENTATION.md) for a guided [quick start](DOCUMENTATION.md#3-quick-start) and the [REPL reference](DOCUMENTATION.md#5-the-repl).

On Windows with **Smart App Control** turned on, newly built unsigned programs are blocked, and that includes the binaries `go run` and `go test` build. The message is `An Application Control policy has blocked this file`. Build and run under WSL instead, or turn Smart App Control off.

## Tests

```
go test ./...                                                     # every test
go test -race ./...                                               # with the race detector (needs a C compiler)
go vet ./...                                                      # static checks
go test -run '^$' -fuzz FuzzParse -fuzztime 30s ./internal/sql    # fuzz the parser
go test -run '^$' -bench . -benchtime 3x -benchmem ./internal/exec    # benchmarks
go run ./bench/sqlitecompare                                      # compare with SQLite (needs sqlite3)
```

Each layer is tested through its own Go API, and every durability test closes the database and reopens it before checking. The tests include:

- **B+ tree invariants** (sorted keys, correct separators, linked leaves, equal depth) after thousands of random inserts and deletes, in deep trees built by shrinking node capacities to 3.
- **Planner against full scans**: 3,000 random `WHERE` clauses, including the int32 extremes, run with the planner and with a forced full scan, and both must return the same rows. Indexes are checked the same way, including with a hash function that makes every text collide.
- **Crash tests** that close the files without a checkpoint and then damage them:
  - the log cut at every byte offset, and a byte flipped at every offset;
  - recovery run twice, and a half-written page left at the end of the `.db` file;
  - a brand-new database whose only copy of page 0 is in the log.
- **Statement atomicity**: a test hook makes an `UPDATE` fail halfway through 1,000 rows, and nothing may change.
- **Parser fuzzing**: any input either fails with a positioned error, or parses into a tree that prints back to SQL and parses to the same tree.

## Project layout

```
cmd/minidb/          entry point: opens the database and starts the REPL
internal/repl/       read-eval-print loop, meta commands, table printing
internal/sql/        tokenizer and recursive-descent parser
internal/sql/ast/    syntax tree types
internal/exec/       executor, query planner, row encoding, index maintenance
internal/catalog/    table and index definitions, stored in their own B+ tree
internal/btree/      B+ tree: nodes, splits, cursors, key encoding
internal/storage/    pager, page cache, transactions, checkpoint and recovery
internal/txn/        write-ahead log: record format, append, replay
bench/sqlitecompare/ runs the same workloads on minidb and SQLite
```

## Limitations

minidb is a learning project, and these are deliberate:

- **Single process, single writer.** There's no locking, and two programs must not open the same file.
- **The whole database lives in memory** once read, because the page cache never evicts. That's what keeps transactions simple, and 100,000 rows is about 17 MB.
- **Fixed-size rows and no `NULL`.**
- **Pages are never reused.** Deleted rows and dropped tables leave unused space.
- **No joins, `ORDER BY`, `LIMIT` or aggregates.** Indexes serve `=` only, and there is no `DROP INDEX`.
- **The log file's directory isn't fsynced** when the log is first created, so on some filesystems a crash at that exact moment could lose the log's directory entry.
