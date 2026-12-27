package main

import (
	"database/sql"
	"fmt"
	"time"
)

// Search over pieces of events (SPEC Q8, task 246; idea from huggingface/funes). BM25 over a whole event scores the
// same words lower the longer the event is: on the author's store, replies found first by 4 of their own words fell
// from 93% (200-600 characters) to 37% (over 6,000). So each event is also indexed in pieces of 1,200 characters, each
// starting 1,050 after the one before (150 shared, so a word cut at a piece's end is whole in the next), and an event
// ranks by its best piece. The index keeps no copy of the text (contentless): the text stays in event.
//
// A piece's rowid is its event's id times pieceSlots plus its number. shortcut: an event of more than pieceSlots x
// 1,050 characters (8.6 million) has its tail unindexed in pieces; upgrade if an event that long is ever stored.
const (
	pieceSlots   = 8192
	pieceLen     = 1200
	pieceStep    = 1050
	pieceVersion = "1" // changes when what a piece is changes, so the pieces are built again
)

// pieceRows are the pieces of the new event in a trigger, as rowid and text, read through piece_at's key: o below the
// number of pieces (a scan of every o would cost each event 8,192 rows).
const pieceRows = `select new.id * %[1]d + o, substr(new.text, o * %[3]d + 1, %[2]d) from piece_at where o < (length(new.text) + %[3]d - 1) / %[3]d`

// pieceSchema is the pieces' index, the numbers of the pieces an event can have, and the triggers that keep an event's
// pieces in step with its text; mend_state's 'piece' row says how far the pieces of older events are built.
var pieceSchema = fmt.Sprintf(`
create virtual table if not exists event_piece using fts5(text, content='', contentless_delete=1, tokenize='unicode61 remove_diacritics 2');
create table if not exists piece_at (o integer primary key);
insert or ignore into piece_at(o) with recursive n(o) as (select 0 union all select o + 1 from n where o < %[1]d - 1)
  select o from n where (select count(*) from piece_at) < %[1]d;
create trigger if not exists event_piece_ai after insert on event begin
  insert into event_piece(rowid, text) `+pieceRows+`;
end;
create trigger if not exists event_piece_ad after delete on event begin
  delete from event_piece where rowid between old.id * %[1]d and old.id * %[1]d + %[1]d - 1;
end;
create trigger if not exists event_piece_au after update of text on event begin
  delete from event_piece where rowid between old.id * %[1]d and old.id * %[1]d + %[1]d - 1;
  insert into event_piece(rowid, text) `+pieceRows+`;
end;
`, pieceSlots, pieceLen, pieceStep)

// startPieces creates the pieces' index and, the first time, records that the events stored so far have none yet:
// buildPieces builds theirs, and the triggers build every newer event's.
func startPieces(db *sql.DB) error {
	// read first: a write takes the lock even when it changes nothing, and an open must not wait for one (SPEC A11a)
	var fp string
	var slots int
	if db.QueryRow(`select fingerprint, (select count(*) from piece_at) from mend_state where scope = 'piece'`).Scan(&fp, &slots) == nil &&
		fp == pieceVersion && slots == pieceSlots {
		return nil
	}
	if _, err := db.Exec(mendSchema + pieceSchema); err != nil {
		return err
	}
	_, err := db.Exec(`insert into mend_state(scope, fingerprint, cursor, top) select 'piece', ?, 0, coalesce(max(id), 0) from event
		where true on conflict(scope) do update set fingerprint = excluded.fingerprint, cursor = 0, top = excluded.top
		where mend_state.fingerprint != excluded.fingerprint`, pieceVersion)
	return err
}

// piecesReady says whether every event has its pieces, so search may read them; a store without them (opened
// read-only before an import of this version) is not ready.
func piecesReady(db *sql.DB) bool {
	var cursor, top int64
	var fp string
	return db.QueryRow(`select fingerprint, cursor, top from mend_state where scope = 'piece'`).Scan(&fp, &cursor, &top) == nil &&
		fp == pieceVersion && cursor >= top
}

// buildPieces builds the pieces of the events stored before the index, at most batch events a transaction and no more
// after writeSlice of one, resumable, with mendGap between two, until done or stop says so: a writer waiting 1 s always
// gets in (task 218). Each step first removes its events' pieces, so one an update already gave pieces is not indexed
// twice.
func buildPieces(db *sql.DB, batch int, stop func() bool) error {
	var cursor, top int64
	var fp string
	if db.QueryRow(`select fingerprint, cursor, top from mend_state where scope = 'piece'`).Scan(&fp, &cursor, &top) != nil || fp != pieceVersion {
		return nil // no index: a store this version has not migrated
	}
	for cursor < top && !stop() {
		time.Sleep(mendGap) // before each write, the first too: the mend's last write may have just committed (publish review of v0.3.122)
		if stop() {
			break
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		start := time.Now()
		for step := 0; cursor < top && step < batch && (step == 0 || time.Since(start) < writeSlice); step++ {
			next := cursor + 1
			_, err = tx.Exec(`delete from event_piece where rowid between ? and ?`, next*pieceSlots, next*pieceSlots+pieceSlots-1)
			if err == nil {
				_, err = tx.Exec(`insert into event_piece(rowid, text) select e.id * ? + o, substr(e.text, o * ? + 1, ?)
					from event e join piece_at on o < (length(e.text) + ? - 1) / ? where e.id = ?`, pieceSlots, pieceStep, pieceLen, pieceStep, pieceStep, next)
			}
			if err != nil {
				tx.Rollback()
				return err
			}
			cursor = next
		}
		if _, err := tx.Exec(`update mend_state set cursor = ? where scope = 'piece'`, cursor); err != nil {
			tx.Rollback()
			return err
		}
		err = tx.Commit()
		wrote(start)
		if err != nil {
			return err
		}
	}
	return nil
}

// pieceFrom is search's every-word or any-word search with pieces: the whole event decides what is found (words far
// apart in it, a word cut at a piece's end), its best piece how it ranks; an event no piece matches whole comes after,
// by its whole-event rank (f.missing, f.r; review 04bf09a5). The match is the first argument (?1), used by both. A
// union grouped by event, not a join: a left join of the two matches took 45 s for "de la" on a 321,733-event store,
// the union 0.8 s (whole events 0.5 s).
var pieceFrom = fmt.Sprintf(`with w as materialized (select rowid as eid, bm25(event_fts) as r from event_fts where event_fts match ?1),
	h as materialized (select rowid / %d as eid, bm25(event_piece) as r from event_piece where event_piece match ?1),
	u as (select eid, 0 as missing, r from h union all select eid, 1, r from w),
	f as (select eid, min(missing) as missing, coalesce(min(case when missing = 0 then r end), min(r)) as r
		from u group by eid having max(missing) = 1)`+"\n\t"+`select e.ts, s.role, e.speaker, e.kind, e.session_id, e.seq, coalesce(e.text, '')
	from f join event e on e.id = f.eid join session s on s.id = e.session_id where 1 = 1`, pieceSlots)
