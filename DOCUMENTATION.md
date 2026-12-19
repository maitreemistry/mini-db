# minidb Documentation

minidb is a small relational database in the style of SQLite. It is written from scratch in Go on the standard library alone. This document is the complete reference: installing and running it, the REPL, the SQL language it accepts, transactions, query planning, indexes, limits, every error message, the on-disk file formats and the internal Go API.

Every example output in this document was produced by the current build.

---

## Contents

1. [Overview](#1-overview)
2. [Installation](#2-installation)
3. [Quick start](#3-quick-start)
4. [Running minidb](#4-running-minidb)
5. [The REPL](#5-the-repl)
6. [Meta commands](#6-meta-commands)
7. [SQL: lexical structure](#7-sql-lexical-structure)
8. [SQL: data types](#8-sql-data-types)
9. [SQL: statements](#9-sql-statements)
10. [SQL: expressions and WHERE](#10-sql-expressions-and-where)
11. [SQL: grammar](#11-sql-grammar)
12. [Transactions](#12-transactions)
13. [Query planning and EXPLAIN](#13-query-planning-and-explain)
14. [Indexes](#14-indexes)
15. [Limits](#15-limits)
16. [Error reference](#16-error-reference)
17. [Files on disk, durability and backups](#17-files-on-disk-durability-and-backups)
18. [Storage format reference](#18-storage-format-reference)
19. [Architecture](#19-architecture)
20. [Go API](#20-go-api)
21. [Testing and benchmarks](#21-testing-and-benchmarks)
22. [Platform notes](#22-platform-notes)
23. [Limitations](#23-limitations)
24. [FAQ](#24-faq)
25. [Glossary](#25-glossary)

---

## 1. Overview

minidb stores every table in a B+ tree made of 4096-byte pages, all in one database file. SQL goes through a hand-written tokenizer and recursive-descent parser. A query planner then decides how few rows it can read. A write-ahead log (WAL) makes each transaction atomic and durable, so a crash at any moment leaves the database in a committed state.

**Features**

| Area | What minidb supports |
|---|---|
| SQL | `CREATE TABLE`, `DROP TABLE`, `CREATE INDEX`, `INSERT`, `SELECT`, `UPDATE`, `DELETE`, `EXPLAIN`, `BEGIN`, `COMMIT`, `ROLLBACK` |
| Types | `INT` (32-bit signed) and `TEXT(n)` (up to n bytes) |
| Conditions | `=`, `!=`, `<`, `<=`, `>`, `>=`, `AND`, `OR`, `NOT`, parentheses |
| Keys | one `INT` primary key per table; secondary indexes on any other column |
| Planner | point lookup, index lookup, primary-key range scan, full scan |
| Transactions | auto-commit per statement, or explicit `BEGIN … COMMIT` / `ROLLBACK` |
| Durability | write-ahead log with CRC32 checksums and fsync before a commit is reported |
| Recovery | automatic on open; replays only complete, undamaged transactions |
| Tooling | REPL with meta commands (`.tables`, `.schema`, `.btree`, `.constants`) |

**Not supported:** `NULL`, `DEFAULT`, joins, `ORDER BY`, `LIMIT`, `GROUP BY` and aggregates, `ALTER TABLE`, `DROP INDEX`, expressions in `SET` or `VALUES` (such as `count + 1`), SQL comments, and concurrent access from several processes. See [Limitations](#23-limitations).

---

## 2. Installation

### Requirements

- **Go 1.27 or newer.** `go.mod` declares `go 1.27.4`.
- Nothing else. minidb has no third-party dependencies.
- Optional: a C compiler, for `go test -race`, and the `sqlite3` command-line tool, for the SQLite comparison benchmark.

### Build

**Linux and macOS:**

```bash
git clone https://github.com/maitreemistry/mini-db.git
cd mini-db
go build -o minidb ./cmd/minidb
```

**Windows (PowerShell):**

```powershell
git clone https://github.com/maitreemistry/mini-db.git
cd mini-db
go build -o minidb.exe ./cmd/minidb
```

You can also skip the build step and run `go run ./cmd/minidb <file>` on any platform.

The module name is `minidb`, and the build produces one executable (`minidb`, or `minidb.exe` on Windows). Both names are git-ignored.

### Verify the build

```bash
go vet ./...
go test ./...
```

Every package should report `ok`.

---

## 3. Quick start

Start the REPL on a new database file:

```bash
./minidb shop.db
```

Then type one statement per line:

```
minidb - a relational database from scratch
minidb> CREATE TABLE users (id INT, username TEXT(32), email TEXT(255), PRIMARY KEY (id))
Created table users.
minidb> INSERT INTO users VALUES (1, 'alice', 'alice@example.com')
Inserted 1 row.
minidb> INSERT INTO users (email, id, username) VALUES ('bob@example.com', 2, 'bob')
Inserted 1 row.
minidb> INSERT INTO users VALUES (-7, 'O''Brien', 'ob@example.com');
Inserted 1 row.
minidb> SELECT * FROM users
 id | username | email
----+----------+-------------------
 -7 | O'Brien  | ob@example.com
  1 | alice    | alice@example.com
  2 | bob      | bob@example.com
(3 rows)
minidb> SELECT username, id FROM users WHERE id >= 1 AND NOT username = 'bob'
 username | id
----------+----
 alice    |  1
(1 row)
minidb> UPDATE users SET email = 'new@example.com' WHERE id = 1
Updated 1 row.
minidb> DELETE FROM users WHERE id = 2
Deleted 1 row.
minidb> CREATE INDEX idx_email ON users (email)
Created index idx_email on users (2 rows).
minidb> EXPLAIN SELECT * FROM users WHERE email = 'new@example.com'
INDEX LOOKUP idx_email (email = 'new@example.com')
minidb> .exit
```

Everything you ran is now saved in `shop.db`. Run `./minidb shop.db` again and the data is still there.

---

## 4. Running minidb

### Command line

```
minidb <database file>
```

| Argument | Meaning |
|---|---|
| `<database file>` | Path to the database. If the file doesn't exist, minidb creates it. An empty (0-byte) file is set up as a new database. |

There are no flags. Any arguments after the first are ignored.

### What happens at start-up

1. minidb prints the banner `minidb - a relational database from scratch`. The banner comes first, even before a usage error.
2. With no argument, it prints `usage: minidb <database file>` to standard error and exits with status 1.
3. It opens the database. If a write-ahead log from an earlier run exists (for example after a crash), it runs [recovery](#recovery-on-open) first. A file that isn't a minidb database is rejected (see [start-up errors](#start-up-errors)).
4. The REPL starts and prints the prompt `minidb> `.

### What happens at exit

The session ends when you type `.exit` or when the input ends (Ctrl-D on Linux and macOS, Ctrl-Z then Enter on Windows, or the end of a piped file). Then:

1. If a transaction is still open, it is rolled back and a warning is printed (see [Transactions](#unfinished-transactions-at-exit)).
2. The database is closed. All committed data is copied from the WAL into the database file (a checkpoint), the file is fsynced, and the WAL is emptied.
3. If closing fails, minidb prints `error: <message>` to standard error and exits with status 1.

### Exit status

| Status | When |
|---|---|
| 0 | Normal exit, even if some statements failed during the session |
| 1 | No database file given, the database couldn't be opened, reading input failed, or closing (saving) failed |

### Running a script

The REPL reads standard input, so you can feed it a file of statements, one per line:

```bash
./minidb shop.db < setup.sql
```

```powershell
Get-Content setup.sql | .\minidb.exe shop.db
```

Keep in mind:

- The output still contains a `minidb> ` prompt before each result.
- A failing statement prints `Error: …` and the script carries on with the next line.
- The exit status is 0 even if some statements failed. To detect failures, search the output for lines starting with `Error:`.
- If the script ends inside a `BEGIN` without a `COMMIT`, that transaction is rolled back.

---

## 5. The REPL

### Input rules

| Rule | Detail |
|---|---|
| One statement per line | Each line holds exactly one statement. A statement can't span lines, and a line can't hold two statements. |
| Trailing semicolon | Optional. `SELECT * FROM t` and `SELECT * FROM t;` are the same. Only one is allowed: `;;` is an error. |
| Whitespace | Leading and trailing spaces are ignored. Inside a statement, spaces and tabs are interchangeable and can be repeated. |
| Blank lines | Ignored: the prompt is printed again. |
| Line endings | Both `\n` and Windows `\r\n` work. |
| Line length | At most **1 MiB** (1,048,576 bytes). A longer line ends the session with an error from the input reader. |
| Comments | Not supported. `--` is read as two minus signs and gives a syntax error. |
| Meta commands | Lines starting with `.` are [meta commands](#6-meta-commands), not SQL. |

### Output

minidb prints exactly one of these after each statement:

**A result table**, for `SELECT`:

```
 id | username | email
----+----------+-------------------
 -7 | O'Brien  | ob@example.com
  1 | alice    | alice@example.com
(2 rows)
```

- Columns appear in the order of the `SELECT` list, or in table order for `*`.
- Rows always come back in **primary-key order** (ascending, signed). There is no `ORDER BY`.
- `INT` values are right-aligned and `TEXT` values left-aligned. Each header is aligned like its column's first row, and left-aligned when there are no rows.
- Text is printed as stored, without quotes.
- The last line is `(1 row)` or `(N rows)`. With no matching rows you get the header, the rule line and `(0 rows)`.
- Column widths count characters, not bytes, so accented letters line up. Wide characters (for example 日本語) and tabs inside values don't line up.

**A message**, for every other statement:

| Statement | Message |
|---|---|
| `CREATE TABLE t …` | `Created table t.` |
| `DROP TABLE t` | `Dropped table t.` |
| `CREATE INDEX i ON t (c)` | `Created index i on t (N rows).` |
| `INSERT …` | `Inserted 1 row.` |
| `UPDATE …` | `Updated 1 row.` / `Updated N rows.` |
| `DELETE …` | `Deleted 1 row.` / `Deleted N rows.` |
| `EXPLAIN …` | the plan, for example `POINT LOOKUP users (id = 1)` |
| `BEGIN` | `Transaction started.` |
| `COMMIT` | `Committed.` |
| `ROLLBACK` | `Rolled back.` |

**An error**, printed as `Error: <message>`, after which the REPL keeps going. See the [error reference](#16-error-reference).

### Case sensitivity

| Item | Case-sensitive? |
|---|---|
| Keywords (`SELECT`, `select`, `Select`) | No |
| Table, column and index names | No. They are folded to lower case, so `Users`, `USERS` and `users` are the same table and are always displayed in lower case. |
| Text values (`'Bob'` vs `'bob'`) | **Yes**: they are compared byte by byte |
| Meta command names (`.tables`) | **Yes**: `.TABLES` is unrecognized |
| Table names given to `.schema` and `.btree` | No |

---

## 6. Meta commands

A meta command is a line that starts with a dot. The command name is case-sensitive, and its arguments are separated by spaces. A meta command given the wrong number of arguments prints `Error: usage: <correct form>`. An unknown command prints `Error: unrecognized meta command ".name"`.

### `.help`

Prints a short summary of the SQL statements and meta commands.

```
minidb> .help
Enter one SQL statement per line, for example:
  CREATE TABLE users (id INT, name TEXT(32), PRIMARY KEY (id))
  INSERT INTO users VALUES (1, 'alice')
  SELECT * FROM users WHERE id > 0
  UPDATE users SET name = 'bob' WHERE id = 1
  DELETE FROM users WHERE id = 1
  DROP TABLE users
  CREATE INDEX idx_name ON users (name)
  EXPLAIN SELECT * FROM users WHERE name = 'bob'
Each statement commits on its own, unless inside BEGIN ... COMMIT
(or ROLLBACK to undo the whole transaction).
Meta commands:
  .tables              list the tables
  .schema [table]      show the CREATE TABLE and CREATE INDEX statements
  .btree <table>       print a table's B+ tree
  .constants           print storage layout constants
  .help                show this help
  .exit                quit
```

### `.exit`

Ends the session. If a transaction is open, it is rolled back with a warning first. `.exit` takes no arguments: `.exit now` prints `Error: usage: .exit` and the session continues.

### `.tables`

Lists every table name, one per line, sorted. It prints nothing when there are no tables. Indexes are not listed.

```
minidb> .tables
users
```

### `.schema [table]`

Prints the `CREATE TABLE` statement for a table, followed by a `CREATE INDEX` statement for each of its indexes. Each statement ends with a semicolon, so the output can be pasted back in, one statement per line. With no argument, it prints this for every table in name order.

```
minidb> .schema users
CREATE TABLE users (id INT, username TEXT(32), email TEXT(255), PRIMARY KEY (id));
CREATE INDEX idx_email ON users (email);
```

The schema is shown in normalized form:
- names in lower case;
- every `TEXT` column with its size written out (a column declared as plain `TEXT` shows as `TEXT(255)`);
- the primary key as a separate `PRIMARY KEY (…)` clause at the end.

An unknown table prints `Error: no such table: <name>`.

### `.btree <table>`

Prints the B+ tree that stores a table's rows, with keys shown as primary-key values. This is meant for learning and debugging.

A small table fits in a single leaf:

```
minidb> .btree users
leaf page 2 (2 cells)
  - -7
  - 1
```

A larger table has internal pages. Each internal page lists its children in order, with the separator key printed between them:

```
minidb> .btree t
internal page 2 (7 keys)
  leaf page 3 (86 cells)
    - 1
    - 2
    ...
  key 86
  leaf page 4 (86 cells)
    - 87
    ...
```

`key 86` means every key in the child above it is ≤ 86, and every key in the child below it is > 86. The output lists every key, so it gets long for big tables.

### `.constants`

Prints the storage layout constants:

```
minidb> .constants
page size:          4096
leaf header size:   10
internal cell size: 12
max internal keys:  340
max row size:       1354
max columns:        16
catalog row size:   704
```

---

## 7. SQL: lexical structure

### Keywords

These 25 words are **reserved**. They can't be used as table, column or index names, in any case:

```
AND      BEGIN    COMMIT   CREATE   DELETE   DROP     EXPLAIN  FROM
INDEX    INSERT   INT      INTO     KEY      NOT      ON       OR
PRIMARY  ROLLBACK SELECT   SET      TABLE    TEXT     UPDATE   VALUES
WHERE
```

Using one as a name is a syntax error, for example `expected an expression (a column, a value or "("), found keyword SELECT`.

### Identifiers (names)

- Start with an ASCII letter (`a`–`z`, `A`–`Z`) or an underscore `_`.
- Continue with ASCII letters, digits (`0`–`9`) or underscores.
- Are folded to lower case.
- Can't be quoted: there is no `"name"` or `` `name` `` syntax, so names can't contain spaces or other characters.
- Length limits: 64 bytes for table and index names, 32 bytes for column names (see [Limits](#15-limits)).

Examples: `users`, `order_items`, `_tmp2`, `UserName` (stored as `username`).

### Integer literals

- A sequence of decimal digits: `0`, `42`, `2147483647`.
- A negative number is a minus sign followed by digits: `-7`. Whitespace may separate them (`- 7`).
- No other bases (`0x1F`), decimal points (`1.5`) or exponents (`1e3`).
- The parser accepts any value that fits in 64 bits. Every column and comparison is 32-bit, so the executor then rejects anything outside **−2,147,483,648 … 2,147,483,647** with `integer out of range: <n>`.
- A number with letters straight after it, such as `12abc`, is rejected with `expected a number, found "12abc"`.

### String literals

- Enclosed in single quotes: `'alice'`.
- A single quote inside a string is written twice: `'O''Brien'` is the value `O'Brien`.
- Any other character is taken as is, including UTF-8 text. There are no backslash escapes: `'a\n'` is three characters.
- An empty string `''` is a valid value.
- Double quotes are not string delimiters (and not allowed at all).
- A string that never ends gives `expected a closing ' for the string starting here, found end of input`, with the position pointing at the opening quote.

### Operators and punctuation

| Token | Meaning |
|---|---|
| `=` `!=` `<` `<=` `>` `>=` | Comparisons |
| `(` `)` | Grouping, column lists, value lists |
| `,` | List separator |
| `*` | All columns, in `SELECT *` |
| `-` | Negative sign before an integer |
| `;` | Optional statement terminator |

`<>` is **not** supported: use `!=`. A lone `!` gives `expected "!=", found "!"`. Any other character (such as `@`, `+` or `"`) gives `expected a keyword, name, number, string or symbol, found character '@'`.

### Error positions

Every syntax error gives the position where it was found, as `line L, column C`, counting from 1. Columns count characters, not bytes. In the REPL the line is always 1.

```
minidb> SELECT * FORM users
Error: line 1, column 10: expected FROM, found identifier "form"
```

---

## 8. SQL: data types

minidb has two column types. Values can't be missing: there is no `NULL`, and every row has a value in every column.

### `INT`

- A 32-bit signed integer: −2,147,483,648 to 2,147,483,647.
- Stored in 4 bytes.
- Compared numerically.

### `TEXT(n)` and `TEXT`

- A string of **at most n bytes**. n counts bytes, not characters: `'é'` is 2 bytes in UTF-8, and `'日本'` is 6.
- Plain `TEXT` means `TEXT(255)`.
- n must be at least 1, and the whole row must fit in 1354 bytes (see [Limits](#15-limits)).
- Stored in 4 + n bytes, whatever the value's actual length, because rows have a fixed size. A short value in a `TEXT(255)` column still takes 259 bytes.
- Inserting a longer value fails with `column <c>: text is <len> bytes, max <n>: text too long`. Values are never truncated silently.
- Compared **byte by byte**, so comparison is case-sensitive and follows UTF-8 byte order: `'B' < 'a'`, and `'apple' < 'banana'`.

### Type rules

- A value must match its column's type: `INSERT INTO users VALUES ('3', …)` into an `INT` column fails with `type mismatch: column id is INT, got '3'`. There is no implicit conversion.
- Both sides of a comparison must have the same type: `WHERE id = 'a'` fails with `type mismatch: id = 'a' compares INT with TEXT`.

---

## 9. SQL: statements

Notation in the syntax blocks: `[ … ]` is optional, `{ … }` can repeat, `|` separates choices.

Every statement is checked completely before it reads or changes any row. That includes table and column names, integer ranges, types, the boolean `WHERE`, the primary-key rule and text lengths. So a statement either fails before touching the data or runs to the end. Even then, if it fails part-way (for example on an I/O error), its changes are rolled back (see [Transactions](#12-transactions)).

### 9.1 `CREATE TABLE`

```
CREATE TABLE name ( element { , element } )

element = column_name INT
        | column_name TEXT [ ( n ) ]
        | PRIMARY KEY ( column_name )
```

Creates a table and an empty B+ tree for its rows.

**Rules**

- **A primary key is required.** Give exactly one `PRIMARY KEY (column)` clause, naming one `INT` column. It can appear anywhere in the list, before or after the columns.
- The primary key's values must be unique. They are the row's key in the tree.
- There must be 1 to 16 columns, with distinct names.
- The total row size must be at most 1354 bytes (`INT` = 4 bytes, `TEXT(n)` = 4 + n bytes).
- Table names share one namespace with index names.
- There is no `IF NOT EXISTS`, column constraint (`NOT NULL`, `UNIQUE`, `DEFAULT`) or inline `id INT PRIMARY KEY` form.

**Examples**

```sql
CREATE TABLE users (id INT, username TEXT(32), email TEXT(255), PRIMARY KEY (id))
CREATE TABLE notes (PRIMARY KEY (id), id INT, body TEXT)          -- body is TEXT(255)
CREATE TABLE points (x INT, y INT, label TEXT(16), PRIMARY KEY (x))
```

(The `--` comments above are for this document only. minidb doesn't accept comments.)

**Result:** `Created table users.`

**Errors**

| Situation | Message |
|---|---|
| No `PRIMARY KEY` clause | `table t needs a PRIMARY KEY: invalid table definition` |
| Two `PRIMARY KEY` clauses | `line 1, column C: expected only one PRIMARY KEY clause, found a second PRIMARY KEY` |
| Primary key names a missing column | `PRIMARY KEY column zzz is not a column of t: invalid table definition` |
| Primary key is `TEXT` | `PRIMARY KEY column a must be INT: invalid table definition` |
| Name already used by a table or index | `table already exists: users` |
| Duplicate column | `duplicate column name a: invalid table definition` |
| `TEXT(0)` | `column b: TEXT size must be at least 1, got 0: invalid table definition` |
| `TEXT(n)` bigger than a row | `column b: TEXT(2000) is larger than the max row size 1354: invalid table definition` |
| Columns add up to more than 1354 bytes | `row size R bytes exceeds the max 1354: invalid table definition` |
| More than 16 columns | `table t has N columns, max 16: invalid table definition` |
| Name too long | `table name is N bytes, max 64: invalid table definition` / `column name c is N bytes, max 32: invalid table definition` |
| Unknown type (e.g. `VARCHAR`) | `line 1, column C: expected a column type (INT or TEXT), found identifier "varchar"` |
| `CREATE` followed by something else | `line 1, column 8: expected TABLE or INDEX, found identifier "view"` |

### 9.2 `DROP TABLE`

```
DROP TABLE name
```

Deletes a table, its rows and **all of its indexes**.

- There is no `IF EXISTS`.
- The pages the table used are not reused and the file doesn't shrink (see [Limitations](#23-limitations)).
- Inside a transaction, `DROP TABLE` can be rolled back like any other change.

**Result:** `Dropped table users.`
**Error:** `no such table: users`

### 9.3 `CREATE INDEX`

```
CREATE INDEX index_name ON table_name ( column_name )
```

Creates a secondary index on one column and fills it from the rows already in the table. After that, every `INSERT`, `UPDATE` and `DELETE` keeps it up to date. See [Indexes](#14-indexes) for when the planner uses it.

**Rules**

- An index covers exactly one column, and that column can't be the primary key.
- Index names share one namespace with table names.
- One column can have several indexes. The planner uses the first one by name.
- There is no `UNIQUE`, multi-column index, `IF NOT EXISTS` or `DROP INDEX`. An index is removed only when its table is dropped.

**Result:** `Created index idx_email on users (2 rows).` The count is the number of rows indexed.

**Errors**

| Situation | Message |
|---|---|
| Index name already used | `index already exists: idx_email` |
| Name is a table's name | `index already exists: users is the name of a table` |
| No such table | `no such table: t` |
| No such column | `no column zzz in table users: invalid index definition` |
| Column is the primary key | `id is the primary key of users, which needs no index: invalid index definition` |
| Name too long | `index name is N bytes, max 64: invalid index definition` |

### 9.4 `INSERT`

```
INSERT INTO table_name [ ( column { , column } ) ] VALUES ( literal { , literal } )
```

Adds **one** row. To add many rows, run one `INSERT` per row. Wrap them in `BEGIN … COMMIT` for speed (see [Performance](#performance-of-auto-commit-vs-explicit-transactions)).

- **Without a column list,** values are matched to columns in table order, and you must give a value for every column.
- **With a column list,** the columns can be in any order, but every column must still be listed exactly once, because there are no `NULL`s or defaults.
- Values must be literals: integers, negative integers or strings. Expressions and column references aren't allowed.

**Examples**

```sql
INSERT INTO users VALUES (1, 'alice', 'alice@example.com')
INSERT INTO users (email, id, username) VALUES ('bob@example.com', 2, 'bob')
INSERT INTO users VALUES (-7, 'O''Brien', 'ob@example.com')
```

**Result:** `Inserted 1 row.`

**Errors**

| Situation | Message |
|---|---|
| Duplicate primary key | `primary key 1 in users: duplicate key` |
| Wrong number of values | `INSERT into users: 3 columns but 2 values` |
| Column list misses a column | `INSERT into users must give every column; missing email` |
| Column listed twice | `column id listed twice` |
| Unknown column | `no such column: zzz in table users` |
| Wrong type | `type mismatch: column id is INT, got '3'` |
| Integer outside 32 bits | `integer out of range: 3000000000` |
| Integer outside 64 bits | `line 1, column C: expected an integer that fits in 64 bits, found integer 99999999999999999999` |
| Text too long | `column username: text is 50 bytes, max 32: text too long` |
| Unknown table | `no such table: t` |

### 9.5 `SELECT`

```
SELECT * | column { , column } FROM table_name [ WHERE condition ]
```

Returns the rows of one table that satisfy the condition (all rows without `WHERE`).

- `*` selects every column in table order. A column list selects those columns in the order you give. A column may be listed more than once.
- Rows come back in primary-key order.
- Only one table can be queried at a time. There are no joins, aliases, `DISTINCT`, `ORDER BY`, `LIMIT`, aggregates or computed columns.
- See [Expressions and WHERE](#10-sql-expressions-and-where) for conditions and [Query planning](#13-query-planning-and-explain) for how rows are found.

**Examples**

```sql
SELECT * FROM users
SELECT username, email FROM users WHERE id = 1
SELECT id FROM users WHERE id >= 10 AND id < 20
SELECT * FROM users WHERE username = 'alice' OR username = 'bob'
SELECT * FROM users WHERE NOT (id = 1)
```

**Errors:** `no such table: …`, `no such column: … in table …`, plus the WHERE errors listed in [section 10](#10-sql-expressions-and-where).

### 9.6 `UPDATE`

```
UPDATE table_name SET column = literal { , column = literal } [ WHERE condition ]
```

Changes the listed columns of every row that matches (every row without `WHERE`).

- Each value must be a literal of the column's type. `SET count = count + 1` isn't possible.
- **The primary key can't be changed.** To "rename" a key, `DELETE` the row and `INSERT` it again.
- A column can appear only once in `SET`.
- Indexes on changed columns are updated automatically.
- Internally, the matching keys are collected first and changed afterwards, so an update never disturbs its own scan.

**Examples**

```sql
UPDATE users SET email = 'new@example.com' WHERE id = 1
UPDATE users SET username = 'anon', email = 'none'      -- every row
```

**Result:** `Updated 1 row.` / `Updated N rows.` (`Updated 0 rows.` when nothing matched)

**Errors**

| Situation | Message |
|---|---|
| Setting the primary key | `cannot update primary key: id` |
| Column set twice | `column username set twice` |
| Unknown column, wrong type, text too long, integer out of range | as for `INSERT` |

### 9.7 `DELETE`

```
DELETE FROM table_name [ WHERE condition ]
```

Removes every row that matches. **Without `WHERE`, it removes every row.** The table itself remains, and its index entries are removed too.

**Examples**

```sql
DELETE FROM users WHERE id = 2
DELETE FROM users WHERE id < 0
DELETE FROM users
```

**Result:** `Deleted 1 row.` / `Deleted N rows.`

### 9.8 `EXPLAIN`

```
EXPLAIN SELECT …
EXPLAIN UPDATE …
EXPLAIN DELETE …
```

Shows how the statement would read the table, **without running it**: no row is read or changed. The statement is still fully checked, so errors such as an unknown column are reported. Only `SELECT`, `UPDATE` and `DELETE` can be explained. Anything else gives `expected SELECT, UPDATE or DELETE after EXPLAIN`.

```
minidb> EXPLAIN SELECT * FROM users WHERE id = 1
POINT LOOKUP users (id = 1)
minidb> EXPLAIN SELECT * FROM users WHERE id > 3 AND id < 10
RANGE SCAN users (id >= 4 AND id <= 9)
minidb> EXPLAIN SELECT * FROM users WHERE email = 'new@example.com'
INDEX LOOKUP idx_email (email = 'new@example.com')
minidb> EXPLAIN UPDATE users SET username = 'x' WHERE id = 1 OR id = 2
FULL SCAN users
minidb> EXPLAIN DELETE FROM users WHERE id < -2147483648
RANGE SCAN users (no rows can match)
```

Section [13](#13-query-planning-and-explain) explains every plan.

### 9.9 `BEGIN`, `COMMIT`, `ROLLBACK`

```
BEGIN
COMMIT
ROLLBACK
```

Start, save or undo an explicit transaction. There is no `BEGIN TRANSACTION`, `END`, `SAVEPOINT` or isolation level syntax. See [Transactions](#12-transactions).

| Statement | Result | Error |
|---|---|---|
| `BEGIN` | `Transaction started.` | `transaction already open` (no nesting) |
| `COMMIT` | `Committed.` | `no open transaction` |
| `ROLLBACK` | `Rolled back.` | `no open transaction` |

These errors don't change anything: the open transaction, if any, stays open.

---

## 10. SQL: expressions and WHERE

### What a condition can contain

| Element | Examples |
|---|---|
| Column reference | `id`, `email` |
| Literal | `5`, `-5`, `'alice'` |
| Comparison | `id = 5`, `5 < id`, `username != 'bob'`, `a = b`, `1 = 1` |
| `NOT` | `NOT id = 5` |
| `AND`, `OR` | `id > 1 AND id < 9`, `id = 1 OR id = 2` |
| Parentheses | `(id = 1 OR id = 2) AND username = 'x'` |

A literal can be on either side of a comparison. You can also compare two columns (`WHERE x = y`) or two literals (`WHERE 1 = 1`, which matches every row).

### Precedence

From lowest (groups last) to highest (groups first):

| Level | Operator | Associativity |
|---|---|---|
| 1 | `OR` | left: `a OR b OR c` = `(a OR b) OR c` |
| 2 | `AND` | left |
| 3 | `NOT` | prefix, can repeat: `NOT NOT a` |
| 4 | `=` `!=` `<` `<=` `>` `>=` | **not chainable**: at most one per comparison |
| 5 | column, literal, `( … )` | — |

So:
- `a = 1 OR b = 2 AND c = 3` means `a = 1 OR (b = 2 AND c = 3)`.
- `NOT a = 1 AND b = 2` means `(NOT (a = 1)) AND (b = 2)`.
- `a = 1 = 2` is an error: `expected AND, OR or the end of the condition (comparisons can't be chained), found "="`.

Parentheses and `NOT` may nest at most **1000 levels** deep. Deeper input gives `expected at most 1000 levels of nesting, found deeper nesting`.

### Type checking

The whole condition is type-checked before any row is read:

| Rule | Bad example | Error |
|---|---|---|
| `WHERE` must be a condition | `WHERE id` | `not a boolean condition: WHERE id is INT` |
| `AND` / `OR` need conditions on both sides | `WHERE id = 1 AND 2` | `not a boolean condition: AND needs conditions on both sides, 2 is INT` |
| `NOT` needs a condition | `WHERE NOT id` | `not a boolean condition: NOT needs a condition, id is INT` |
| Comparison sides must have the same type | `WHERE id = 'a'` | `type mismatch: id = 'a' compares INT with TEXT` |
| Columns must exist | `WHERE zzz = 1` | `no such column: zzz in table users` |
| Integers must fit in 32 bits | `WHERE id = 3000000000` | `integer out of range: 3000000000` |

### Evaluation

- `INT` values compare numerically. `TEXT` values compare byte by byte (case-sensitive).
- There is no `NULL`, so every comparison is simply true or false. There is no three-valued logic.
- There's no `LIKE`, `IN`, `BETWEEN`, `IS`, arithmetic or functions. Write `id >= 1 AND id <= 9` instead of `BETWEEN`, and `id = 1 OR id = 2` instead of `IN`.

---

## 11. SQL: grammar

The complete grammar, in EBNF (keywords in upper case, `[x]` optional, `{x}` repeated):

```
statement   = [ EXPLAIN ] ( select | update | delete )
            | create_table | create_index | insert | drop
            | BEGIN | COMMIT | ROLLBACK ;
input       = statement [ ";" ] ;

create_table = CREATE TABLE name "(" element { "," element } ")" ;
element      = PRIMARY KEY "(" name ")"
             | name ( INT | TEXT [ "(" integer ")" ] ) ;
create_index = CREATE INDEX name ON name "(" name ")" ;
drop         = DROP TABLE name ;
insert       = INSERT INTO name [ "(" name { "," name } ")" ]
               VALUES "(" literal { "," literal } ")" ;
select       = SELECT ( "*" | name { "," name } ) FROM name [ WHERE expr ] ;
update       = UPDATE name SET name "=" literal { "," name "=" literal } [ WHERE expr ] ;
delete       = DELETE FROM name [ WHERE expr ] ;

expr         = and { OR and } ;
and          = not { AND not } ;
not          = NOT not | comparison ;
comparison   = primary [ ( "=" | "!=" | "<" | "<=" | ">" | ">=" ) primary ] ;
primary      = name | literal | "(" expr ")" ;
literal      = integer | "-" integer | string ;

name         = ( letter | "_" ) { letter | digit | "_" } ;   (not a keyword)
integer      = digit { digit } ;
string       = "'" { any character except "'" | "''" } "'" ;
```

(Only `SELECT`, `UPDATE` and `DELETE` may follow `EXPLAIN`.)

---

## 12. Transactions

### Auto-commit

A statement typed outside `BEGIN … COMMIT` runs as its own transaction:

- If it succeeds, it is committed and durable (fsynced to the WAL) before its result is printed.
- If it fails at any point, everything it changed is rolled back. A statement never half-happens. For example, an `UPDATE` of 1,000 rows that fails at row 500 changes nothing.
- A `SELECT`, or any statement that changes nothing, writes nothing to disk and costs no fsync.

### Explicit transactions

```
minidb> BEGIN
Transaction started.
minidb> INSERT INTO users VALUES (10, 'ten', 't@x')
Inserted 1 row.
minidb> ROLLBACK
Rolled back.
```

- `BEGIN` starts a transaction. Everything until `COMMIT` or `ROLLBACK` belongs to it.
- `COMMIT` makes all of it durable at once.
- `ROLLBACK` undoes all of it.
- Changes are visible to later statements in the same session right away. With a single process and a single connection, there is no one else to hide them from.
- **Schema changes are transactional too.** `CREATE TABLE`, `CREATE INDEX` and `DROP TABLE` inside a transaction are undone by `ROLLBACK`.
- Transactions don't nest. A second `BEGIN` gives `transaction already open` and changes nothing.

### An error inside a transaction rolls it back

If any statement inside an explicit transaction fails, **the whole transaction is rolled back** and the error says so:

```
minidb> BEGIN
Transaction started.
minidb> INSERT INTO users VALUES (11, 'eleven', 'e@x')
Inserted 1 row.
minidb> SELECT nope FROM users
Error: no such column: nope in table users (transaction rolled back)
minidb> SELECT id FROM users
 id
----
 -7
  1
(2 rows)
```

This applies to every failing statement, even a read-only one like a mistyped `SELECT` or `EXPLAIN`. Afterwards no transaction is open, and later statements are auto-committed again.

### Unfinished transactions at exit

If the session ends (`.exit` or end of input) with a transaction still open, it is rolled back and minidb warns you:

```
Warning: the open transaction was rolled back; end it with COMMIT to keep its changes.
```

### Durability guarantee

When `COMMIT` (or an auto-committed statement) prints its result, the transaction's pages have been written to the WAL and the WAL has been fsynced. A crash or power cut after that point can't lose the transaction. A crash before it leaves no trace of the transaction. You never see half of one. See [section 18](#write-ahead-log-wal) for how this works.

### Performance of auto-commit vs explicit transactions

Each commit costs one fsync, which dominates the time of a small write. Measured on the reference machine (see [BENCHMARKS.md](BENCHMARKS.md)):

| Workload | Speed |
|---|---|
| `INSERT`s, each auto-committed | about 1,085 rows/s |
| 100,000 `INSERT`s inside one `BEGIN … COMMIT` | about 298,000 rows/s |

For bulk loading, always wrap the inserts in one transaction. A transaction's changes are held in memory until `COMMIT`, which is fine because minidb keeps the whole database in memory anyway.

---

## 13. Query planning and EXPLAIN

`SELECT`, `UPDATE` and `DELETE` choose a **plan**: how to find the rows their `WHERE` might match. `EXPLAIN` shows that plan.

### The plans

| Plan | `EXPLAIN` output | When it's chosen | Rows read |
|---|---|---|---|
| Point lookup | `POINT LOOKUP users (id = 5)` | A primary-key equality: `id = 5` or `5 = id` | At most 1 |
| Index lookup | `INDEX LOOKUP idx_email (email = 'a@b.c')` | An equality on an indexed column: `col = literal` or `literal = col` | The rows with that value |
| Range scan | `RANGE SCAN users (id >= 4 AND id <= 9)` | Primary-key comparisons: `<`, `<=`, `>`, `>=` | The rows between the bounds |
| Empty range | `RANGE SCAN users (no rows can match)` | Bounds that contradict each other, such as `id > 5 AND id < 3` | None |
| Full scan | `FULL SCAN users` | Anything else | Every row |

### How the plan is chosen

The planner looks only at the **top-level `AND` terms** of the `WHERE`. These are the parts that every matching row must satisfy. It then takes the first of these that applies:

1. **A primary-key equality** gives a point lookup.
2. Otherwise, **an equality between an indexed column and a literal** gives an index lookup. If several terms qualify, the first one in the `WHERE` is used. If the column has several indexes, the first by name is used.
3. Otherwise, **primary-key comparisons** are combined into one range:
   - all the bounds are intersected: `id > 3 AND id < 10 AND id <= 8` → `id >= 4 AND id <= 8`;
   - range bounds are always shown inclusive, so `id > 3` appears as `id >= 4`;
   - only one side may be bounded, for example `RANGE SCAN users (id >= 4)`.
4. Otherwise, a full scan.

Terms the planner can't use include:
- conditions on non-indexed, non-key columns;
- `!=`;
- comparisons with `NOT` in front;
- comparisons between two columns;
- anything inside an `OR`.

For example, in `id = 1 OR id = 2` neither side has to be true, so neither can narrow the search, and the result is a full scan.

### Correctness guarantee

**A plan only decides which rows are read. It never decides which rows match.** Every row a plan reads is checked against the full `WHERE` again. So:

- a range that's wider than needed only costs time;
- contradictions like `id = 5 AND id = 6` work: row 5 is fetched, then fails the `id = 6` check, so nothing is returned;
- two different texts with the same index hash are told apart by the re-check.

The planner is designed so that it can never skip a row the `WHERE` could match. The tests check this by running thousands of random queries both through the planner and as forced full scans, and comparing the results.

### Results are always in primary-key order

Every plan returns rows in ascending primary-key order, including index lookups (index entries with the same value are sorted by primary key).

### Tips

- Look up rows by primary key whenever you can. It's the fastest access path (about 2 µs).
- Add an index on a column you search with `=` (see [Indexes](#14-indexes)).
- Run `EXPLAIN` to check which plan a query gets before running it on a large table.
- Rewrite an `OR` over primary keys as separate queries if each part would get a point lookup.

---

## 14. Indexes

A secondary index is a separate B+ tree that maps a column's values to the primary keys of the rows that have them. It lets `WHERE col = value` find matching rows without scanning the whole table.

### Creating and using an index

```sql
CREATE INDEX idx_email ON users (email)
SELECT * FROM users WHERE email = 'alice@example.com'   -- INDEX LOOKUP idx_email
```

You never name an index in a query. The planner uses it automatically when the `WHERE` has a top-level `column = literal` term on the indexed column (and no primary-key equality, which wins).

### What an index can and can't do

| Query | Uses the index? |
|---|---|
| `WHERE email = 'x'` | Yes |
| `WHERE 'x' = email` | Yes |
| `WHERE email = 'x' AND id > 5` | Yes. The index lookup is preferred over the range, and `id > 5` is re-checked on each row. |
| `WHERE email = 'x' AND id = 5` | No: the primary-key point lookup wins |
| `WHERE email != 'x'`, `email < 'x'` | No: indexes serve `=` only, for both `INT` and `TEXT` columns |
| `WHERE email = 'x' OR email = 'y'` | No: terms under `OR` aren't used |
| `WHERE NOT email = 'x'` | No |

### How indexes work

- **`INT` columns** are indexed by value.
- **`TEXT` columns** are indexed by a 32-bit FNV-1a hash of the value. Hashing loses order, which is one reason indexes serve only `=`. Two different texts can share a hash. The lookup then reads both rows, and the `WHERE` re-check discards the wrong one, so results are always correct.
- **Index keys** combine the value (or hash) and the primary key, so duplicate values are fine. An index is not `UNIQUE`.

### Cost of an index

- **Writes:** every `INSERT` and `DELETE` also updates each index on the table. An `UPDATE` touches only the indexes on columns it changes, and skips them when the stored key doesn't change.
- **Building:** `CREATE INDEX` scans the whole table once.
- **Space:** each index entry is 8 bytes; a leaf page holds 510 of them.

### Measured benefit

On 100,000 rows (see [BENCHMARKS.md](BENCHMARKS.md)), an equality search on `email` took about 12 ms as a full scan and about 3.8 µs through an index, roughly 3,100 times faster.

### Removing an index

There is no `DROP INDEX`. Indexes are dropped together with their table by `DROP TABLE`.

---

## 15. Limits

| Limit | Value | Notes |
|---|---|---|
| Page size | 4096 bytes | Fixed |
| Columns per table | 16 | |
| Row size | 1354 bytes | Sum of column sizes: `INT` = 4, `TEXT(n)` = 4 + n. Guarantees at least 3 rows per leaf page. |
| Largest `TEXT(n)` | 1346 in a table with just an `INT` key and one `TEXT` column | 1354 − 4 (key) − 4 (length prefix) |
| Default `TEXT` size | 255 bytes | Plain `TEXT` = `TEXT(255)` |
| `INT` range | −2,147,483,648 … 2,147,483,647 | 32-bit signed |
| Table / index name | 64 bytes | ASCII letters, digits, `_` |
| Column name | 32 bytes | |
| Primary keys per table | exactly 1, `INT` | |
| Columns per index | 1 | |
| Statement length | 1 MiB per line | REPL input limit |
| Expression nesting | 1000 levels | Parentheses and `NOT` |
| Pages per database | 4,294,967,295 | In practice limited by RAM, because the whole database is cached |
| Rows per leaf page | `(4096 − 10) / (8 + row size)` | 13 for a 299-byte row, 34 for a 112-byte row |
| Keys per internal page | 340 | 341 children |
| Concurrent users | 1 process | No locking |
| Automatic checkpoint | after a commit that leaves more than 1000 page records in the WAL | |

---

## 16. Error reference

In the REPL, errors are printed as `Error: <message>` and the session continues. Errors from the command line itself are printed to standard error as `error: <message>`, and minidb exits with status 1.

### Syntax errors

These come from the tokenizer and parser and always have the form:

```
line L, column C: expected <what was expected>, found <what was found>
```

`found` describes the token as one of: `keyword SELECT`, `identifier "form"`, `integer 12`, `string 'abc'`, `"="`, or `end of input`.

| Example input | Error |
|---|---|
| `SELECT * FORM users` | `expected FROM, found identifier "form"` |
| `CREATE VIEW v` | `expected TABLE or INDEX, found identifier "view"` |
| `EXPLAIN INSERT …` | `expected SELECT, UPDATE or DELETE after EXPLAIN, found keyword INSERT` |
| `HELLO` | `expected a statement (SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, EXPLAIN, BEGIN, COMMIT or ROLLBACK), found identifier "hello"` |
| `SELECT * FROM t;;` | `expected the end of the statement, found ";"` |
| two statements on one line | `expected the end of the statement, found keyword INSERT` |
| `SELECT * FROM t -- note` | `expected the end of the statement, found "-"` |
| `… WHERE select = 1` | `expected an expression (a column, a value or "("), found keyword SELECT` |
| `… WHERE id = 1 = 2` | `expected AND, OR or the end of the condition (comparisons can't be chained), found "="` |
| `… WHERE name = 'abc` | `expected a closing ' for the string starting here, found end of input` |
| `… WHERE id ! 1` | `expected "!=", found "!"` |
| `… WHERE 12abc = 1` | `expected a number, found "12abc"` |
| `… WHERE id = 1 @` | `expected a keyword, name, number, string or symbol, found character '@'` |
| `INSERT … VALUES (99999999999999999999)` | `expected an integer that fits in 64 bits, found integer 99999999999999999999` |
| `INSERT … VALUES (-x)` | `expected a number after "-", found identifier "x"` |
| `id VARCHAR` in `CREATE TABLE` | `expected a column type (INT or TEXT), found identifier "varchar"` |
| two `PRIMARY KEY` clauses | `expected only one PRIMARY KEY clause, found a second PRIMARY KEY` |
| too deeply nested | `expected at most 1000 levels of nesting, found deeper nesting` |

### Schema errors

| Message | Cause |
|---|---|
| `no such table: t` | The table doesn't exist (names are case-insensitive) |
| `table already exists: t` | A table or index already has that name |
| `… : invalid table definition` | `CREATE TABLE` broke a rule; the text before the colon says which (see [9.1](#91-create-table)) |
| `index already exists: i` | An index already has that name, or `… is the name of a table` |
| `… : invalid index definition` | `CREATE INDEX` broke a rule (see [9.3](#93-create-index)) |
| `no such column: c in table t` | An unknown column in a select list, `WHERE`, `SET` or `INSERT` column list |

### Value and type errors

| Message | Cause |
|---|---|
| `type mismatch: column id is INT, got '3'` | A literal of the wrong type for its column |
| `type mismatch: id = 'a' compares INT with TEXT` | A comparison between different types |
| `not a boolean condition: …` | `WHERE`, `AND`, `OR` or `NOT` applied to a value instead of a condition |
| `integer out of range: n` | An integer outside the 32-bit range |
| `column c: text is N bytes, max M: text too long` | A string longer than its `TEXT(M)` column |

### Statement errors

| Message | Cause |
|---|---|
| `primary key 1 in users: duplicate key` | `INSERT` with a primary key that already exists |
| `INSERT into t: N columns but M values` | The number of values doesn't match the columns |
| `INSERT into t must give every column; missing a, b` | A column list that leaves columns out |
| `column c listed twice` | A column repeated in an `INSERT` column list |
| `cannot update primary key: id` | `UPDATE … SET` on the primary key |
| `column c set twice` | A column repeated in `SET` |

### Transaction errors

| Message | Cause |
|---|---|
| `transaction already open` | `BEGIN` inside a transaction |
| `no open transaction` | `COMMIT` or `ROLLBACK` outside a transaction |
| `<error> (transaction rolled back)` | A statement failed inside an explicit transaction, which was rolled back |

### Meta command errors

| Message | Cause |
|---|---|
| `unrecognized meta command ".foo"` | Unknown or wrongly-cased command |
| `usage: .btree <table>` | Wrong arguments (each command has its own usage line) |

### Start-up errors

Printed as `error: open <file>: …` and minidb exits with status 1:

| Message | Cause |
|---|---|
| `not a minidb file (bad magic)` | The file doesn't start with `MINIDB01`: it isn't a minidb database |
| `size N: file size is not a multiple of the page size` | The file is damaged or isn't a minidb file |
| `… : corrupt header` | Page 0 has a wrong page size, or a page count that doesn't match the file |
| `corrupt catalog` | The table definitions stored in the file are damaged |

### Internal and I/O errors

These shouldn't happen in normal use:

| Message | Meaning |
|---|---|
| `pager failed, reopen the database` | A write or fsync failed (for example, the disk is full). minidb stops changing the files to avoid guessing what reached the disk. Quit and reopen: recovery keeps exactly the transactions that were committed. |
| `corrupt node`, `corrupt row` | Damaged data was found in a tree page or a row |
| `allocate: database is full` | The page count reached its 32-bit maximum |

---

## 17. Files on disk, durability and backups

### The two files

| File | Purpose |
|---|---|
| `<name>.db` | The database: all pages, starting with the header on page 0 |
| `<name>.db-wal` | The write-ahead log: committed changes not yet copied into `<name>.db` |

The WAL file is created when the database is opened and stays next to it. After a clean exit it is empty (0 bytes).

### When data reaches each file

- **At commit:** the changed pages are appended to the WAL, and the WAL is fsynced. `<name>.db` is not touched.
- **At checkpoint:** the committed pages are copied into `<name>.db`, `<name>.db` is fsynced, and the WAL is emptied. A checkpoint runs:
  - when the database is closed;
  - right after recovery on open;
  - after a commit that leaves more than 1000 page records in the WAL.

### Crashes

If minidb is killed or the machine loses power, the next `minidb <name>.db` recovers automatically:

- every transaction whose commit had been reported is kept;
- anything uncommitted, or half-written to the WAL, is discarded;
- a crash in the middle of a checkpoint is also safe, because the WAL still holds the full pages and replaying them again gives the same result.

### Backups

- **Simplest:** exit minidb cleanly, then copy `<name>.db`. After a clean exit the WAL is empty, so the `.db` file is complete on its own.
- **If minidb didn't exit cleanly,** copy **both** files together. Or open and exit once to checkpoint first.
- **Don't copy files while minidb has them open.**

### Things you must not do

- **Don't delete a non-empty `.db-wal` file.** It may hold committed transactions that aren't in the `.db` file yet.
- **Don't put one database's WAL next to another database.** minidb would replay it into the wrong file. (It has no WAL "salt" to detect this.)
- **Don't open the same database from two minidb processes at once.** There is no file locking, and the files would be corrupted.
- **Don't edit the files by hand.** The WAL is checksummed, but the `.db` file is not.

### Disk space

Pages are never freed. Deleting rows or dropping tables leaves unused space inside the file, and the file never shrinks. There is no `VACUUM`. To reclaim space, export the data (for example with `SELECT`) and load it into a new database.

---

## 18. Storage format reference

This section documents the exact on-disk formats. All integers are **big-endian**. Page `n` is stored at byte offset `n × 4096` of the `.db` file.

### Page 0: header

| Offset | Size | Field |
|---|---|---|
| 0 | 8 | magic: the ASCII bytes `MINIDB01` |
| 8 | 4 | page size: 4096 |
| 12 | 4 | page count, including page 0 |
| 16 | 4 | catalog root page (page 1 in a new database) |
| 20 | 4076 | zero |

Page 0 is the only record of the page count. Allocating a page changes page 0, so page 0 goes through transactions and the WAL like any other page.

### B+ tree pages

Every tree page starts with a 2-byte common header:

| Offset | Size | Field |
|---|---|---|
| 0 | 1 | node type: 0 = internal, 1 = leaf |
| 1 | 1 | is root: 0 or 1 |

**Leaf page**

| Offset | Size | Field |
|---|---|---|
| 2 | 4 | number of cells |
| 6 | 4 | next leaf page (0 = none; page 0 is never a leaf) |
| 10 | … | cells: `[key: 8 bytes][value: valueSize bytes]`, sorted by key, no gaps |

**Internal page**

| Offset | Size | Field |
|---|---|---|
| 2 | 4 | number of keys |
| 6 | 4 | right child page |
| 10 | … | cells: `[child page: 4 bytes][key: 8 bytes]` (12 bytes), sorted by key |

**What an internal key means:** `key[i]` is an upper bound on every key in `child[i]`, and every key in `child[i]` is greater than `key[i−1]`. Keys greater than the last key are under the right child. To search for key `k`, take the first `key[i] ≥ k` and follow `child[i]`; if there is none, follow the right child.

**Capacities**

- Leaf: `(4096 − 10) / (8 + valueSize)` cells.
- Internal: `(4096 − 10) / 12 = 340` keys.

**Value sizes by tree**

| Tree | valueSize | Cells per leaf |
|---|---|---|
| Table | the table's row size | e.g. 13 for 299-byte rows |
| Catalog | 704 | 5 |
| Index | 0 | 510 |

**Tree behavior that affects the format**

- **Splits:** when a page overflows, the original page keeps the **lower** half and a new page gets the upper half. A leaf keeps `ceil(n/2)` cells. An internal split moves its middle key up to the parent.
- **Root splits:** the root keeps its page number. Its contents are copied to a new page, and the root becomes an internal node over that page, which is then split. Root page numbers stored in the header and the catalog therefore never change.
- **Deletes:** a cell is removed from its leaf, and nodes are never merged. Leaves may become empty. Parent keys stay as they were, because an old upper bound is still a valid upper bound.
- **No parent pointers:** splits use the path recorded on the way down from the root.
- **No free list:** pages are never reused.

### Keys

Every key is an unsigned 64-bit integer.

| Tree | Key |
|---|---|
| Table | `EncodeInt(pk)` |
| Catalog | the object id: 1, 2, 3 … (the largest existing id + 1) |
| Secondary index | `colKey << 32 \| EncodeInt(pk)` |

- `EncodeInt(v) = uint32(v) XOR 0x80000000`. Flipping the sign bit makes unsigned order equal signed order (−5 < 0 < 7).
- `colKey` is `EncodeInt(value)` for `INT` columns and the 32-bit FNV-1a hash of the bytes for `TEXT` columns.
- All rows with one `colKey` lie in the key range `[colKey << 32, colKey << 32 | 0xFFFFFFFF]`.

### Rows

A row is the value of a table tree cell. Its columns are stored in schema order, each with a fixed size:

| Type | Encoding |
|---|---|
| `INT` | 4 bytes: the two's-complement `int32` itself (not the key encoding) |
| `TEXT(n)` | 4-byte byte length, then n bytes, zero-padded |

The primary key column is included in the row. Example: `id INT, username TEXT(32), email TEXT(255)` is 4 + 36 + 259 = 299 bytes.

### Catalog

The catalog is a B+ tree (root in the header) with one 704-byte row per table or index:

| Offset | Size | Field |
|---|---|---|
| 0 | 1 | kind: 1 = table, 2 = index |
| 1 | 68 | name: 4-byte length + 64 bytes |
| 69 | 4 | root page of the object's tree |
| 73 | 4 | owning table id (indexes only, else 0) |
| 77 | 1 | indexed column number (indexes only) |
| 78 | 1 | number of columns (tables) |
| 79 | 1 | primary key column number (tables) |
| 80 | 624 | 16 column slots × 39 bytes: name (4-byte length + 32 bytes), type (1 = INT, 2 = TEXT), TEXT size (2 bytes) |

The whole catalog is loaded into memory when the database opens, and reloaded after a `ROLLBACK`. Index rows are validated on load: the table must exist, the column must exist, and the column must not be the primary key.

### Write-ahead log (WAL)

The `.db-wal` file has no header. It is a sequence of records:

| Record | Layout | Size |
|---|---|---|
| BEGIN | `[type = 1][txid: 8]` | 9 bytes |
| PAGE | `[type = 2][txid: 8][page number: 4][page: 4096]` | 4109 bytes |
| COMMIT | `[type = 3][txid: 8][crc32: 4]` | 13 bytes |

- A transaction is written as one BEGIN, one PAGE per page it changed (page 0 included if it changed), then one COMMIT.
- The CRC is `crc32.ChecksumIEEE` (IEEE polynomial) over every byte of the transaction, from the start of BEGIN up to, but not including, the crc field.
- Every record repeats its transaction's id.
- Transaction ids restart at 1 after each checkpoint.
- A transaction that changed no pages writes nothing.

### Recovery on open

1. Read page 0 from the `.db` file (if the file has at least one page) and check the magic.
2. Read the WAL from the start, one transaction at a time. A transaction is accepted only if:
   - it has a complete COMMIT;
   - every record carries the same txid;
   - the CRC matches.

   Accepted transactions are applied in order, so later ones win.
3. **Stop at the first transaction that fails** (torn, mismatched or bad CRC) and ignore everything after it, because later transactions may depend on the damaged one.
4. Checkpoint: write the recovered pages to the `.db` file, fsync it, and empty the WAL.
5. Only now check that the file size is a multiple of 4096 and that the header's page count fits the file. A crash during a checkpoint can leave a half-written last page, and the checkpoint in step 4 rewrites it in full.

---

## 19. Architecture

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
                    data file (<name>.db)     WAL (<name>.db-wal)
```

Each layer talks only to the one directly below it. The executor never reads raw pages, and the B+ tree knows nothing about SQL. The one exception: for `BEGIN`, `COMMIT` and `ROLLBACK`, the executor calls the pager directly.

| Package | Responsibility |
|---|---|
| `cmd/minidb` | Entry point: opens the database, runs the REPL, closes the database |
| `internal/repl` | The input loop, meta commands, result tables |
| `internal/sql` | Tokenizer (`tokenizer.go`, `token.go`), recursive-descent parser (`parser.go`), `ParseError` (`errors.go`) |
| `internal/sql/ast` | Syntax tree types: the `Statement` and `Expr` interfaces and their nodes |
| `internal/exec` | Executor, planner, `WHERE` compiler, row encoding, index maintenance |
| `internal/catalog` | Table and index definitions, stored in the catalog B+ tree and cached in memory |
| `internal/btree` | B+ tree: nodes, splits, delete, update, cursors, key encoding |
| `internal/storage` | Pager: page cache, transactions, checkpoint, recovery on open |
| `internal/txn` | WAL file: record encoding, append, fsync, replay. Knows only page numbers and 4096-byte slices; it doesn't import `storage`. |
| `bench/sqlitecompare` | Benchmark program comparing minidb with the `sqlite3` command-line tool |

### Design decisions

- **The page cache never evicts.** Once read, every page stays in memory. Uncommitted changes live only in the cache, so the `.db` file never holds uncommitted data and rollback is just copying back before-images. The cost is that the database must fit in RAM (100,000 rows of 112 bytes is about 17 MB).
- **Before-images for rollback.** The first time a transaction changes a page, a copy of the page is saved. `ROLLBACK` copies them back and drops pages allocated in the transaction.
- **Redo-only WAL with full page images.** Commit logs whole pages, which makes replay idempotent and recovery simple.
- **Fixed-size rows.** Every table tree has a single value size, which keeps leaf layout and splits simple, at the cost of space.
- **Single writer, no goroutines** touching storage, and no locking.

---

## 20. Go API

All packages live under `internal/`, so Go only allows them to be imported from inside the `minidb` module (for example from new code in `cmd/` or tests). This section is for working on minidb itself.

### Running SQL from Go

```go
package main

import (
	"fmt"
	"log"

	"minidb/internal/exec"
	"minidb/internal/sql"
)

func main() {
	db, err := exec.Open("shop.db")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close() // checkpoints; always close, especially on Windows

	for _, src := range []string{
		"CREATE TABLE t (id INT, name TEXT(16), PRIMARY KEY (id))",
		"INSERT INTO t VALUES (1, 'one')",
		"SELECT * FROM t",
	} {
		stmt, err := sql.Parse(src)
		if err != nil {
			log.Fatal(err) // a *sql.ParseError
		}
		res, err := db.Execute(stmt)
		if err != nil {
			log.Fatal(err)
		}
		if res.Columns != nil {
			fmt.Println(res.Columns, res.Rows)
		} else {
			fmt.Println(res.Message)
		}
	}
}
```

### `internal/sql`

| API | Description |
|---|---|
| `Parse(src string) (ast.Statement, error)` | Parses one statement with an optional trailing `;`. Errors are always `*ParseError`. |
| `Tokenize(src string) ([]Token, error)` | Splits text into tokens. The last token is always `TokEOF`. |
| `type ParseError struct { Line, Col int; Found, Expected string }` | Check with `errors.As`. |

### `internal/exec`

| API | Description |
|---|---|
| `Open(path string) (*DB, error)` | Opens or creates a database, running recovery if needed. A new database is durable as soon as `Open` returns. |
| `(*DB) Execute(stmt ast.Statement) (*Result, error)` | Runs one statement with auto-commit or explicit transaction semantics ([section 12](#12-transactions)). |
| `(*DB) Close() error` | Rolls back an open transaction, checkpoints and closes both files. |
| `(*DB) InTxn() bool` | Whether an explicit transaction is open. |
| `(*DB) Tables() []string` | Table names, sorted. |
| `(*DB) Schema(name string) (string, error)` | `CREATE TABLE` and `CREATE INDEX` statements, joined by `";\n"`. |
| `(*DB) DumpTree(w io.Writer, name string) error` | The `.btree` output. |
| `Constants() []Constant` | The `.constants` values. |
| `type Result struct { Message string; Columns []string; Rows []Row; Plan *Plan }` | `Columns` is non-nil only for `SELECT`. `Plan` is set for `SELECT`, `UPDATE`, `DELETE` and `EXPLAIN`. |
| `type Row []Value`, `type Value struct { Type; Int int32; Text string }` | Row values in column order |
| `type Plan`, `(*Plan) String()` | The chosen plan and its `EXPLAIN` text |

### Sentinel errors

Check these with `errors.Is`:

| Package | Errors |
|---|---|
| `exec` | `ErrTxnOpen`, `ErrNoTxn`, `ErrPKUpdate`, `ErrIntOutOfRange`, `ErrNotBoolean`, `ErrUnknownColumn`, `ErrTextTooLong`, `ErrTypeMismatch`, `ErrCorruptRow` |
| `catalog` | `ErrTableExists`, `ErrTableNotFound`, `ErrBadSchema`, `ErrCorrupt`, `ErrIndexExists`, `ErrBadIndex` |
| `btree` | `ErrDuplicateKey`, `ErrKeyNotFound`, `ErrCorruptNode` |
| `storage` | `ErrBadMagic`, `ErrBadFileSize`, `ErrBadHeader`, `ErrPageOutOfRange`, `ErrClosed`, `ErrTxnOpen`, `ErrNoTxn`, `ErrFailed` |
| `txn` | `ErrBadPageImage` |

### Lower layers

| Package | Main API |
|---|---|
| `storage` | `Open`, `Get(n)` (read only), `GetMut(n)` (call before changing a page), `Allocate()`, `PageCount()`, `CatalogRoot()`, `SetCatalogRoot(n)`, `Begin()`, `Commit()`, `Rollback()`, `Checkpoint()`, `InTxn()`, `Close()`, and `SimulateCrash()` for tests |
| `btree` | `Create(pager)`, `Open(pager, root, valueSize)`, `Get`, `Insert`, `Delete`, `Update`, `Cursor()` with `First`, `Seek`, `Next`, `Valid`, `Key`, `Value`; `EncodeInt`, `DecodeInt`, `IndexKey`, `IndexRange`, `TextKey` |
| `txn` | `Open`, `EncodeTxn`, `AppendTxn`, `Sync`, `Truncate`, `Recover`, `Replay` |

**Rules for using the lower layers**

- Never modify a page obtained with `Get`. Call `GetMut` first.
- A cursor becomes invalid after any insert, update or delete on its tree, and using it then panics. Collect the keys you need first, then make the changes.

---

## 21. Testing and benchmarks

### Commands

```bash
go test ./...                                                        # all tests
go test -race ./...                                                  # with the race detector (needs a C compiler)
go vet ./...                                                         # static checks
GOOS=windows go vet ./...                                            # check that the Windows build compiles
go test -run '^$' -fuzz FuzzParse -fuzztime 30s ./internal/sql       # fuzz the parser
go test -run '^$' -bench . -benchtime 3x -benchmem ./internal/exec   # benchmarks
go run ./bench/sqlitecompare                                         # compare with SQLite (needs sqlite3)
go run ./bench/sqlitecompare -rows 10000                             # the same with fewer rows
```

On Windows PowerShell, set the environment variable first: `$env:GOOS="windows"; go vet ./...`.

### What the tests cover

- **Each layer through its own Go API:** pager, B+ tree, parser, executor, REPL. Every durability test closes the database and reopens it before checking.
- **B+ tree invariants:** sorted keys, correct separators, linked leaves and equal depth, checked after thousands of random operations. Deep trees are built by shrinking node capacities to 3.
- **Planner vs full scan:** thousands of random `WHERE` clauses must return the same rows with and without the planner. This includes a test hash function that makes every text collide.
- **Crash tests:** the WAL is cut at every byte and has every byte flipped; recovery is run twice; a torn checkpoint page is left behind; a new database is crashed before its first checkpoint.
- **Statement atomicity:** an `UPDATE` is made to fail halfway through, and nothing may change.
- **Parser fuzzing:** any input either fails with a positioned error, or parses into a tree that prints back to SQL and parses to the same tree.

### Benchmarks

`internal/exec/bench_test.go` measures bulk insert, auto-commit insert, point lookup, full scan, and email lookup with and without an index. `bench/sqlitecompare` runs the same SQL through minidb and the `sqlite3` command-line tool (WAL mode, `synchronous=FULL`) and prints a Markdown table. Results and analysis are in [BENCHMARKS.md](BENCHMARKS.md).

---

## 22. Platform notes

### Linux and macOS

These work out of the box.

### Windows

- Build with `go build -o minidb.exe ./cmd/minidb` and run `.\minidb.exe shop.db`.
- **Smart App Control** blocks newly built, unsigned executables, including the test binaries `go test` builds. The message is `An Application Control policy has blocked this file`. This is not a minidb bug. Either build and run under WSL, or turn Smart App Control off.
- Windows `\r\n` line endings in input are handled.
- Windows can't delete a file that is still open. Always close the database (`.exit`, or `defer db.Close()` in Go) before deleting or moving its files.

### WSL2

This is the recommended development setup on Windows. Keep the working copy on the Linux filesystem (for example `~/mini-db`) rather than under `/mnt/c`, for real disk speed and real fsync behavior, which the WAL tests and benchmarks depend on.

### 32-bit platforms

minidb builds and its tests compile for 32-bit targets (`GOARCH=386 go vet ./...`).

---

## 23. Limitations

minidb is a learning project. These limitations are deliberate:

| Limitation | Consequence |
|---|---|
| Single process, no locking | Never open one database from two processes |
| The whole database lives in memory | The database must fit in RAM |
| Fixed-size rows | `TEXT(n)` always uses n + 4 bytes |
| No `NULL` or defaults | Every `INSERT` gives every column |
| Pages are never reused | Deleted data leaves space; the file never shrinks; no `VACUUM` |
| One table per query | No joins, subqueries or views |
| No `ORDER BY`, `LIMIT`, `GROUP BY`, aggregates | Results always come back in primary-key order |
| Indexes serve `=` only | Ranges on non-key columns use a full scan |
| No `DROP INDEX` or `ALTER TABLE` | Drop and recreate the table to change it |
| One statement per line, no comments | Scripts need one statement per line |
| One fsync per commit | Auto-committed writes are slow; batch them in a transaction |
| No WAL salt | A WAL left next to a different database would be replayed into it |
| The directory isn't fsynced when the WAL is first created | On some filesystems a crash at that exact moment could lose the WAL's directory entry |

---

## 24. FAQ

**Where is my data stored?**
In the file you named on the command line, plus `<name>.db-wal` next to it while there are committed changes not yet checkpointed. After a clean exit everything is in the `.db` file.

**I inserted rows and quit, and they're gone.**
You were probably inside `BEGIN` and never ran `COMMIT`. minidb rolls the transaction back at exit and prints a warning.

**Why does `SELECT` return rows sorted by id?**
Rows are stored in a B+ tree ordered by primary key, and every plan reads them in that order. There is no `ORDER BY` to choose another order.

**How do I insert many rows quickly?**
Put them between `BEGIN` and `COMMIT`. That costs one fsync instead of one per row, which is roughly 275 times faster.

**How do I change a primary key?**
`DELETE` the row and `INSERT` it with the new key, ideally inside one transaction so the change is atomic.

**Why is my `WHERE name = 'x' OR name = 'y'` query a full scan even with an index?**
The planner only uses top-level `AND` terms. Run two queries instead, or accept the full scan.

**Is text comparison case-insensitive?**
No. `'Alice'` and `'alice'` are different values, and comparisons follow byte order.

**Can I store emoji or non-English text?**
Yes, any UTF-8 text. Remember that `TEXT(n)` counts bytes, and many characters take 2–4 bytes.

**Can I use minidb from another program?**
From inside this Go module, yes, through `exec.Open` and `Execute` (see [Go API](#20-go-api)). The packages are `internal`, so other modules can't import them.

**What happens if the power goes out during a write?**
On the next start, recovery keeps every transaction whose commit was reported and discards the rest. See [section 18](#recovery-on-open).

---

## 25. Glossary

| Term | Meaning |
|---|---|
| **Page** | A 4096-byte block of the database file, the unit of reading, caching and logging |
| **Pager** | The layer that reads, caches and writes pages, and runs transactions |
| **B+ tree** | A balanced tree whose leaves hold all keys and values in order, linked left to right; internal nodes only guide searches |
| **Leaf / internal node** | A tree page holding data cells / a tree page holding child pointers and separator keys |
| **Split** | Dividing an overfull node into two and adding a separator to its parent |
| **Cursor** | An iterator over a tree's cells in key order |
| **Primary key** | The `INT` column whose value is the row's key in the table's tree; unique per table |
| **Secondary index** | An extra tree mapping a column's values to primary keys |
| **colKey** | The 32-bit part of an index key derived from the value: the encoded integer, or the FNV-1a hash of the text |
| **Catalog** | The tree that stores table and index definitions |
| **Transaction** | A group of changes that is committed or rolled back as a whole |
| **Auto-commit** | Running a statement outside `BEGIN` as its own transaction |
| **Before-image** | A copy of a page taken before a transaction first changes it, used by `ROLLBACK` |
| **WAL** | Write-ahead log: committed pages are appended here and fsynced before the commit is reported |
| **fsync** | Asking the operating system to put a file's data physically on disk |
| **Checkpoint** | Copying committed pages from the cache into the `.db` file, then emptying the WAL |
| **Recovery** | Replaying complete transactions from the WAL when a database is opened |
| **Torn write** | A write interrupted part-way by a crash, leaving a partial record or page |
| **CRC32** | A checksum used to detect damaged WAL transactions |
| **Plan** | How a statement reads its table: point lookup, index lookup, range scan or full scan |
| **Full scan** | Reading every row of a table |
