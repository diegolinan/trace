package main

import (
	"cmp"
	"database/sql"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// storedRow is a source_file row an older build stored under its path as spelled (spelled = 1).
type storedRow struct {
	id, readTo int64
	path, host string
	archivedAs sql.NullString
}

// nameStoredSpellings gives each row an older build stored under another spelling of its file's path the name the
// system gives that file now (task 262, advise trace-262b..e), keeping its offset and its copy, so the import that
// follows reads it on, not again from byte 0 under a second row. It runs at every import, under the import lock,
// before the walk: a row whose folder cannot be reached now stays as it is, to be named when it can (a junction
// removed, then put back). A relative row is never named: the folder an older import ran in is unknown (advise
// trace-262f). Rows that name one file keep one: the one already under that name, else the one holding the
// canonical prompt log's place, else the one read furthest, else the first stored; the others stay, unread, as
// another spelling of it (skipped), their copies where they are. A copy the keeper shared with one of them is set
// aside whole at its next write and made again (archive_bytes -1, SPEC I7a).
func nameStoredSpellings(db *sql.DB, archiveDir string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	pending, err := storedSpellings(tx)
	if err != nil || len(pending) == 0 {
		return err
	}
	groups, err := groupByName(tx, pending)
	if err != nil {
		return err
	}
	im := &importer{archiveDir: archiveDir}
	for n, rows := range groups {
		if err := im.settleSpellings(tx, n, rows); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// groupByName groups the rows waiting by the name their file has now; a relative row is marked never to be named, a
// row whose folder cannot be reached is left waiting.
func groupByName(tx *sql.Tx, pending []storedRow) (map[string][]storedRow, error) {
	name := nameResolver()
	groups := map[string][]storedRow{}
	for _, r := range pending {
		if !filepath.IsAbs(r.path) {
			if _, err := tx.Exec("update source_file set spelled = 0 where id = ?", r.id); err != nil {
				return nil, err
			}
		} else if n, ok := name(r); ok {
			groups[n] = append(groups[n], r)
		}
	}
	return groups, nil
}

func storedSpellings(tx *sql.Tx) ([]storedRow, error) {
	rows, err := tx.Query("select id, path, host, read_to_byte, archived_as from source_file where spelled = 1 order by id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedRow
	for rows.Next() {
		var r storedRow
		if err := rows.Scan(&r.id, &r.path, &r.host, &r.readTo, &r.archivedAs); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// nameResolver names a stored row's file as the import now would: by its folder, its own name kept (sourceFile).
// Each folder is resolved once per pass; ok is false when it cannot be reached now.
func nameResolver() func(storedRow) (string, bool) {
	type resolved struct {
		name string
		ok   bool
	}
	seen := map[string]resolved{}
	resolve := func(p string) (string, bool) {
		if r, done := seen[p]; done {
			return r.name, r.ok
		}
		var r resolved
		if dotDotKept(p) {
			k, err := kernelRoot(p)
			r.name, r.ok = k, err == nil && k != ""
		} else if f, err := finalPath(p); err == nil {
			r.name, r.ok = f, true
		}
		if r.ok {
			r.name, _ = filepath.Abs(r.name)
		}
		seen[p] = r
		return r.name, r.ok
	}
	return func(r storedRow) (string, bool) {
		folder, name, ok := splitName(r.path)
		if !ok {
			return "", false
		}
		dir, ok := resolve(folder)
		if ok && r.host == "prompt-log" { // a transcript's name is its folder's already: the walk read it there
			name = ownName(dir, name)
		}
		return filepath.Join(dir, name), ok
	}
}

// splitName splits a file's path at its last separator, not by filepath.Dir, whose clean would drop a ".." only the
// kernel may resolve; a root's folder keeps its separator (C:\, /). ok is false for a path with no folder.
func splitName(p string) (folder, name string, ok bool) {
	i := strings.LastIndexByte(p, filepath.Separator)
	if runtime.GOOS == "windows" {
		i = max(i, strings.LastIndexByte(p, '/'))
	}
	if i < 0 {
		return "", "", false
	}
	folder = p[:i]
	if folder == "" || strings.HasSuffix(folder, ":") {
		folder = p[:i+1]
	}
	return folder, p[i+1:], true
}

// settleSpellings gives name to one of the rows stored under its spellings and keeps the others as spellings of it.
func (im *importer) settleSpellings(tx *sql.Tx, name string, rows []storedRow) error {
	keeper, err := im.keeperOf(tx, name, rows)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.id != keeper.id {
			if err := im.keepAsSpelling(tx, name, r, keeper); err != nil {
				return err
			}
		}
	}
	if keeper.path == name {
		_, err = tx.Exec("update source_file set spelled = 0 where id = ?", keeper.id)
		return err
	}
	// what its old spelling led to when it was read, no record proves (a junction retargeted, or replaced by a folder
	// since): read as a new file, its events keyed, its copy set aside whole at its next write (advise trace-262n)
	_, err = tx.Exec("update source_file set path = ?, "+asNewFile+", "+copyKeptAside+" where id = ?", name, keeper.id)
	return err
}

// copyKeptAside keeps a row read as a new file on the copy it recorded, of unknown length: set aside whole at its next
// write and made again from byte 0, so no later copy goes on from a length another reading left (review
// 472663374c52c81e).
const copyKeptAside = "archive_bytes = case when archived_as is null then 0 else -1 end"

// asNewFile sets what makes a row read as a new file: nothing it read is taken as read from the file its path names
// now (reviews f96d26ca595ccb69, 71ce10a0a7ba0a77, e7a9351676d53f2b, 0ef6956664705194, ce4d8f45dd7fc7a2; advise
// trace-262n). Its copy is the caller's to drop, or to keep with an unknown length, set aside whole at the next write.
const asNewFile = "size = null, mtime = null, tail_sha = null, last_error = null, read_as = null, skipped = null, read_to_byte = 0, bad_lines = 0, default_log = 0, spelled = 0"

// holdsCopy is, in SQL, a row that holds the copy it records: any but one kept as another spelling (task 262), whose
// copy stays, set aside whole by the next writer there; a scope mark keeps it (review 23e233e5ab90bfcc).
const holdsCopy = "coalesce(skipped, '') not like 'another spelling of %'"

// reviveSpelling makes a path kept as another spelling that names a file again (a junction replaced by a folder) a
// new source, claiming no copy: its old copy stays on disk, set aside whole by whoever writes there next (review
// 810b1ec2dd488d57).
func reviveSpelling(tx *sql.Tx, path string) error {
	_, err := tx.Exec("update source_file set "+asNewFile+", archived_as = null, archive_bytes = 0 where path = ? and skipped like 'another spelling of %'", path)
	return err
}

// keepAsSpelling keeps r, unread, as another spelling of name; a copy it shared with the keeper is set aside whole at
// the keeper's next write.
func (im *importer) keepAsSpelling(tx *sql.Tx, name string, r, keeper storedRow) error {
	// read no more: no broken-line count a later read of a new file there would add to (review e7a9351676d53f2b)
	if _, err := tx.Exec("update source_file set skipped = 'another spelling of ' || ?, spelled = 0, last_error = null, bad_lines = 0 where id = ?", name, r.id); err != nil {
		return err
	}
	if !r.archivedAs.Valid || !keeper.archivedAs.Valid || !im.sharedCopy(r.archivedAs.String, keeper.archivedAs.String) {
		return nil
	}
	_, err := tx.Exec("update source_file set archive_bytes = -1 where id = ?", keeper.id)
	return err
}

// keeperOf is the row that keeps name: one under it already (stored since, or stored so), else the one holding the
// canonical prompt log's place, else the one read furthest, else the first stored.
func (im *importer) keeperOf(tx *sql.Tx, name string, rows []storedRow) (storedRow, error) {
	var k storedRow
	err := tx.QueryRow("select id, path, host, read_to_byte, archived_as from source_file where path = ?", name).Scan(&k.id, &k.path, &k.host, &k.readTo, &k.archivedAs)
	if err != sql.ErrNoRows {
		return k, err
	}
	canonical := func(r storedRow) bool { return r.archivedAs.Valid && im.archiveDir != "" && im.atCanonical(r.archivedAs.String) }
	return slices.MinFunc(rows, func(a, b storedRow) int {
		if ca, cb := canonical(a), canonical(b); ca != cb {
			if ca {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(b.readTo, a.readTo), cmp.Compare(a.id, b.id))
	}), nil
}

// sharedCopy says two rows recorded one copy.
func (im *importer) sharedCopy(a, b string) bool {
	// both ways: either may be recorded under a raw folder moved since (review 96ee679feeac7d64); with no raw folder
	// to tell them apart, two copies may be one: the keeper's is set aside whole, never cut (review 810b1ec2dd488d57)
	// nor when both were recorded under raw folders other than this one (advise trace-262h)
	return a == b || im.archiveDir == "" || !im.inRaw(a) && !im.inRaw(b) || im.samePlace(a, b) || im.samePlace(b, a)
}

// inRaw says a recorded copy is inside this raw folder.
func (im *importer) inRaw(p string) bool {
	rel, err := filepath.Rel(im.archiveDir, p)
	return err == nil && !upward(rel)
}
