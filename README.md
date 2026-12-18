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
| 3 | B+ tree leaf nodes | done |
| 4 | Node splitting and internal nodes | done |
| 5 | SQL tokenizer and parser | done |
| 6 | Catalog and executor (`CREATE TABLE`, `INSERT`, `SELECT`, `UPDATE`, `DELETE`) | done |
| 7 | Transactions with a write-ahead log and crash recovery | done |
| 8 | Secondary indexes, `EXPLAIN` and benchmarks | planned |

## Try it

You need Go 1.27 or newer. These commands work the same in bash and PowerShell:

```
go build ./...
go test ./...
go run ./cmd/minidb test.db
```

The REPL takes one SQL statement per line. Tables can have up to 16 `INT` and `TEXT(n)` columns, with an `INT` primary key:

```
minidb> CREATE TABLE users (id INT, name TEXT(32), city TEXT(32), PRIMARY KEY (id))
Created table users.
minidb> INSERT INTO users VALUES (2, 'bob', 'Surat')
Inserted 1 row.
minidb> INSERT INTO users VALUES (1, 'alice', 'Pune')
Inserted 1 row.
minidb> INSERT INTO users VALUES (3, 'chitra', 'Pune')
Inserted 1 row.
minidb> SELECT name, city FROM users WHERE id >= 2
 name   | city
--------+-------
 bob    | Surat
 chitra | Pune
(2 rows)
minidb> BEGIN
Transaction started.
minidb> DELETE FROM users WHERE city = 'Pune'
Deleted 2 rows.
minidb> ROLLBACK
Rolled back.
minidb> SELECT * FROM users
 id | name   | city
----+--------+-------
  1 | alice  | Pune
  2 | bob    | Surat
  3 | chitra | Pune
(3 rows)
minidb> .exit
```

`UPDATE ... SET ... WHERE` and `DROP TABLE` work too. Each table is a B+ tree keyed by its primary key, so rows come back in key order. The planner reads as few rows as it can: `WHERE id = 2` looks up one key, `WHERE id >= 2` scans only a range of keys, and any other condition scans the whole table.

Each statement commits on its own, unless it runs inside `BEGIN` ... `COMMIT`; `ROLLBACK` undoes the whole transaction. A statement that fails leaves no partial changes. A commit is durable once it returns: it is first written to a write-ahead log (`test.db-wal`) and fsynced, and copied into `test.db` later. If the program crashes or the power goes out, the next open replays every committed transaction from the log and discards anything incomplete or damaged.

Meta commands: `.tables` lists the tables, `.schema` shows their `CREATE TABLE` statements, `.btree <table>` prints a table's tree pages, `.constants` prints the storage layout sizes, and `.help` lists everything.

## Project layout

```
cmd/minidb/          entry point
internal/repl/       read-eval-print loop and meta commands
internal/sql/        SQL tokenizer and recursive-descent parser
internal/sql/ast/    syntax tree types
internal/exec/       row encoding, query planner and executor
internal/catalog/    table schemas, stored in their own B+ tree
internal/btree/      B+ tree: nodes, splits, cursor
internal/storage/    pager, page cache, transactions and crash recovery
internal/txn/        write-ahead log: record format, append, replay
```
