# minidb

A small relational database, in the style of SQLite, written from scratch in Go.

## Why this project exists

Most developers use databases every day without knowing what happens below the SQL. This project is my way of finding out by building one. minidb uses **no external database, storage or parser libraries**: the page manager, B+ tree, SQL parser, query executor and write-ahead log are all hand-written, using only the Go standard library.

The goal is not to compete with real databases but to understand how they work:

- how rows are laid out in fixed-size pages on disk, and how a page cache sits on top of the file
- how a B+ tree stays balanced as it grows, including node splits and root splits
- how SQL text is turned into tokens, then an abstract syntax tree, then a plan that reads as few rows as possible
- how a write-ahead log makes transactions atomic and durable, so a crash never leaves a half-written database
- how secondary indexes speed up lookups, and how to prove that with benchmarks

Every on-disk format is specified before any code is written, and every layer is tested on its own through its Go API. Tests that check durability close the database and reopen it before checking.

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

Each layer talks only to the layer directly below it.

## Roadmap

The project is built in eight phases. Each phase starts only after every test in the previous one passes.

| Phase | What it adds | Status |
|---|---|---|
| 1 | REPL and an in-memory table | done |
| 2 | Pager: 4096-byte pages, a page cache, data saved to a file | done |
| 3 | B+ tree leaf nodes | planned |
| 4 | Node splitting and internal nodes | planned |
| 5 | SQL tokenizer and parser | planned |
| 6 | Catalog and executor (`CREATE TABLE`, `INSERT`, `SELECT`, `UPDATE`, `DELETE`) | planned |
| 7 | Transactions with a write-ahead log and crash recovery | planned |
| 8 | Secondary indexes, `EXPLAIN` and benchmarks | planned |

## Try it

You need Go 1.27 or newer. These commands work the same in bash and PowerShell:

```
go build ./...
go test ./...
go run ./cmd/minidb test.db
```

At this stage the REPL supports a single fixed table (`id`, `username`, `email`):

```
minidb> insert 1 alice alice@example.com
Inserted 1 row.
minidb> select
(1, alice, alice@example.com)
(1 row)
minidb> .exit
```

Rows are saved to `test.db` when you exit, and are still there the next time you open the same file. Type `.help` to list the commands.

## Project layout

```
cmd/minidb/          entry point
internal/repl/       read-eval-print loop and meta commands
internal/sql/        tokenizer and parser (phase 5)
internal/exec/       row encoding, planner and executor
internal/catalog/    table and index schemas (phase 6)
internal/btree/      B+ tree (phases 3-4)
internal/storage/    pager and page cache
internal/txn/        write-ahead log (phase 7)
```
