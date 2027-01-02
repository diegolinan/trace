package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
	"time"
)

type importer struct {
	db         *sql.DB
	archiveDir string // raw copies, one .gz per transcript, appended as new gzip members
	scope      string // only history.jsonl prompts whose project folder contains this
	added      int
	touched    map[string]struct{} // sessions that got events this run
	unmapped   map[string]int      // row kinds no rule stores, counted so a new format shows up
	beats      stamper             // the sessions' import files (SPEC Y1)
	raw        *os.Root            // archiveDir opened once, at the first copy (task 237); closeRaw closes it
	restore    bool                // trace restore: the prompt log's set-aside copies are read too (SPEC R1)
	logs       []os.FileInfo       // this import's prompt logs, so the walk never reads one as a transcript
	codexHome  string              // this import's Codex folder: a rollout in it is the Codex reader's, the walk leaves it
	rollouts   map[string]bool     // the rollouts the Codex walk listed
	late       []string            // rollouts the transcript walk found that the Codex walk had not listed: read by it too
	projects   string              // the transcripts folder walked, as the kernel names it: copies keep its layout
	defaultLog string              // the default prompt log, ~/.claude/history.jsonl or CLAUDE_CONFIG_DIR's (task 289)
}

// rawRoot is the raw folder as a root, opened (and made, when missing) at the first copy of this import.
func (im *importer) rawRoot() (*os.Root, error) {
	if im.raw == nil {
		r, err := openRaw(im.archiveDir)
		if err != nil {
			return nil, err
		}
		im.raw = r
	}
	return im.raw, nil
}

// closeRaw closes the raw folder's root when an import opened it.
func (im *importer) closeRaw() {
	if im.raw != nil {
		im.raw.Close()
		im.raw = nil
	}
}

// transcriptFiles lists every session and subagent transcript in scope: project folders whose name
// contains scope.
// It also returns the files under <session>/tool-results, relative to projectsDir: the full output the
// transcript keeps only as a 2 KB preview, which Claude Code's cleanup deletes with the session. Each comes with its
// size as the folder lists it, -1 for anything but a plain file (task 260).
func transcriptFiles(projectsDir, scope string) (out []string, results map[string]int64, err error) {
	// as the kernel names it, for every caller (import, prune, install's count): publish review
	// trace-032655db405d-95b7e084d702
	if projectsDir, err = kernelRoot(projectsDir); err != nil {
		return nil, nil, err
	}
	if projectsDir == "" { // no projects folder (kernelRoot found none): nothing to walk
		return nil, nil, nil
	}
	dirs, err := projectDirs(projectsDir)
	if err != nil {
		return nil, nil, err
	}
	results = map[string]int64{}
	for _, d := range dirs {
		if d.IsDir() && inScope(d.Name(), scope) {
			files, unread := projectFiles(projectsDir, d.Name(), results)
			out = append(out, files...)
			if err == nil {
				err = unread
			}
		}
	}
	// with an errUnlisted error, out holds every file it could list: the import reads those, prune and install's count do
	// not trust the list (task 294)
	return out, results, err
}

// listedSize is a folder entry's size as the listing gives it, read without opening the file on Windows; -1 for a
// link or anything else but a plain file.
func listedSize(e fs.DirEntry) int64 {
	if !e.Type().IsRegular() {
		return -1
	}
	st, err := e.Info()
	if err != nil || !st.Mode().IsRegular() || listedUnfit(st) { // type again from the snapshot the size comes from (review 023d313837e50277)
		return -1
	}
	return st.Size()
}

// projectDirs lists the projects folder: nothing when it does not exist, an error when it is a file.
func projectDirs(projectsDir string) ([]os.DirEntry, error) {
	if st, err := os.Stat(projectsDir); err == nil && !st.IsDir() { // a wrong -projects says so (SPEC E1)
		return nil, fmt.Errorf("%s is a file, not a Claude Code projects folder", projectsDir)
	}
	dirs, err := os.ReadDir(projectsDir)
	if os.IsNotExist(err) {
		return nil, nil // no Claude Code on this machine (a Codex-only user)
	}
	return dirs, err
}

// errUnlisted says a listing left out a folder it could not read: what it lists is what it could (task 294).
var errUnlisted = errors.New("could not be read; the list is incomplete")

// projectFiles walks one project folder: its transcripts, and into results its tool-results files relative to
// projectsDir, with their listed size. unread names the first folder it could not read; one gone while walked is not
// one (a session deleted meanwhile).
func projectFiles(projectsDir, name string, results map[string]int64) (out []string, unread error) {
	root := filepath.Join(projectsDir, name)
	filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil && unread == nil && !errors.Is(err, fs.ErrNotExist) {
			unread = fmt.Errorf("%s %w", p, errUnlisted)
		}
		if err != nil || e.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		switch fileKind(rel) {
		case "result":
			results[filepath.Join(name, rel)] = listedSize(e)
		case "transcript":
			out = append(out, p)
		}
		return nil
	})
	return out, unread
}

// fileKind is what a file is, by its path relative to its project folder: a "result" under <session>/tool-results,
// a "transcript" (a session's, or a subagent's under <session>/subagents), or "" for anything else.
func fileKind(rel string) string {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	switch {
	case inSessionDir(parts, "tool-results"):
		return "result"
	case !strings.HasSuffix(rel, ".jsonl") && !rawCopy.MatchString(rel):
		return ""
	// Workflow subagents sit deeper, in subagents/workflows/<wf>/ (lore claude_code.rs:237-260).
	case len(parts) == 1 || inSessionDir(parts, "subagents"):
		return "transcript"
	}
	return ""
}

// inSessionDir says the path, split at its slashes, lies in the named folder of a session: <session>/<dir>/...
func inSessionDir(parts []string, dir string) bool { return len(parts) >= 3 && parts[1] == dir }

// resultChecked runs before a tool result is opened to be kept: tests count the opens there (task 260).
var resultChecked = func(rel string) {}

// keepResults copies tool-results files into the raw folder once; they are written once and never change. A file
// that fails does not stop the others (task 227): the errors come back joined, one per file. It returns the size of
// each one now kept whole.
func keepResults(projectsDir, archive string, results []string) (map[string]int64, error) {
	if archive == "" || len(results) == 0 {
		return nil, nil
	}
	raw, err := openRaw(archive)
	if err != nil {
		return nil, err
	}
	defer raw.Close()
	src, err := os.OpenRoot(projectsDir) // a tool-results folder swapped for a link out of it is not read (task 237)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	kept := map[string]int64{}
	var errs []error
	for _, rel := range results {
		resultChecked(rel)
		size := int64(-1)
		err := linkBelow(archive, filepath.Join(archive, rawPlace(rel)))
		if err == nil {
			size, err = keepResult(src, raw, rel)
		}
		if err != nil {
			errs = append(errs, err)
		} else if size >= 0 {
			kept[rel] = size
		}
	}
	return kept, errors.Join(errs...)
}

// unkept are the tool results an import must open to keep them: all but those this raw folder holds as the import
// that copied them left them, by the store's memory (kept_result) and by the raw folder's listing, both at the size
// the projects folder lists now (task 260: 4,395 opens of the source and of its copy cost minutes on one store).
// No store, no memory: every one is opened, as before.
// A memory that cannot be read is returned as the error, with every result to open (Codex review 45ab584ca901e595).
func (im *importer) unkept(archive string, results map[string]int64) ([]string, error) {
	kept, err := im.keptSizes(archive)
	listed := map[string]map[string]int64{} // a raw folder's plain files, listed once through its root
	var out []string
	for rel, size := range results {
		if n, ok := kept[filepath.ToSlash(rel)]; !ok || n != size || im.rawListed(archive, listed, rel) != size {
			out = append(out, rel)
		}
	}
	slices.Sort(out)
	return out, err
}

// keptSizes is the store's memory of the results kept whole in archive: path to size; none without a store.
func (im *importer) keptSizes(archive string) (map[string]int64, error) {
	if im.db == nil || archive == "" {
		return nil, nil
	}
	rows, err := im.db.Query("select path, size from kept_result where archive = ?", archive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	kept := map[string]int64{}
	for rows.Next() {
		var p string
		var n int64
		if err := rows.Scan(&p, &n); err != nil {
			return nil, err
		}
		kept[p] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err // a memory read in part is not trusted (Codex review 65e0a133a1ec7336)
	}
	return kept, nil
}

// rawListed is the listed size of rel's copy in the raw folder, -1 when it is not a plain file there. Its folders
// are checked as a copy's are (linkBelow) and listed through the raw root, so a folder that is a link, or linked out
// of the raw folder, lists nothing and its results are opened, and refused (Codex review 45ab584ca901e595).
func (im *importer) rawListed(archive string, listed map[string]map[string]int64, rel string) int64 {
	rel = rawPlace(rel) // its place in raw/ (task 289)
	dir := filepath.Dir(rel)
	if _, ok := listed[dir]; !ok {
		listed[dir] = map[string]int64{}
		if raw, err := im.rawRoot(); err == nil && linkBelow(archive, filepath.Join(archive, rel)) == nil {
			entries, _ := fs.ReadDir(raw.FS(), filepath.ToSlash(dir))
			for _, e := range entries {
				listed[dir][e.Name()] = listedSize(e)
			}
		}
	}
	if n, ok := listed[dir][filepath.Base(rel)]; ok {
		return n
	}
	return -1
}

// rememberKept records the results just kept whole in archive, in one transaction.
func (im *importer) rememberKept(archive string, kept map[string]int64) error {
	if im.db == nil || len(kept) == 0 {
		return nil
	}
	return writeTx(im.db, io.Discard, func(io.Writer) error {
		for rel, size := range kept {
			if _, err := im.db.Exec("insert into kept_result(archive, path, size) values (?, ?, ?) on conflict(archive, path) do update set size = excluded.size",
				archive, filepath.ToSlash(rel), size); err != nil {
				return err
			}
		}
		return nil
	})
}

// keepResult copies rel from the projects folder src to the raw folder raw, unless it is gone or the copy is already
// there whole. The source opens through openLeaf and is read from that handle: a link, a hard link or a FIFO is refused,
// since its target may be a file the user never meant to keep (Codex reviews of task 227; task 237).
// It returns the size kept, -1 when the source is gone.
func keepResult(src, raw *os.Root, rel string) (int64, error) {
	f, err := openLeaf(src, rel, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return -1, nil // deleted since the walk
	} else if err != nil {
		return -1, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return -1, err
	}
	dst := rawPlace(rel) // its place in raw/ (task 289)
	if sameCopy(raw, dst, st.Size()) {
		return st.Size(), nil
	}
	return st.Size(), writeWholeIn(raw, dst, f)
}

// errLink is a copy's place held by a link (on Windows any reparse point): never written through (task 173).
var errLink = errors.New("a link, not followed")

// errPromptLog is a file the walk found that is a prompt log of this import under another name (a link, a hard link,
// a ".."): it is no transcript, so its transaction is dropped and no row is made for it (advise trace-258-g).
var errPromptLog = errors.New("a prompt log, not a transcript")

// linkBelow refuses a copy dst that is not under root, or whose folders below root include one that is not a plain
// folder (a link; a junction, which Go reads as irregular): a copy there would land outside the archive (task 227).
// root itself may be a link, on purpose. Folders not made yet stop the walk: MkdirAll makes them plain.
// shortcut: checked before the write, so a link swapped in between is followed; closing it needs no-follow opens per folder.
func linkBelow(root, dst string) error {
	rel, err := filepath.Rel(root, filepath.Dir(dst))
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return fmt.Errorf("%s is not under the raw folder %s", dst, root)
	}
	at := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "." {
			break
		}
		at = filepath.Join(at, part)
		st, err := os.Lstat(at)
		if os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		if st.Mode().Type() != os.ModeDir {
			return fmt.Errorf("%s: %w", at, errLink)
		}
	}
	return nil
}


// sessionFor names the session a transcript file belongs to and its role.
// rawCopy matches a transcript's raw copy (archive): <session>.jsonl.gz, or a copy set aside when the transcript was
// rewritten, <session>.jsonl.replaced-<UTC time>.gz. `trace restore` reads them as transcripts.
// A copy of its own (ownPlace, task 262) is <session>.jsonl.alias-<n>.gz (advise trace-262e). Backup tells a copy set
// aside by asideName, which prompt logs' copies match too.
var rawCopy = regexp.MustCompile(`\.jsonl(?:\.alias-\d+)?(?:\.replaced-\d{8}T\d{6}(?:-\d+)?)?\.gz$`)

func sessionFor(path string) (id, role, parent, excluded string) {
	base := rawCopy.ReplaceAllString(filepath.Base(path), ".jsonl")
	base = strings.TrimSuffix(base, ".jsonl")
	dir := filepath.Dir(path)
	for d := dir; filepath.Dir(d) != d; d = filepath.Dir(d) { // subagents/agent-x.jsonl or subagents/workflows/<wf>/agent-x.jsonl
		if filepath.Base(d) == "subagents" {
			parent = filepath.Base(filepath.Dir(d))
			return base, "subagent", parent, excludedFor(filepath.Base(filepath.Dir(filepath.Dir(d))))
		}
	}
	// Fallback only: the folder is named after the path, which moves (claude-code #101522). Windows launchers
	// write C-- or c-- (episodic-memory #202), so compare without case.
	project := filepath.Base(dir)
	return base, folderRole(project), "", excludedFor(project)
}

// lookedAt is the file importFile may read. A transcript is looked at, not followed: a link there would store another
// file under its name (task 293). The prompt log is followed, as a dotfile manager may link it.
func lookedAt(path, host string) (os.FileInfo, error) {
	stat := os.Stat
	if host == "claude-code" {
		stat = os.Lstat
	}
	st, err := stat(path)
	if err != nil {
		return nil, err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s: %w; not read", path, errLink)
	}
	if !st.Mode().IsRegular() { // a FIFO would block on open (review 9297eead7914ac79)
		return nil, fmt.Errorf("%s is not a plain file; not read", path)
	}
	return st, nil
}

func (im *importer) importFile(path, host string) error {
	st, err := lookedAt(path, host)
	if err != nil {
		return err
	}
	// Everything from reading the offset to storing the new one happens in one IMMEDIATE transaction (the
	// driver's default since v0.37.0), so two importers cannot both read the same bytes (concurrency hunt).
	tx, err := im.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row, err := loadTranscriptRow(tx, host, path)
	if err != nil {
		return err
	}
	if displaced, err := im.place(tx, &row, path); err != nil {
		return err
	} else if displaced {
		// committed before a byte is written, then read again: a crash in between leaves every file concerned to start
		// its copy over, never one appending to a copy another wrote (review 50aea4e3766088aa)
		return im.again(tx.Commit(), path, host)
	}
	if im.moved(row, path) {
		row.archBytes = -1 // copyUnknown: copied again whole, even with nothing new (SPEC I7a)
	}
	added, unmapped := im.added, maps.Clone(im.unmapped)
	if err := im.readNew(tx, host, path, st, row); errors.Is(err, errLongerCopy) {
		tx.Rollback()
		im.added, im.unmapped = added, unmapped // the read rolled back counts nothing (review 13ed15c7dcc4dc48)
		return im.startOver(path, host)
	} else if err != nil {
		return err
	}
	return tx.Commit()
}

// startOver reads path again after a copy longer than recorded was found: its length marked unknown and committed
// before it is set aside, so a crash in between leaves it to start whole, never a length recorded with no copy (review
// c34a2cf6e16a2ae5, advise trace-262t).
func (im *importer) startOver(path, host string) error {
	_, err := im.db.Exec("update source_file set archive_bytes = -1 where path = ?", path)
	return im.again(err, path, host)
}

// again reads path again, in a transaction of its own, once the step that made it necessary went through (err nil).
func (im *importer) again(err error, path, host string) error {
	if err != nil {
		return err
	}
	return im.importFile(path, host)
}

// readNew reads what the file holds past the stored offset (all of it when it was rewritten), then copies those bytes
// to the raw folder and stores the new offset.
func (im *importer) readNew(tx *sql.Tx, host, path string, st os.FileInfo, row transcriptRow) error {
	open := os.Open
	if host == "claude-code" { // a link swapped in after importFile looked is refused too (advise trace-293a)
		open = openNoLink
	}
	f, err := open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if host == "claude-code" && len(im.logs) > 0 { // the open handle's identity: no extra open (advise trace-258-g)
		fst, err := f.Stat()
		if err != nil { // unverified, so neither read nor copied (review trace-189c48083f8f-d84c75ffaf0a)
			return err
		}
		if slices.ContainsFunc(im.logs, func(l os.FileInfo) bool { return os.SameFile(l, fst) }) {
			return errPromptLog
		}
	}
	gz := strings.HasSuffix(path, ".gz")
	s, changed := row.start(f, st.Size(), gz)
	if !changed {
		if row.copyUnknown() && im.copies(row, path, span{restart: true}) { // nothing new to read, but the copy is rebuilt (SPEC I7a)
			s.end = s.from
			return im.record(tx, f, st, row, s, 0)
		}
		return nil
	}
	r, err := readerAt(f, path, s.from, gz)
	if err != nil {
		return err
	}
	bad, end, err := im.readFile(tx, host, r, path, s.from, row.id)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	s.end = end
	if gz {
		s.end = st.Size()
	}
	return im.record(tx, f, st, row, s, bad)
}

// copyRaw appends the span of src just read to its raw copy archived, through the raw folder's root, and returns the
// copy's new length. src is the transcript as the import opened it, not its path opened again (review 165f8474).
func (im *importer) copyRaw(archived string, src *os.File, s span, size int64, keep func([]byte) []byte) (int64, error) {
	if err := linkBelow(im.archiveDir, archived); err != nil {
		return 0, err
	}
	raw, err := im.rawRoot()
	if err != nil {
		return 0, err
	}
	rel, err := rawRel(im.archiveDir, archived)
	if err != nil {
		return 0, err
	}
	return archiveFrom(raw, rel, src, s, size, keep)
}

// copySpan copies the span just read to the row's raw copy and returns where the copy is and its length ("" when
// nothing was copied).
func (im *importer) copySpan(tx *sql.Tx, f *os.File, row transcriptRow, s span) (string, int64, error) {
	archBytes, c := copyStart(row, s)
	if !im.copies(row, f.Name(), c) {
		// a rewrite, or bytes read past a copy, not copied: the copy no longer matches the file, so the next import that
		// copies sets it aside and copies the file whole, not over or after a gap (tasks 265, 322); a file with no copy
		// keeps 0: copyUnknown makes its first copy whole
		kept := row.archBytes
		if (s.restart || c.end > c.from) && (kept != 0 || row.archived) {
			kept = -1
		}
		return "", kept, nil
	}
	// a rewrite sets the old copy aside before a whole new line (SPEC I7)
	archived, fresh, err := im.ownPlace(tx, row, im.dest(row, f.Name()))
	if err != nil {
		return "", 0, err
	}
	if fresh { // a place of its own: the file copied there whole
		c, archBytes = span{from: 0, end: s.end, restart: true}, 0
	}
	archBytes, err = im.copyRaw(archived, f, c, archBytes, im.keepLine(row.host))
	return archived, archBytes, err
}

// copyStart is the copy's recorded length and the span to copy: a copy of unknown length is set aside whole, then the
// file copied from byte 0, read or not (SPEC I7a; advise trace-258-d).
func copyStart(row transcriptRow, s span) (int64, span) {
	archBytes := row.archBytes
	if row.copyUnknown() {
		archBytes = -1 // copied whole (SPEC I7a, task 322)
	}
	if archBytes < 0 {
		return archBytes, span{from: 0, end: s.end, restart: true}
	}
	return archBytes, s
}

// copies says c is copied: it holds bytes or starts the copy over, and the file has a raw copy.
func (im *importer) copies(row transcriptRow, path string, c span) bool {
	return (c.end > c.from || c.restart) && im.archiveDir != "" && !im.unfiltered(row.host, path)
}

// record copies the span just read to the raw folder and stores how far the file has been read.
func (im *importer) record(tx *sql.Tx, f *os.File, st os.FileInfo, row transcriptRow, s span, bad int) error {
	archived, archBytes, err := im.copySpan(tx, f, row, s)
	if err != nil {
		return err
	}
	// a read from the start counts the file's broken lines anew, not on top of the last count (review 96faaf38030ae460);
	// a prompt log counts none, so a read as one leaves the count, unless a rewrite replaced the lines it counted
	// (reviews eba6b0e4a9a7b6e0, trace-c00dc88c80bd-15942ce15c09); read, it keeps no scope mark the Codex reader left
	// on its row (review b271325760b7554e)
	_, err = tx.Exec("update source_file set size = ?, mtime = ?, read_to_byte = ?, tail_sha = ?, bad_lines = case when ? = 'prompt-log' then case when ? then 0 else bad_lines end when ? = 0 then ? else bad_lines + ? end, archived_as = coalesce(nullif(?, ''), archived_as), archive_bytes = ?, last_error = null, skipped = null, read_as = ? where id = ?",
		st.Size(), st.ModTime().UTC().Format(time.RFC3339), s.end, tailHash(f, s.end), row.host, s.restart, s.from, bad, bad, archived, archBytes, row.host, row.id)
	if err == nil && row.canonical && row.defaultLog && archived != "" && s.end > 0 {
		// pinned with what it copied, also when its first line was finished after place looked (review 2495248f7a129255)
		_, err = tx.Exec("update source_file set default_log = 1 where id = ?", row.id)
	}
	return err
}

// transcriptRow is what the store remembers of a transcript or prompt-log file.
type transcriptRow struct {
	id, from, archBytes int64
	tailSha             sql.NullString
	archived            bool   // a raw copy was recorded: with archBytes 0, its length is unknown (SPEC I7a)
	archivedAs          string // where, as recorded
	host                string // what this import reads it as: claude-code or prompt-log
	canonical           bool   // a prompt log that copies to .claude/history.jsonl.gz (place, task 289)
	defaultLog          bool   // the default prompt log: pinned once a line of it is copied there
	otherRole           bool   // last read as the other role: parsed again from byte 0 (task 290)
}

// copyUnknown says the store does not know the length of the file's raw copy (SPEC I7a): -1, or 0 with a copy recorded,
// or 0 with none though the file was read (an import with no raw folder): a first copy is the whole file (task 322).
func (row transcriptRow) copyUnknown() bool {
	return row.archBytes < 0 || row.archBytes == 0 && (row.archived || row.from > 0)
}

// span is the part of a file one import reads: from the stored offset, or from 0 when the file was rewritten, to end.
type span struct {
	from, end int64
	restart   bool
}

// start is the span to read and whether the file holds anything new.
func (row transcriptRow) start(f *os.File, size int64, gz bool) (span, bool) {
	if row.rewritten(f, size, gz) {
		return span{restart: true}, true // uuids keep the re-read idempotent
	}
	if row.otherRole { // parsed from the start, the stored offset kept for the rewrite check above (review 11042a0ffff09312)
		return span{from: 0}, size > 0
	}
	return span{from: row.from}, size != row.from
}

func loadTranscriptRow(tx *sql.Tx, host, path string) (transcriptRow, error) {
	var row transcriptRow
	if _, err := tx.Exec("insert or ignore into source_file(host, path) values (?, ?)", host, path); err != nil {
		return row, err
	}
	if err := reviveSpelling(tx, path); err != nil {
		return row, err
	}
	var archivedAs sql.NullString
	var readAs string
	err := tx.QueryRow("select id, read_to_byte, tail_sha, archive_bytes, archived_as, coalesce(read_as, host) from source_file where path = ?", path).Scan(&row.id, &row.from, &row.tailSha, &row.archBytes, &archivedAs, &readAs)
	// read before as the other role: what that role skipped was never parsed as this one, so it is read again from its
	// start (task 290, advise trace-290a); the events keyed by uuid or by prompt are not stored twice
	row.otherRole = err == nil && readAs != host
	row.archived, row.archivedAs = archivedAs.Valid, archivedAs.String
	row.host = host // what this import reads it as, not what an older one stored (review 1b1a1536e5d74b79)
	return row, err
}

// place decides, in the import's transaction, whether a prompt log named history.jsonl copies to the canonical place,
// .claude/history.jsonl.gz (task 289, advise trace-289a..d). A log takes it when no other file is recorded there (the
// first writer, so a single log never moves); the default log also takes it from holders that are not pinned, once,
// and is then pinned (default_log), so a second profile's default never takes it: copies stay put across
// CLAUDE_CONFIG_DIR changes. A displaced holder loses its claim and is copied again where it now goes, and the default
// starts its copy over, so the copy they shared is set aside whole, never cut. Any file recorded at the place that
// now goes elsewhere (a log, a transcript of a project folder named .claude) makes every other file recorded there
// start over too, for the same reason.
func (im *importer) place(tx *sql.Tx, row *transcriptRow, path string) (displaced bool, err error) {
	if im.archiveDir == "" || im.unfiltered(row.host, path) {
		return false, nil
	}
	// the default log under another spelling of its name (History.jsonl where case folds) is still the default
	// (publish review trace-7370977acc62-0168aaede6d4)
	// and a log pinned at the place keeps it, whatever the default now is (review 0789ad4d499d2d48)
	pinnedHere, err := im.pinnedHere(tx, *row)
	if err != nil {
		return false, err
	}
	if def := row.host == "prompt-log" && im.isDefaultLog(path); row.host == "prompt-log" && (filepath.Base(path) == "history.jsonl" || def || pinnedHere) {
		holders, pinned, err := im.holders(tx, row.id)
		if err != nil {
			return false, err
		}
		if len(holders) > 0 && def && !pinned && hasBytes(path) { // an empty default waits for a prompt (review 9189db6d8a106ec9)
			// the holders lose their claim and start over; the default too, pinned: the caller commits this first
			for _, id := range holders {
				if _, err := tx.Exec("update source_file set archived_as = null, archive_bytes = -1 where id = ?", id); err != nil {
					return false, err
				}
			}
			// the place recorded as the default's now, so a takeover cut short leaves it held (review f7cb5f09d9365bda)
			_, err := tx.Exec("update source_file set archived_as = ?, archive_bytes = -1, default_log = 1 where id = ?",
				archivePath(im.archiveDir, "", path, true, true), row.id)
			return err == nil, err
		}
		row.canonical, row.defaultLog = len(holders) == 0, def
		// pinned here only when its copy is already there with something read; a new copy is pinned by record, once a
		// line is copied (publish review trace-7370977acc62-2266ff88ae1d, review 1b148eb52d4557dc)
		if row.canonical && def && row.archived && im.atCanonical(row.archivedAs) && row.from > 0 {
			if _, err := tx.Exec("update source_file set default_log = 1 where id = ?", row.id); err != nil {
				return false, err
			}
		}
	}
	if row.archived && !row.canonical && im.atCanonical(row.archivedAs) {
		holders, _, err := im.holders(tx, row.id)
		for _, id := range holders {
			if err == nil {
				_, err = tx.Exec("update source_file set archive_bytes = -1 where id = ?", id)
			}
		}
		return false, err
	}
	return false, nil
}

// pinnedHere says the row is recorded at the canonical place and pinned there.
// A lookup that fails is an error, not "unpinned" (review 11f79f213c966f3e).
func (im *importer) pinnedHere(tx *sql.Tx, row transcriptRow) (bool, error) {
	if !row.archived || !im.atCanonical(row.archivedAs) {
		return false, nil
	}
	var pin int64
	err := tx.QueryRow("select default_log from source_file where id = ?", row.id).Scan(&pin)
	return err == nil && pin == 1, err
}

// hasBytesSeen replaces hasBytes in a test that plays a line finished after the look.
var hasBytesSeen func(string) bool

// hasBytes says the file at path holds a whole line, so something the import can store (review ac05bbd0c11ae931).
func hasBytes(path string) bool {
	if hasBytesSeen != nil {
		return hasBytesSeen(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for { // a long first line is scanned in pieces, never held whole
		if _, err := r.ReadSlice('\n'); !errors.Is(err, bufio.ErrBufferFull) {
			return err == nil
		}
	}
}

// holders is the files other than id recorded at the canonical place, and whether one of them is pinned.
func (im *importer) holders(tx *sql.Tx, id int64) (ids []int64, pinned bool, err error) {
	rows, err := tx.Query("select id, archived_as, default_log from source_file where id != ? and archived_as is not null and "+holdsCopy, id)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var other, pin int64
		var at string
		if err := rows.Scan(&other, &at, &pin); err != nil {
			return nil, false, err
		}
		if im.atCanonical(at) {
			ids, pinned = append(ids, other), pinned || pin == 1
		}
	}
	return ids, pinned, rows.Err()
}

// atCanonical says a recorded copy is the canonical place: inside this raw folder exactly, elsewhere (a raw folder
// moved) by its end, which a project folder named .claude's copy under .claude/projects does not count as. Without
// case: on Windows and macOS a copy recorded at .CLAUDE/History.jsonl.gz is the same file (review d640cc9ac69df823).
func (im *importer) atCanonical(at string) bool {
	if rel, err := filepath.Rel(im.archiveDir, at); err == nil && !upward(rel) {
		return strings.EqualFold(filepath.ToSlash(rel), ".claude/history.jsonl.gz")
	}
	s := strings.ToLower("/" + filepath.ToSlash(at))
	return strings.HasSuffix(s, "/.claude/history.jsonl.gz") && !strings.HasSuffix(s, "/.claude/projects/.claude/history.jsonl.gz")
}

// upward says a relative path leaves its base: ".." or a first ".." folder, not a name like "..work".
func upward(rel string) bool { return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) }

// isDefaultLog says path is the default prompt log: by its spelling, or by the file itself (two spellings of it).
func (im *importer) isDefaultLog(path string) bool {
	if im.defaultLog == "" || path == im.defaultLog {
		return im.defaultLog != ""
	}
	a, err := os.Stat(path)
	b, err2 := os.Stat(im.defaultLog)
	return err == nil && err2 == nil && os.SameFile(a, b)
}

// moved says the file's raw copy must be made again, from byte 0, where it now goes (task 264, advise trace-264): the
// store recorded it elsewhere, or a prompt log by another name was read but never copied, as no import before 264
// copied one under a scope. Checked before the file is read, so a file with nothing new is copied too.
func (im *importer) moved(row transcriptRow, path string) bool {
	if im.archiveDir == "" || im.unfiltered(row.host, path) {
		return false
	}
	if row.archived { // its place inside raw/: a home moved or restored elsewhere records another raw folder
		return !im.samePlace(row.archivedAs, im.dest(row, path))
	}
	// any prompt log read but never copied (an import without a raw folder, or before 264) is copied whole: its earlier
	// prompts would be missing from restore otherwise (review 48ead7cd08dda6b2)
	return row.host == "prompt-log" && row.from > 0
}

// samePlace says a recorded copy (or folder) is place inside this raw folder: exactly, or, recorded under another raw
// folder (moved, restored), by its end (review ac05bbd0c11ae931). A place outside the raw folder is taken as the same.
// Where names fold case, in any ASCII case (review 7103f87294f01911).
func (im *importer) samePlace(recorded, place string) bool {
	rel, err := filepath.Rel(im.archiveDir, place)
	if err != nil {
		return true
	}
	if was, werr := filepath.Rel(im.archiveDir, recorded); werr == nil && !upward(was) {
		return foldName(filepath.ToSlash(was)) == foldName(filepath.ToSlash(rel))
	}
	return strings.HasSuffix(foldName("/"+filepath.ToSlash(recorded)), foldName("/"+filepath.ToSlash(rel)))
}

var (
	aliasCopy  = regexp.MustCompile(`(\.alias-\d+)?\.gz$`)               // a copy's own place: <place>.alias-<n>.gz (ownPlace)
	hashedCopy = regexp.MustCompile(`^[0-9a-f]{16}(\.alias-\d+)?\.gz$`) // a prompt log's copy by another name (archivePath)
)

// dest is where row's copy goes (task 262, advise trace-262c..e): the place archivePath gives path, or the place of its
// own a row recorded and keeps: an alias of that place (ownPlace), or a prompt log's hashed place, whose hash may be
// of a spelling older than the path now resolved, so the path's new name starts no second copy.
func (im *importer) dest(row transcriptRow, path string) string {
	log := row.host == "prompt-log"
	place := archivePath(im.archiveDir, im.projects, path, log, row.canonical)
	if !row.archived {
		return place
	}
	kept, dir := filepath.Base(row.archivedAs), filepath.Dir(place)
	if log && !row.canonical && hashedCopy.MatchString(kept) && filepath.Base(filepath.Dir(row.archivedAs)) == promptLogsDir {
		return filepath.Join(dir, kept)
	}
	if aliasCopy.ReplaceAllString(kept, "") == aliasCopy.ReplaceAllString(filepath.Base(place), "") && im.samePlace(filepath.Dir(row.archivedAs), dir) {
		return filepath.Join(dir, kept)
	}
	return place
}

// ownPlace is where row's copy is written (invariant O1, task 262, advise trace-262c..e): one copy, one owner, so no
// row ever cuts to its length bytes another appended. The place dest gives, unless another row not skipped records it;
// then the first alias of it no row records, skipped ones included, and no file holds (O2): fresh says the file is
// copied there whole. The canonical prompt log's place is place()'s to give.
func (im *importer) ownPlace(tx *sql.Tx, row transcriptRow, place string) (string, bool, error) {
	if row.canonical {
		return place, false, nil
	}
	if held, err := im.recorded(tx, row.id, place, true); err != nil || !held {
		return place, false, err
	}
	if err := im.unknownLength(tx, row.id, place); err != nil {
		return "", false, err
	}
	alias, err := im.freeAlias(tx, row.id, place)
	return alias, err == nil, err
}

// unknownLength marks the rows left on a copy another row leaves (an older build's bug) whose recorded length is not
// the copy's: an append cuts a copy to its writer's length, so each sets it aside whole at its next write instead
// (archive_bytes -1, SPEC I7a; review 810b1ec2dd488d57). A copy whose size cannot be read marks them all.
func (im *importer) unknownLength(tx *sql.Tx, self int64, place string) error {
	owners, err := im.owners(tx, self, place, true)
	if err != nil {
		return err
	}
	size := int64(-1)
	if raw, err := im.rawRoot(); err == nil {
		if rel, err := rawRel(im.archiveDir, place); err == nil {
			if st, err := raw.Lstat(rel); err == nil {
				size = st.Size()
			}
		}
	}
	for _, o := range owners {
		if o.length == size {
			continue
		}
		if _, err := tx.Exec("update source_file set archive_bytes = -1 where id = ?", o.id); err != nil {
			return err
		}
	}
	return nil
}

// freeAlias is the first <place>.alias-<n>.gz no row but self records, skipped ones included, and no file holds (O2).
func (im *importer) freeAlias(tx *sql.Tx, self int64, place string) (string, error) {
	raw, err := im.rawRoot()
	if err != nil {
		return "", err
	}
	stem := aliasCopy.ReplaceAllString(place, "")
	for n := 1; ; n++ {
		alias := fmt.Sprintf("%s.alias-%d.gz", stem, n)
		if free, err := im.aliasFree(tx, raw, self, alias); err != nil || free {
			return alias, err
		}
	}
}

// aliasFree says no row but self records alias and no file holds it.
func (im *importer) aliasFree(tx *sql.Tx, raw *os.Root, self int64, alias string) (bool, error) {
	if held, err := im.recorded(tx, self, alias, false); err != nil || held {
		return false, err
	}
	rel, err := rawRel(im.archiveDir, alias)
	if err != nil {
		return false, err
	}
	_, err = raw.Lstat(rel)
	if os.IsNotExist(err) {
		return true, nil
	}
	return false, err
}

// recorded says a row other than self records place as its copy; live counts only the rows not skipped.
func (im *importer) recorded(tx *sql.Tx, self int64, place string, live bool) (bool, error) {
	owners, err := im.owners(tx, self, place, live)
	return len(owners) > 0, err
}

// copyOwner is a row recording a copy, and the length it recorded.
type copyOwner struct{ id, length int64 }

// owners are the rows but self whose copy is place. Found by the copy's file name through the index (ownersQuery), as
// it runs at every copy written, then told by samePlace, the one rule of what a place is: a copy inside this raw
// folder exactly, one recorded under another raw folder by its end (review b3961f346937d160).
func (im *importer) owners(tx *sql.Tx, self int64, place string, live bool) ([]copyOwner, error) {
	rows, err := tx.Query(ownersQuery(live), foldName(filepath.Base(place)), self)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []copyOwner
	for rows.Next() {
		var o copyOwner
		var at string
		if err := rows.Scan(&o.id, &at, &o.length); err != nil {
			return nil, err
		}
		if im.samePlace(at, place) {
			out = append(out, o)
		}
	}
	return out, rows.Err()
}

// ownersQuery lists the rows but one whose copy has a file name: through the index source_file_copy, or its folded
// twin where names fold case; live, only rows not skipped.
func ownersQuery(live bool) string {
	name := copyFileName
	if foldsCase {
		name = "lower(" + name + ")"
	}
	q := "select id, archived_as, coalesce(archive_bytes, 0) from source_file where " + name + " = ? and id <> ?"
	if live {
		q += " and " + holdsCopy
	}
	return q
}

// foldsCase says this system's file names ignore case: acme and ACME are one copy (review 7103f87294f01911). ASCII only,
// as SQLite's lower() folds; a name differing in another letter's case alone is a limit (SPEC I7d).
var foldsCase = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

// foldName is a name as this system compares it: ASCII case folded where names fold case.
func foldName(s string) string {
	if !foldsCase {
		return s
	}
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// rewritten says the file must be read again from its start. Claude Code rewrites transcripts in place (compaction
// temp-file swap #81843, Remote Control resume #104123), so a file that did not shrink can still be a different
// file: the bytes before the offset are checked. A raw copy (.gz, `trace restore`) cannot be read from a byte offset
// inside its compressed stream: when its size changed it is read whole again; read_to_byte stores its compressed size.
func (row transcriptRow) rewritten(f *os.File, size int64, gz bool) bool {
	if size < row.from || (row.tailSha.Valid && tailHash(f, row.from) != row.tailSha.String) {
		return true
	}
	return gz && size != row.from
}

// readerAt reads f from the byte offset from; a raw copy is read through gzip, multistream since the archive
// appends one member per import.
func readerAt(f *os.File, path string, from int64, gz bool) (io.Reader, error) {
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, err
	}
	if !gz {
		return f, nil
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cutTail{zr}, nil
}

// readFile reads a prompt log or a transcript, by host.
func (im *importer) readFile(tx *sql.Tx, host string, r io.Reader, path string, from, fileID int64) (bad int, end int64, err error) {
	if host == "prompt-log" {
		end, err = im.readHistory(tx, r, from, fileID)
		return 0, end, err
	}
	return im.readTranscript(tx, r, path, from, fileID)
}

// cutTail ends a raw copy at a member cut short (a run killed mid-archive, which the next archive run trims):
// what came before it is read, the half member is not.
type cutTail struct{ r io.Reader }

func (c cutTail) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return n, err
}

// tailHash hashes up to 4 KB ending at offset, enough to tell a rewritten file from the one read before.
func tailHash(f *os.File, offset int64) string {
	start := max(offset-4096, 0)
	buf := make([]byte, offset-start)
	if _, err := f.ReadAt(buf, start); err != nil {
		return ""
	}
	h := sha256.Sum256(buf)
	return hex.EncodeToString(h[:])
}

var recordStart = regexp.MustCompile(`\{"(?:parentUuid|type)":`)

// atRecordStart says b opens at a record start, recordStart's bytes.
func atRecordStart(b []byte) bool {
	return bytes.HasPrefix(b, []byte(`{"type":`)) || bytes.HasPrefix(b, []byte(`{"parentUuid":`))
}

// inertRow says r, decoded from v, is one the store reads nothing from: empty (a null too) and naming no type or parent.
func inertRow(r *row, v []byte) bool { return reflect.ValueOf(*r).IsZero() && !hasTypeKey(v) }

// hasTypeKey says the object v names a type, even null or empty, as keepRecord reads it (review 9a4dc19a1bfe44d0), or
// a parent, recordStart's other key (review 174371b003a0f198).
func hasTypeKey(v []byte) bool {
	var k struct {
		Type       json.RawMessage
		ParentUUID json.RawMessage `json:"parentUuid"`
	}
	return json.Unmarshal(v, &k) == nil && (len(k.Type) > 0 || len(k.ParentUUID) > 0)
}
// records returns the JSON records in one line, as recordSpans reads them.
func records(line []byte) ([]row, int) {
	rows, _, bad := recordSpans(line)
	return rows, bad
}

// recordSpan is one JSON value of a line and where its bytes are: a record (row, its index among the walk's rows), or,
// with row -1, a whole value whose fields do not fit one, which the store skips and the copy judges as a value (no row
// for it: a line of millions of such values stays small, review 37d7506cdb1c0b54); recovered when read after a cut.
// Rows are held once, in the walk's slice, which records returns as it is (review 3bc8bf04a63dedea, advise
// trace-291e).
type recordSpan struct {
	at, n, row           int
	recovered, guardOnly bool // guardOnly: only the key check reads it; the copy leaves it out
}

// recordSpans returns the records in one line and the JSON values with their places: the one walk the store, mend and
// the raw copy share, so the copy keeps what the store reads (task 291, advises trace-291a, 291b).
func recordSpans(line []byte) ([]row, []recordSpan, int) {
	return walkRecords(line, newDecodeBudget(line), false)
}

// earlierRecords are the records the walk before task 291 read from a line: a mistyped value was a cut, recovery went
// on inside it, and no prompt-key guard held. Only mend reads it, to find an event an earlier version stored that the
// walk now leaves (review c0bafc21e1661dec); mend still checks the event against the stored one.
func earlierRecords(line []byte) []row {
	rows, _, _ := walkRecords(line, newDecodeBudget(line), true)
	return rows
}

// walkRecords is recordSpans under budget g. Claude Code sometimes splices two records onto one line or cuts one short
// (#81843): decode one value at a time; after a cut (a syntax error), resume at the next record start, so starts are
// tried left to right and an outer record before the blocks nested in it. A whole value that fails only on a field's
// type is read past whole: what it nests is its content, never a spliced record (advise trace-291b). Past a cut a
// record may be an object nested in a cut prompt: when the bytes no value covers name a prompt's key, the values read
// after the cut are left out, by the store, mend and the copy alike (task 264's guard; a genuine record on such a
// line is lost, the conservative choice). No key of a value tells a spliced record from a block nested in a cut one,
// so every other value after a cut is read, as before task 291: a nested block may read as a record (advise
// trace-291d).
// earlier reads as the walk before task 291 did (earlierRecords).
func walkRecords(line []byte, g *decodeBudget, earlier bool) (rows []row, out []recordSpan, bad int) {
	var r row
	if json.Unmarshal(line, &r) == nil {
		if inertRow(&r, line) { // a null or an empty row: no row; the copy judges it (advise trace-291j)
			return nil, []recordSpan{{n: len(line), row: -1}}, 0
		}
		return []row{r}, []recordSpan{{n: len(line)}}, 0
	}
	start, cutAt, whole := 0, -1, 0 // cutAt: where the line's first cut starts; before it every value is whole, whole rows
	past := false                   // past a mistyped value, until a value at a record start
	for {
		rest := bytes.TrimLeft(line[start:], " \t\r\n")
		if len(rest) == 0 {
			break
		}
		start = len(line) - len(rest)
		var r row
		n, err := g.decode(rest, &r)
		// a null or an empty row is one the store reads nothing from: no row (reviews f1600f64c7b41b82, publish review
		// trace-cbe86841b13e-a52f2c527715). Past a mistyped value the walk reads as the walk before 291 did past a cut:
		// only a value at a record start (recordStart's bytes), which opens the rest of the line; anything else there
		// makes no row (advise trace-291j)
		inert := err == nil && inertRow(&r, rest[:n])
		if err == nil && (inert || past && !atRecordStart(rest)) {
			// a prompt keeps its place for the key check (review 7a6afdd789721c73); the copy judges it only when the store
			// reads nothing from it anyway (inert), so restore reads no more than the import (publish review
			// trace-cbe86841b13e-16e7917e4691)
			if rest[0] == '{' && promptMark(rest[:n]) {
				out = append(out, recordSpan{at: start, n: n, row: -1, recovered: cutAt >= 0, guardOnly: !inert})
			}
			start += n
			continue
		}
		if err == nil {
			past = false
			out = append(out, recordSpan{at: start, n: n, row: len(rows), recovered: cutAt >= 0})
			rows = append(rows, r)
			start += n
			continue
		}
		bad++
		var te *json.UnmarshalTypeError
		// the decoder scans the whole value before filling r: n is its end. Any value (review 6cbcfa86bc5e8de3) but a
		// string followed by a colon, which is a key (review fb7436dcd9952e16): that is a cut the key check reads
		if !earlier && errors.As(err, &te) && !(rest[0] == '"' && bytes.HasPrefix(bytes.TrimLeft(rest[n:], " \t\r\n"), []byte(":"))) {
			// an object keeps its place for the key check only: the store reads no row of it, so the copy leaves it out
			// and restore never walks past a mistyped value (advise trace-291j); no span for another value, so a line of
			// millions of them holds no memory for them, and its bytes stay in what the key check reads, failing closed
			// (reviews 37d7506cdb1c0b54, 52cc544f0342d3a3)
			if rest[0] == '{' {
				out = append(out, recordSpan{at: start, n: n, row: -1, recovered: cutAt >= 0, guardOnly: true})
			}
			start, past = start+n, true
			continue
		}
		if cutAt < 0 {
			cutAt, whole = start, len(rows)
		}
		if g.exhausted() { // the rest of the line is one bad piece: recovery has spent its budget
			break
		}
		next := recordStart.FindIndex(line[start+1:])
		if next == nil {
			break
		}
		start += 1 + next[0]
	}
	// from the byte before the cut: a key's opening quote may close the string read whole before it (publish review
	// trace-cbe86841b13e-b907376ce57f)
	if cutAt >= 0 && !earlier && promptKeyOutside(line, out, max(cutAt-1, 0)) {
		out = slices.DeleteFunc(out, func(s recordSpan) bool { return s.recovered })
		rows = rows[:whole] // every value after the first cut is recovered: the recovered rows are the last ones
	}
	return rows, out, bad
}

// promptKeyOutside says the bytes of line no record in spans covers name a prompt's key (promptMark).
// Only from the line's first cut on: everything before it is whole values, an array too (review 21bf6584a9258cb4).
func promptKeyOutside(line []byte, spans []recordSpan, from int) bool {
	at := from
	for _, s := range spans {
		if s.at < at {
			continue
		}
		if promptMark(line[at:s.at]) {
			return true
		}
		at = s.at + s.n
	}
	return promptMark(line[at:])
}

// promptMark says b names a prompt's key: promptMarks over b with \u escapes spelled out (review f30d2b126689c9e1) and
// folded as the decoder matches field names (any case, ſ as s, the Kelvin sign as k). An escaped backslash before \u
// only reads fail closed.
func promptMark(b []byte) bool {
	folded := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		if r == '\\' && i+6 <= len(b) && b[i+1] == 'u' {
			if u, err := strconv.ParseUint(string(b[i+2:i+6]), 16, 32); err == nil {
				r, n = rune(u), 6
			}
		}
		if r = unicode.ToLower(r); r == 'ſ' {
			r = 's'
		}
		folded = utf8.AppendRune(folded, r)
		i += n
	}
	return promptMarks.Match(folded)
}

// decodeBudget is a line's decode budget: the bytes all decoding on one broken line may read, 4 times the line plus
// 1 MiB, so any line, however it is broken, costs a bounded multiple of its length; deep unclosed or broken records
// otherwise made every recovery try read to the line's end (reviews a13cc6f9e1d73ae8, 347de4b8539a13ca, advise
// trace-264n, trace-264o). A real splice of a few records never comes near it; past it recovery on that line stops:
// recordSpans counts the rest as one bad piece, for the store and the copy alike.
type decodeBudget struct{ left int }

func newDecodeBudget(line []byte) *decodeBudget { return &decodeBudget{left: 4*len(line) + 1<<20} }

// decode reads the value rest starts with into v, from no more bytes than the budget has left, and charges what the
// decoder read: up to the end of the value (a type error included), up to a syntax error, or all it was given.
func (g *decodeBudget) decode(rest []byte, v any) (int, error) {
	in := rest[:min(len(rest), max(g.left, 0))]
	dec := json.NewDecoder(bytes.NewReader(in))
	err := dec.Decode(v)
	read := int(dec.InputOffset())
	var se *json.SyntaxError
	switch {
	case read > 0:
	case errors.As(err, &se) && se.Offset > 0:
		read = int(se.Offset)
	default:
		read = len(in)
	}
	g.left -= max(read, 1)
	if err != nil && len(in) < len(rest) && (errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)) {
		g.left = 0 // it failed for want of budget, not of the line: spent
	}
	return read, err
}

func (g *decodeBudget) exhausted() bool { return g.left <= 0 }

// promptMarks finds, in folded text, a prompt's key, quoted and followed by a colon, at any depth. Fail closed: a
// mention is enough.
var promptMarks = regexp.MustCompile(`"(?:display|project|pastedcontents)"\s*:`)

// lines yields complete lines from r starting at offset; a last line without a newline is still being
// written and is left for the next run.
func lines(r io.Reader, offset int64, fn func(line []byte, at int64) error) (int64, error) {
	br := bufio.NewReader(r)
	pos := offset
	for {
		b, err := br.ReadBytes('\n')
		if err == io.EOF {
			return pos, nil
		}
		if err != nil {
			return pos, err
		}
		if err := fn(b, pos); err != nil {
			return pos, err
		}
		pos += int64(len(b))
	}
}

type sessionState struct {
	id         string
	seq        int
	compaction int
	known      bool
}

// transcriptRead is one pass over a Claude Code transcript: the session it belongs to and what the rows read so far
// say about it.
type transcriptRead struct {
	im                                       *importer
	tx                                       *sql.Tx
	sid, role, parent, excluded              string
	sub                                      bool
	from, fileID                             int64
	ss                                       sessionState
	toolNames                                map[string]string
	boundaries                               map[string]bool
	lastBranch, lastVersion, firstTs, lastTs string
	title, model                             string
	customTitle                              bool
	agentType                                sql.NullString // a new subagent's, from its .meta.json
}

func (im *importer) readTranscript(tx *sql.Tx, f io.Reader, path string, from, fileID int64) (int, int64, error) {
	t := im.newTranscriptRead(tx, path, from, fileID)
	bad := 0
	end, err := lines(f, from, func(line []byte, at int64) error {
		rs, b := records(line)
		bad += b // unrecoverable pieces are counted; the raw copy still has their bytes
		for i := range rs {
			if err := t.row(&rs[i], at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return bad, end, err
	}
	return bad, end, t.finish()
}

// newTranscriptRead starts a pass over the transcript at path, read from the byte offset from, with what the store
// already holds of its session.
func (im *importer) newTranscriptRead(tx *sql.Tx, path string, from, fileID int64) *transcriptRead {
	t := &transcriptRead{im: im, tx: tx, from: from, fileID: fileID, toolNames: map[string]string{}, boundaries: map[string]bool{}}
	t.sid, t.role, t.parent, t.excluded = sessionFor(path)
	t.sub = t.role == "subagent"
	t.ss = sessionState{id: t.sid}
	tx.QueryRow("select coalesce(max(seq), 0) from event where session_id = ?", t.sid).Scan(&t.ss.seq)
	var comp sql.NullInt64
	if tx.QueryRow("select compactions from session where id = ?", t.sid).Scan(&comp) == nil {
		t.ss.known, t.ss.compaction = true, int(comp.Int64)
	}
	if t.sub && !t.ss.known {
		t.agentType = agentTypeOf(path)
	}
	if from == 0 {
		t.ss.compaction = 0 // a full re-read counts compactions again from the start
	}
	return t
}

// agentTypeOf is the agent type a subagent's .meta.json names; not valid when the file cannot be read.
func agentTypeOf(path string) sql.NullString {
	b, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json")
	if err != nil {
		return sql.NullString{}
	}
	var m struct {
		AgentType string `json:"agentType"`
	}
	json.Unmarshal(b, &m)
	return sql.NullString{String: m.AgentType, Valid: true}
}

// row reads one transcript row into the session and its events.
func (t *transcriptRead) row(r *row, at int64) error {
	t.note(r)
	if err := t.ensureSession(r); err != nil {
		return err
	}
	p := parseRow(r, t.sub)
	if err := t.names(r, p); err != nil {
		return err
	}
	t.countBoundary(r, p)
	if r.UUID == "" || r.Timestamp == "" || !t.ss.known {
		return nil
	}
	return t.store(r, p.events, at)
}

// countBoundary counts a compaction boundary. Compaction replays old rows with their uuids (#92089): each counts once.
func (t *transcriptRead) countBoundary(r *row, p parsed) {
	if p.compacted && !t.boundaries[r.UUID] && (t.from == 0 || !seen(t.tx, r.UUID+":0")) {
		t.boundaries[r.UUID] = true
		t.ss.compaction++
	}
}

// store inserts a row's events in order, each keyed by the row's uuid and its place in the row.
func (t *transcriptRead) store(r *row, events []ev, at int64) error {
	for i, e := range events {
		t.resolveTool(&e)
		t.ss.seq++
		if err := t.im.insertEvent(t.tx, fmt.Sprintf("%s:%d", r.UUID, i), t.sid, t.ss.seq, r.Timestamp, r.GitBranch, t.ss.compaction, t.fileID, at, e); err != nil {
			return err
		}
	}
	return nil
}

// note keeps what the session's record takes from its rows: first and last time, branch, version, model.
func (t *transcriptRead) note(r *row) {
	if r.Timestamp != "" {
		if t.firstTs == "" {
			t.firstTs = r.Timestamp
		}
		t.lastTs = r.Timestamp
	}
	if r.GitBranch != "" {
		t.lastBranch = r.GitBranch
	}
	if r.Version != "" {
		t.lastVersion = r.Version
	}
	if r.Message != nil && r.Message.Model != "" && r.Message.Model != "<synthetic>" {
		t.model = r.Message.Model
	}
}

// ensureSession stores the session at its first event row (one with a uuid: SPEC I15), with the role its folder gives
// it; a time-only row before it, such as claude -p's queue-operation, carries no folder or entrypoint.
func (t *transcriptRead) ensureSession(r *row) error {
	if t.ss.known || r.Timestamp == "" || r.UUID == "" {
		return nil
	}
	wrole := t.role
	if !t.sub {
		wrole = roleFor(r.Cwd, t.role)
	}
	if programEntry(r.Entrypoint) && t.role != "subagent" {
		wrole = "worker"
	}
	if _, err := t.tx.Exec(`insert or ignore into session(id, host, role, parent_id, cwd, branch_first, branch_last, version_first, started_at, ended_at, excluded)
		values (?, 'claude-code', ?, nullif(?, ''), ?, ?, ?, ?, ?, ?, nullif(?, ''))`,
		t.sid, wrole, t.parent, r.Cwd, r.GitBranch, r.GitBranch, r.Version, r.Timestamp, r.Timestamp, t.excluded); err != nil {
		return err
	}
	t.ss.known = true
	return nil
}

// names keeps the session's title (a /rename beats the harness's), every name it was given, and the rule files
// the harness loaded.
func (t *transcriptRead) names(r *row, p parsed) error {
	if p.title != "" {
		p.title = redacted(p.title) // a title can hold a token pasted into it (task 210)
	}
	t.keepTitle(p)
	if p.custom && p.title != "" { // name rows carry no timestamp: the last timestamp seen dates them
		if _, err := t.tx.Exec("insert or ignore into session_name(session_id, name, first_seen) values (?, ?, nullif(?, ''))", t.sid, p.title, t.lastTs); err != nil {
			return err
		}
	}
	return t.keepLoaded(r, p)
}

// keepTitle keeps a row's title for the session unless the user already named it (/rename).
func (t *transcriptRead) keepTitle(p parsed) {
	if p.title != "" && (p.custom || !t.customTitle) {
		t.title, t.customTitle = p.title, t.customTitle || p.custom
	}
}

// keepLoaded stores each rule file text a row says the harness loaded, once.
func (t *transcriptRead) keepLoaded(r *row, p parsed) error {
	for sha, text := range p.loaded {
		if _, err := t.tx.Exec("insert or ignore into loaded_text(sha, first_seen, text) values (?, ?, ?)", sha, r.Timestamp, redacted(text)); err != nil {
			return err
		}
	}
	return nil
}

// resolveTool names the tool a result answers, from this read or the store; a relay tool's result is another
// agent's words, and a shell's result that is not an error exited 0.
func (t *transcriptRead) resolveTool(e *ev) {
	if e.kind == "tool_call" && e.toolUse != "" {
		t.toolNames[e.toolUse] = e.toolName
	}
	if e.kind != "tool_result" || e.toolUse == "" {
		return
	}
	e.toolName = t.toolNames[e.toolUse]
	if e.toolName == "" {
		t.tx.QueryRow(callNameSQL, t.sid, e.toolUse).Scan(&e.toolName) // its own session's call (SPEC I5)
	}
	if relayTool(e.toolName) { // another agent's words, never this one's (Wu 2026)
		e.speaker, e.kind = "relay", "relay"
	}
	if e.exitCode == nil && shellSucceeded(e) {
		zero := 0
		e.exitCode = &zero
	}
}

// shellSucceeded says a shell tool's result is marked not an error: it exited 0.
func shellSucceeded(e *ev) bool {
	return e.isError != nil && !*e.isError && (e.toolName == "Bash" || e.toolName == "PowerShell")
}

// callNameSQL is the tool name of a call in its own session, the latest with that id (SPEC I5, I6). It is held to
// event_call, which seeks the call id in the session and reads back from the newest: without ANALYZE's numbers SQLite
// took event_session and walked every event of a long session for each result, minutes per import; numbers from a
// nearly empty store can make it scan the table; and by the call id alone a thread reusing one id walks all its uses
// (task 139).
// transcriptEvent tells an event (e) read from a Claude Code transcript by its file (f): one stored as a transcript,
// or one stored as a prompt log and read later as a transcript (task 290); a prompt read from either (its hist: key)
// is none, and a prompt log's events always carry a key.
const transcriptEvent = `(f.host = 'claude-code' and coalesce(e.uuid, '') not like 'hist:%'
	or f.host = 'prompt-log' and e.uuid not like 'hist:%')`

const callNameSQL = "select tool_name from event indexed by event_call where session_id = ? and tool_use_id = ? and kind = 'tool_call' order by seq desc limit 1"

// finish updates the session's record with what the rows said.
func (t *transcriptRead) finish() error {
	if !t.ss.known {
		return nil
	}
	_, err := t.tx.Exec(`update session set ended_at = max(coalesce(ended_at, ''), ?), branch_last = coalesce(nullif(?, ''), branch_last),
		version_first = coalesce(version_first, nullif(?, '')), model = coalesce(nullif(?, ''), model), compactions = ?,
		title = case when ? <> '' then ? else title end,
		started_at = min(coalesce(started_at, ?), coalesce(nullif(?, ''), started_at)), agent_type = coalesce(?, agent_type),
		host = case when exists (select 1 from event e join source_file f on f.id = e.file_id where e.session_id = session.id
			and `+transcriptEvent+`) then 'claude-code' else host end where id = ?`, // prompt log first, still Claude Code's once a transcript event is stored (SPEC I21)
		t.lastTs, t.lastBranch, t.lastVersion, t.model, t.ss.compaction, t.title, t.title, t.firstTs, t.firstTs, t.agentType, t.sid)
	return err
}

func seen(tx *sql.Tx, uuid string) bool {
	var one int
	return tx.QueryRow("select 1 from event where uuid = ?", uuid).Scan(&one) == nil
}

// insertEvent stores one event with its anchors; false when the uuid was already there.
func (im *importer) insertEvent(tx *sql.Tx, uuid, sid string, seq int, ts, branch string, comp int, fileID, at int64, e ev) error {
	e = alarmOr(e) // before redaction, which must not decide whether a marker is there
	text, red := redact(e.text)
	input, red2 := redact(e.toolInput)
	red = kindsIn(red + "," + red2) // every kind removed, from the text and the input alike (SPEC P2)
	res, err := tx.Exec(`insert or ignore into event(uuid, session_id, seq, ts, speaker, kind, text, tool_name, tool_input, tool_use_id, is_error, exit_code, branch, compaction_no, loaded_sha, file_id, byte_offset, redacted, answer_format)
		values (?, ?, ?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), ?, ?, nullif(?, ''), ?, nullif(?, ''), ?, ?, nullif(?, ''), case when ? = 'answer' then 1 end)`,
		uuid, sid, seq, ts, e.speaker, e.kind, text, e.toolName, input, e.toolUse, e.isError, e.exitCode, branch, comp, e.loadedSha, fileID, at, red, e.kind)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	id, _ := res.LastInsertId()
	im.touched[sid] = struct{}{}
	if err := putAnchors(tx, id, text, e.kind, e.toolName, e.speaker); err != nil {
		return err
	}
	im.added++
	return nil
}

// putAnchors stores the anchors of event id, taken from its stored (redacted) text.
func putAnchors(tx *sql.Tx, id int64, text, kind, toolName, speaker string) error {
	for _, a := range anchors(text, kind, toolName) {
		if a.typ == "pin" && speaker != "user" {
			continue // only the user's own words are pinned (SPEC I14)
		}
		if _, err := tx.Exec("insert into anchor(event_id, type, value) values (?, ?, ?)", id, a.typ, a.value); err != nil {
			return err
		}
	}
	return nil
}

// archiveFrom appends the span of src just read to its raw copy dst as a new gzip member (gunzip reads
// concatenated members as one stream). It first cuts the copy back to size, the length recorded with the
// last committed import, so a member left half-written by a killed run is dropped instead of breaking every
// later read. dst is relative to the raw folder raw, through which every write goes (task 237); it returns the
// copy's new length.
// appendFrom is the length of dst a write of s appends at, dst set aside whole first when the write starts it over.
// A rewrite's copy, one of unknown length (-1, SPEC I7a: neither cut nor appended to, so its history stays, also from
// byte 0, advise trace-258-c) and a copy found where a new one starts from nothing (another row's, task 265) are set
// aside whole, once (advise trace-258-f), and a new one started. So is a copy longer than recorded: what lies past the
// length is another writer's or a write whose record was lost, and a recorded length never deletes bytes a copy holds
// (advise trace-262i); a torn member there is kept too, restore reads up to it. appendMember tells it on the copy it
// opened (errLongerCopy).
func appendFrom(raw *os.Root, dst string, s span, size int64) (int64, error) {
	if s.restart || size <= 0 {
		return 0, keepReplaced(raw, dst)
	}
	if s.from != 0 {
		return size, nil
	}
	// read from byte 0 again: a copy holding no line (a rewrite caught mid-line) starts over; one holding lines (an
	// import before task 265 recorded a rewrite without copying) is set aside first
	n, ok, err := gzipOpens(raw, dst)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	if err == nil && (n > 0 || !ok) {
		return 0, keepReplaced(raw, dst)
	}
	return 0, nil
}

func archiveFrom(raw *os.Root, dst string, src io.ReaderAt, s span, size int64, keep func([]byte) []byte) (int64, error) {
	if err := raw.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	size, err := appendFrom(raw, dst, s, size)
	if err != nil {
		return 0, err
	}
	beforeRawWrite(dst)
	return appendMember(raw, dst, src, s.from, s.end, size, keep) // errLongerCopy: importFile starts it over
}

// archivePath is where path's raw copy goes: the same place under archiveDir as under the projects folder, a
// subagent's (<project>/<sid>/subagents/[workflows/<wf>/]agent-x.jsonl) beside its parent's, and ~/.claude/history.jsonl
// at .claude/history.jsonl.gz, whichever Claude Code folder it was read from (SPEC I13; restore reads it there). By
// what the import reads it as, not its name (task 264): a prompt log by another name goes to
// .claude/prompt-logs/<its path's hash>.gz, so two of one name stay apart, and a transcript named history.jsonl keeps
// a transcript's place.
// The place .claude/history.jsonl.gz is one prompt log's, canonical (place decides which, task 289); every other log
// goes to prompt-logs. A transcript's place is its path below projects, the transcripts folder walked (the nearest
// "subagents" above it when projects is not known); a project folder named .claude goes under .claude/projects, so
// nothing of it lands on TRACE's own copies there (rawPlace).
func archivePath(archiveDir, projects, path string, log, canonical bool) string {
	if log && canonical {
		return filepath.Join(archiveDir, ".claude", "history.jsonl.gz")
	}
	if log {
		// the path as the store's row spells it (cleanPath, a kernel ".." kept): one copy per row, as each row keeps
		// its own copy's length (reviews e482499b534342ea, e5abb9aef27ff31f)
		sum := sha256.Sum256([]byte(path))
		return filepath.Join(archiveDir, ".claude", promptLogsDir, hex.EncodeToString(sum[:8])+".gz")
	}
	if rel, err := filepath.Rel(projects, path); projects != "" && err == nil && !upward(rel) {
		return filepath.Join(archiveDir, rawPlace(rel)+".gz")
	}
	projectsDir := filepath.Dir(filepath.Dir(path)) // <projects>/<project>/<sid>.jsonl
	for d := filepath.Dir(path); filepath.Dir(d) != d; d = filepath.Dir(d) {
		if filepath.Base(d) == "subagents" {
			projectsDir = filepath.Dir(filepath.Dir(filepath.Dir(d)))
			break
		}
	}
	rel, _ := filepath.Rel(projectsDir, path) // projectsDir is a folder above path: Rel cannot fail
	return filepath.Join(archiveDir, rawPlace(rel)+".gz")
}

// rawPlace is where, inside raw/, a file at rel below the transcripts folder is copied: the same place, but a project
// folder named .claude (any case: Windows and macOS fold it) goes under .claude/projects, as raw/.claude holds TRACE's
// copies of the prompt logs (task 289, advise trace-289c).
func rawPlace(rel string) string {
	if project, _, _ := strings.Cut(filepath.ToSlash(rel), "/"); strings.EqualFold(project, ".claude") {
		return filepath.Join(".claude", "projects", rel)
	}
	return rel
}

// projectsUnderRaw is where restore finds the copies of a project folder named .claude (rawPlace).
func projectsUnderRaw(raw string) string { return filepath.Join(raw, ".claude", "projects") }

// keepReplaced moves the copy of a transcript that was rewritten (possibly losing history, #104123) beside the new
// one, named by when it was replaced; dst is relative to the raw folder raw.
func keepReplaced(raw *os.Root, dst string) error {
	if st, err := raw.Lstat(dst); os.IsNotExist(err) { // Lstat: a link there, even a broken one, is not a copy
		return nil
	} else if err != nil { // unknown, not absent: never cut a copy that may be there
		return err
	} else if st.Mode()&os.ModeSymlink != 0 || st.Mode()&os.ModeIrregular != 0 { // a link (a junction reads as irregular) is refused as one (task 173)
		return fmt.Errorf("%s: %w", dst, errLink)
	} else if !st.Mode().IsRegular() { // a folder or device where the copy goes is not moved; the import fails (I8)
		return fmt.Errorf("%s is not a raw copy file", dst)
	}
	kind, ext := ".replaced-", ".gz"
	if _, ok, err := gzipOpens(raw, dst); err != nil {
		return err
	} else if !ok { // a remnant restore could not open is kept under a name it does not read (task 265)
		kind, ext = ".invalid-", ""
	}
	name := strings.TrimSuffix(dst, ".gz") + kind + time.Now().UTC().Format("20060102T150405")
	aside := name + ext
	for n := 2; ; n++ { // never over a copy set aside before in the same second: a rename would replace it
		if _, err := raw.Lstat(aside); os.IsNotExist(err) { // a broken link there takes the name too
			break
		} else if err != nil {
			return err
		}
		aside = fmt.Sprintf("%s-%d%s", name, n, ext)
	}
	return raw.Rename(dst, aside)
}

// gzipOpens says restore reads the file dst to its end, as readerAt does: a member cut short is read to its cut; a
// header cut short or wrong, a damaged stream or checksum is no copy restore can read (branch review 39bdf32d98137c05).
// It also gives how many bytes it holds.
func gzipOpens(raw *os.Root, dst string) (int64, bool, error) {
	f, err := openLeaf(raw, dst, os.O_RDONLY)
	if err != nil {
		return 0, false, err
	}
	defer f.Close() // closed before the rename: Windows does not rename an open file
	var n int64
	zr, err := gzip.NewReader(f)
	if err == nil {
		n, err = io.Copy(io.Discard, cutTail{zr})
	}
	var corrupt flate.CorruptInputError
	if errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum) || errors.As(err, &corrupt) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) { // EOF here: a header cut short
		return n, false, nil
	}
	return n, err == nil, err
}

// appendMember cuts dst (relative to the raw folder raw) back to size, then appends path's bytes from from to end as
// one gzip member, and returns the copy's new length. The copy opens through openLeaf: never a link, a hard link or a
// FIFO, and checked before it is cut (task 237).
// errLongerCopy says a copy holds more than its row recorded: appendMember never cuts it back (advise trace-262i).
var errLongerCopy = errors.New("longer than recorded")

func appendMember(raw *os.Root, dst string, src io.ReaderAt, from, end, size int64, keep func([]byte) []byte) (int64, error) {
	if size == 0 { // a new copy: whole or not at all, and nothing removed on a failure (review df4359e7)
		return newMember(raw, dst, src, from, end, keep)
	}
	out, err := openLeaf(raw, dst, os.O_WRONLY) // a copy recorded but gone is an error, not a new empty one (review 5306b95d)
	if err != nil {
		return 0, err
	}
	// a copy shorter than recorded lost bytes since: cutting would pad it with zeros under a new member (review 165f8474)
	if st, err := out.Stat(); err != nil {
		out.Close()
		return 0, err
	} else if st.Size() < size {
		out.Close()
		return 0, fmt.Errorf("%s is %d bytes, shorter than the %d recorded; not appended to", dst, st.Size(), size)
	} else if st.Size() > size { // checked on the copy opened, so no byte added since an earlier look is cut (review a82325cf9710283c)
		out.Close()
		return 0, fmt.Errorf("%s is %d bytes, %w %d", dst, st.Size(), errLongerCopy, size)
	}
	n, err := writeMember(out, src, from, end, size, keep)
	if err != nil {
		out.Truncate(size) // no half member left until the next import cuts it (review a4ea0c18)
		out.Close()
		return 0, fmt.Errorf("%s: %w", dst, err)
	}
	if err := out.Close(); err != nil { // a write the disk refuses only at close is no copy (review a4ea0c18)
		return 0, err
	}
	return n, nil
}

// writeMember cuts out back to size and writes there the span of src from from to end as one gzip member, and returns
// out's new length.
func writeMember(out *os.File, src io.ReaderAt, from, end, size int64, keep func([]byte) []byte) (int64, error) {
	if err := out.Truncate(size); err != nil {
		return 0, err
	}
	if _, err := out.Seek(size, io.SeekStart); err != nil {
		return 0, err
	}
	if err := gzipSpan(out, src, from, end, keep); err != nil {
		return 0, err
	}
	return out.Seek(0, io.SeekCurrent)
}

// newMember writes the span of src from from to end as the first member of a new copy dst, through writeWholeIn: a
// temporary file renamed over dst once whole, so a failure leaves neither an empty copy a backup would send nor a
// removal of whatever another process put at dst. It returns the copy's length.
func newMember(raw *os.Root, dst string, src io.ReaderAt, from, end int64, keep func([]byte) []byte) (int64, error) {
	// a link there is refused as one (task 173); one swapped in after this is replaced by the rename, never written through
	if st, err := raw.Lstat(dst); err == nil && !st.Mode().IsRegular() {
		return 0, fmt.Errorf("%s: %w", dst, errLink)
	}
	pr, pw := io.Pipe()
	defer pr.Close() // a write that fails first ends the writer too
	go func() { pw.CloseWithError(gzipSpan(pw, src, from, end, keep)) }()
	in := &countReader{r: pr}
	if err := writeWholeIn(raw, dst, in); err != nil {
		return 0, fmt.Errorf("%s: %w", dst, err)
	}
	return in.n, nil
}

// gzipSpan writes the span of src from from to end to w as one gzip member: the span from the transcript as the import
// read it, so a shorter one now is no copy of what was read (review 165f8474). The same bytes overwritten in place
// meanwhile are not detected: a known limit agreed with Codex (SPEC I8a, review 5306b95d), not hashed on purpose.
func gzipSpan(w io.Writer, src io.ReaderAt, from, end int64, keep func([]byte) []byte) error {
	in := &countReader{r: io.NewSectionReader(src, from, end-from)}
	zw := gzip.NewWriter(w)
	if err := copyLines(zw, in, keep); err != nil {
		return err
	}
	if in.n != end-from {
		return fmt.Errorf("%d bytes of the %d read could be copied; the transcript changed", in.n, end-from)
	}
	return zw.Close()
}

var pastedRe = regexp.MustCompile(`\[Pasted text #(\d+)[^\]]*\]`)

// historyLine is one prompt log line as readHistory reads it.
type historyLine struct {
	Display        string `json:"display"`
	Timestamp      int64  `json:"timestamp"`
	Project        string `json:"project"`
	SessionID      string `json:"sessionId"`
	PastedContents map[string]struct {
		Content string `json:"content"`
	} `json:"pastedContents"`
}

// historyPrompt is a prompt log line readHistory may store: it decodes as one, names its session, and its project is
// in scope. A scoped copy of a prompt log keeps exactly these lines (publish review trace-a9823e799e63-e5037d9a2354).
func (im *importer) historyPrompt(line []byte) (h historyLine, ok bool) {
	ok = json.Unmarshal(line, &h) == nil && h.SessionID != "" && inScope(h.Project, im.scope)
	return h, ok // apart: Go leaves unspecified whether h is read before or after the call (review 3183bb55dcfd98ce)
}

// readHistory imports ~/.claude/history.jsonl prompts whose session transcript no longer exists:
// the user's typed words from sessions Claude Code already deleted.
func (im *importer) readHistory(tx *sql.Tx, f io.Reader, from, fileID int64) (int64, error) {
	end, err := lines(f, from, func(line []byte, at int64) error {
		h, ok := im.historyPrompt(line)
		if !ok {
			return nil
		}
		var host string
		if tx.QueryRow("select host from session where id = ?", h.SessionID).Scan(&host) == nil && host == "claude-code" {
			return nil // the transcript survives and already holds this prompt
		}
		text := pastedRe.ReplaceAllStringFunc(h.Display, func(m string) string {
			if pc, ok := h.PastedContents[pastedRe.FindStringSubmatch(m)[1]]; ok && pc.Content != "" {
				return pc.Content
			}
			return m
		})
		ts := time.UnixMilli(h.Timestamp).UTC().Format("2006-01-02T15:04:05.000Z")
		role := promptLogRole(h.Project)
		if _, err := tx.Exec(`insert or ignore into session(id, host, role, cwd, started_at, ended_at, excluded) values (?, 'prompt-log', ?, ?, ?, ?, nullif(?, ''))`,
			h.SessionID, role, h.Project, ts, ts, excludedFor(h.Project)); err != nil {
			return err
		}
		tx.Exec("update session set ended_at = max(ended_at, ?), started_at = min(started_at, ?) where id = ?", ts, ts, h.SessionID)
		var seq int
		tx.QueryRow("select coalesce(max(seq), 0) + 1 from event where session_id = ?", h.SessionID).Scan(&seq)
		return im.insertEvent(tx, fmt.Sprintf("hist:%s:%d", h.SessionID, h.Timestamp), h.SessionID, seq, ts, "", 0, fileID, at,
			ev{speaker: "user", kind: "prompt", text: text})
	})
	return end, err
}

// activeTime recomputes wall time minus gaps over 5 minutes (chronos) for the sessions touched.
func activeTime(db *sql.DB, touched map[string]struct{}) error {
	for sid := range touched {
		if _, err := db.Exec(`update session set active_secs = (
			select coalesce(cast(sum(case when d <= 300 then d else 0 end) as integer), 0) from (
				select (julianday(ts) - julianday(lag(ts) over (order by ts))) * 86400 as d from event where session_id = ?))
			where id = ?`, sid, sid); err != nil {
			return err
		}
	}
	return nil
}
