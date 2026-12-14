package main

import (
	"strings"
	"testing"
)

// rzShared makes cwd a shared folder (config "shared") for the test.
func rzShared(t *testing.T, cwd string) {
	t.Helper()
	old := cfg
	cfg.Roles, cfg.Shared = nil, []string{cwd}
	t.Cleanup(func() { cfg = old })
}

// SPEC G4a: in a shared folder a new session is not handed the newest session there, which is mostly another role's;
// the block lists the sessions, each with every name it had, and the command for one of them.
func TestSharedFolderStartBlockLists(t *testing.T) {
	db := rzDB(t)
	cwd := t.TempDir()
	rzShared(t, cwd)
	rzSession(t, db, "core-1111", projectRole(cwd), cwd, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzSession(t, db, "sales-2222", projectRole(cwd), cwd, "2026-11-10T10:00:00Z", "2026-11-10T11:00:00Z", 60)
	rzSession(t, db, "helper-3333", projectRole(cwd), cwd, "2026-11-10T10:00:00Z", "2026-11-10T11:30:00Z", 60)
	rzExec(t, db, "update session set parent_id = 'sales-2222' where id = 'helper-3333'")
	rzSession(t, db, "codexhelper-5555", "subagent", cwd, "2026-11-10T10:00:00Z", "2026-11-10T11:40:00Z", 60) // a Codex helper has no parent id
	rzEvent(t, db, "sales-2222", 1, "2026-11-10T11:00:00Z", "assistant", "reply", "SALES_REPLY")
	rzExec(t, db, "insert into session_name(session_id, name, first_seen) values ('core-1111', 'SHOP', '2026-11-10T08:00:00Z'), ('core-1111', 'Shop - Core', '2026-11-10T08:30:00Z'), ('sales-2222', 'Shop - Sales', '2026-11-10T10:00:00Z')")
	// back to an earlier name: the title, not the first time a name was seen, says which is current
	rzExec(t, db, "insert into session_name(session_id, name, first_seen) values ('sales-2222', 'Shop - Back', '2026-11-10T09:00:00Z'), ('sales-2222', 'Shop - Sales2', '2026-11-10T10:30:00Z')")
	rzExec(t, db, "update session set title = 'Shop - Back' where id = 'sales-2222'")
	rzExec(t, db, "update session set title = 'Shop - Core' where id = 'core-1111'")
	tkTask(t, db, "CORE_TASK", "", "2026-11-10T08:10:00Z", "core-1111", 1)
	rzExec(t, db, "update task set added_session = 'core-1111'")
	b := rzBlock(t, db, cwd)
	if strings.Contains(b, "SALES_REPLY") || strings.Contains(b, "## Where") {
		t.Fatalf("a shared folder's block picked a session:\n%s", b)
	}
	sales, core := strings.Index(b, "sales-2222"), strings.Index(b, "core-1111")
	if sales < 0 || core < 0 || sales > core {
		t.Fatalf("want both sessions, newest first:\n%s", b)
	}
	if !strings.Contains(b, "Shop - Core, before that SHOP") || !strings.Contains(b, "(Shop - Back, before that Shop - Sales2, before that Shop - Sales)") {
		t.Errorf("want every name each session had:\n%s", b)
	}
	if !strings.Contains(b, "1 open task") || !strings.Contains(b, "resume -host claude-code -session <id>") {
		t.Errorf("want the open task count and the command:\n%s", b)
	}
	if strings.Contains(b, "helper-3333") || strings.Contains(b, "codexhelper-5555") {
		t.Errorf("a helper agent is not a role:\n%s", b)
	}
	// Resuming one of them by id shows that one.
	var out strings.Builder
	if err := resumeBlock(db, "sales-2222", "resume", projectRole(cwd), "claude-code", cwd, &out); err != nil || !strings.Contains(out.String(), "SALES_REPLY") {
		t.Errorf("resume of a session in a shared folder: %v\n%s", err, out.String())
	}
}

// SPEC G4a: a folder not named shared keeps G4, the newest session.
func TestUnsharedFolderKeepsNewest(t *testing.T) {
	db := rzDB(t)
	cwd := t.TempDir()
	rzShared(t, t.TempDir())
	rzSession(t, db, "sales-2222", projectRole(cwd), cwd, "2026-11-10T10:00:00Z", "2026-11-10T11:00:00Z", 60)
	rzEvent(t, db, "sales-2222", 1, "2026-11-10T11:00:00Z", "assistant", "reply", "SALES_REPLY")
	if b := rzBlock(t, db, cwd); !strings.Contains(b, "SALES_REPLY") {
		t.Fatalf("want the newest session:\n%s", b)
	}
}

// SPEC G4a: trace resume -session takes an id or its start, of a session of this host in this folder, never a guess.
func TestSessionInFolder(t *testing.T) {
	db := rzDB(t)
	cwd, other := t.TempDir(), t.TempDir()
	rzSession(t, db, "core-1111", projectRole(cwd), cwd, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzSession(t, db, "core-1112", projectRole(cwd), cwd, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzSession(t, db, "away-3333", projectRole(other), other, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzSession(t, db, "gone-4444", projectRole(cwd), cwd, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzExec(t, db, "update session set excluded = 'test' where id = 'gone-4444'")
	if id, err := sessionIn(db, "claude-code", cwd, "core-1111"); err != nil || id != "core-1111" {
		t.Errorf("exact id: %q %v", id, err)
	}
	if id, err := sessionIn(db, "claude-code", cwd, "core-1112"[:8]); err == nil {
		t.Errorf("an ambiguous start resolved to %q", id)
	}
	for _, bad := range []string{"away", "gone", "nothing", "%", "core_"} {
		if id, err := sessionIn(db, "claude-code", cwd, bad); err == nil {
			t.Errorf("%q resolved to %q", bad, id)
		}
	}
	if _, err := sessionIn(db, "codex", cwd, "core-1111"); err == nil {
		t.Errorf("another host's session resolved")
	}
}
