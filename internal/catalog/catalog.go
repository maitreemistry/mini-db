package catalog

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"minidb/internal/btree"
	"minidb/internal/storage"
)

// Catalog records every table and index in the database.
//
// The catalog is itself a B+ tree, keyed by object id, whose root page is
// stored in the page-0 header. It's the only storage: the maps below are
// an in-memory cache of every catalog row, loaded at open so that looking
// up a table never touches the tree. Every change writes the tree first,
// then updates the cache.
type Catalog struct {
	pager   *storage.Pager
	tree    *btree.BTree
	tables  map[string]*TableSchema
	indexes map[string]*IndexSchema
}

// Open opens the catalog of the database behind p, creating it in a new
// database (where it gets page 1).
func Open(p *storage.Pager) (*Catalog, error) {
	root := p.CatalogRoot()
	if root == 0 {
		// A file with pages but no catalog wasn't written by this version
		// (before the catalog, page 1 held the users table directly).
		if p.PageCount() > 1 {
			return nil, fmt.Errorf("database has %d pages but no catalog (made by an older version?): %w",
				p.PageCount(), ErrCorrupt)
		}
		var err error
		if root, err = btree.Create(p); err != nil {
			return nil, fmt.Errorf("create catalog: %w", err)
		}
		if err := p.SetCatalogRoot(root); err != nil {
			return nil, fmt.Errorf("create catalog: %w", err)
		}
	}
	tree, err := btree.Open(p, root, RowSize)
	if err != nil {
		return nil, fmt.Errorf("open catalog: %w", err)
	}
	c := &Catalog{pager: p, tree: tree}
	if err := c.Reload(); err != nil {
		return nil, err
	}
	return c, nil
}

// Reload rebuilds the cache from the catalog tree. Open uses it, and after
// a rollback (Phase 7) it brings the cache back in line with the restored
// pages.
func (c *Catalog) Reload() error {
	tables := map[string]*TableSchema{}
	indexes := map[string]*IndexSchema{}
	cur := c.tree.Cursor()
	for err := cur.First(); cur.Valid() || err != nil; err = cur.Next() {
		if err != nil {
			return fmt.Errorf("load catalog: %w", err)
		}
		table, index, err := decodeRow(cur.Key(), cur.Value())
		if err != nil {
			return err
		}
		name, root := "", uint32(0)
		if table != nil {
			name, root = table.Name, table.Root
		} else {
			name, root = index.Name, index.Root
		}
		if tables[name] != nil || indexes[name] != nil {
			return fmt.Errorf("load catalog: name %s used twice: %w", name, ErrCorrupt)
		}
		// A root can't be page 0 (the header), the catalog's own root, or
		// a page past the end of the file.
		if root == 0 || root == c.tree.Root() || root >= c.pager.PageCount() {
			return fmt.Errorf("load catalog: %s has root page %d: %w", name, root, ErrCorrupt)
		}
		if table != nil {
			tables[name] = table
		} else {
			indexes[name] = index
		}
	}
	// Indexes are checked once every table is loaded: an index row can
	// come before its table's row (ids are reused after a drop).
	byID := map[uint64]*TableSchema{}
	for _, t := range tables {
		byID[t.ID] = t
	}
	for _, ix := range indexes {
		t := byID[ix.TableID]
		if t == nil || ix.Column >= len(t.Columns) || ix.Column == t.PK {
			return fmt.Errorf("load catalog: index %s has table id %d, column %d: %w",
				ix.Name, ix.TableID, ix.Column, ErrCorrupt)
		}
	}
	c.tables, c.indexes = tables, indexes
	return nil
}

// Table returns the schema of the named table.
func (c *Catalog) Table(name string) (*TableSchema, error) {
	if s, ok := c.tables[name]; ok {
		return s, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrTableNotFound, name)
}

// Tables returns every table, sorted by name.
func (c *Catalog) Tables() []*TableSchema {
	var out []*TableSchema
	for _, name := range slices.Sorted(maps.Keys(c.tables)) {
		out = append(out, c.tables[name])
	}
	return out
}

// Indexes returns the indexes of the named table, sorted by name.
func (c *Catalog) Indexes(table string) []*IndexSchema {
	t := c.tables[table]
	if t == nil {
		return nil
	}
	var out []*IndexSchema
	for _, name := range slices.Sorted(maps.Keys(c.indexes)) {
		if ix := c.indexes[name]; ix.TableID == t.ID {
			out = append(out, ix)
		}
	}
	return out
}

// CreateIndex validates and records a new index on table.column, and
// creates its empty B+ tree. Filling it from the table's existing rows is
// the caller's job: the catalog doesn't know how rows are encoded.
func (c *Catalog) CreateIndex(name, table, column string) (*IndexSchema, error) {
	bad := func(format string, args ...any) (*IndexSchema, error) {
		return nil, fmt.Errorf("%s: %w", fmt.Sprintf(format, args...), ErrBadIndex)
	}
	if name == "" {
		return bad("index name is empty")
	}
	if len(name) > MaxObjectNameLen {
		return bad("index name is %d bytes, max %d", len(name), MaxObjectNameLen)
	}
	if c.indexes[name] != nil {
		return nil, fmt.Errorf("%w: %s", ErrIndexExists, name)
	}
	if c.tables[name] != nil {
		return nil, fmt.Errorf("%w: %s is the name of a table", ErrIndexExists, name)
	}
	t, err := c.Table(table)
	if err != nil {
		return nil, err
	}
	col := t.ColumnIndex(column)
	if col < 0 {
		return bad("no column %s in table %s", column, table)
	}
	// The table's own tree is already ordered by the primary key, so an
	// index on it would only duplicate that tree.
	if col == t.PK {
		return bad("%s is the primary key of %s, which needs no index", column, table)
	}
	root, err := btree.Create(c.pager)
	if err != nil {
		return nil, fmt.Errorf("create index %s: %w", name, err)
	}
	ix := &IndexSchema{ID: c.nextID(), Name: name, Root: root, TableID: t.ID, Column: col}
	if err := c.tree.Insert(ix.ID, encodeIndex(ix)); err != nil {
		return nil, fmt.Errorf("create index %s: %w", name, err)
	}
	c.indexes[name] = ix
	return ix, nil
}

// nextID returns the id for a new object: the largest existing id + 1.
func (c *Catalog) nextID() uint64 {
	var max uint64
	for _, t := range c.tables {
		max = maxU64(max, t.ID)
	}
	for _, ix := range c.indexes {
		max = maxU64(max, ix.ID)
	}
	return max + 1
}

func maxU64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

// CreateTable validates and records a new table, and creates the empty B+
// tree that will hold its rows. pk names the primary key column.
func (c *Catalog) CreateTable(name string, cols []Column, pk string) (*TableSchema, error) {
	pkIdx, err := validateTable(name, cols, pk)
	if err != nil {
		return nil, err
	}
	// Tables and indexes share one namespace, so a name always means one
	// object.
	if c.tables[name] != nil || c.indexes[name] != nil {
		return nil, fmt.Errorf("%w: %s", ErrTableExists, name)
	}
	root, err := btree.Create(c.pager)
	if err != nil {
		return nil, fmt.Errorf("create table %s: %w", name, err)
	}
	s := &TableSchema{
		ID:      c.nextID(),
		Name:    name,
		Root:    root,
		Columns: slices.Clone(cols),
		PK:      pkIdx,
	}
	if err := c.tree.Insert(s.ID, encodeTable(s)); err != nil {
		return nil, fmt.Errorf("create table %s: %w", name, err)
	}
	c.tables[name] = s
	return s, nil
}

// DropTable removes the table's catalog row and the rows of its indexes.
// Their pages are not reused (there is no free list); they just become
// unreachable.
func (c *Catalog) DropTable(name string) error {
	s, err := c.Table(name)
	if err != nil {
		return err
	}
	// Indexes first: if deleting one failed, the table would still exist
	// with some of its indexes, rather than indexes without a table.
	for _, ixName := range slices.Sorted(maps.Keys(c.indexes)) {
		ix := c.indexes[ixName]
		if ix.TableID != s.ID {
			continue
		}
		if err := c.tree.Delete(ix.ID); err != nil {
			return fmt.Errorf("drop index %s of %s: %w", ix.Name, name, err)
		}
		delete(c.indexes, ixName)
	}
	if err := c.tree.Delete(s.ID); err != nil {
		if errors.Is(err, btree.ErrKeyNotFound) {
			err = fmt.Errorf("catalog row %d missing: %w", s.ID, ErrCorrupt)
		}
		return fmt.Errorf("drop table %s: %w", name, err)
	}
	delete(c.tables, name)
	return nil
}
