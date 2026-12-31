package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// skillMark is the start of the line that says TRACE wrote a skill, so uninstall removes only its own and install
// never writes over someone else's (SPEC Q7). The line ends with a hash of the rest of the file: a skill whose hash no
// longer matches was edited, and is then the user's (Codex, advice on task 242).
const skillMark = "<!-- written by trace install; trace uninstall removes it unless edited"

var skillMarkLine = regexp.MustCompile(regexp.QuoteMeta(skillMark) + ` \(([0-9a-f]{16})\) -->\n`)

// skillPath is where install writes TRACE's Claude Code skill: in the folder of the settings it installs into, so a
// folder install's skill reaches that folder's sessions and a user install's every session.
func skillPath(settings string) string {
	return filepath.Join(filepath.Dir(settings), "skills", "trace", "SKILL.md")
}

// skillText is TRACE's skill: Claude Code lists its description in every session, so an agent sees when the memory
// may hold the answer without being told (an idea from huggingface/funes; agents searched TRACE 7.8 times per 100 of
// the user's messages, task 242). The description's first 80 characters say it, since the skills extra cuts there
// (SPEC W5). It ends its mark line with the hash of the rest.
func skillText(exe, home string) string {
	h := ""
	u, _ := os.UserHomeDir()
	if !sameHome(home, filepath.Join(u, ".trace")) { // not traceHome(): TRACE_HOME may not be set where the skill is read (review 48ebeafb)
		h = home
	}
	cmd := func(verb, rest string) string { return cmdLine(shellPath(exe), h, verb, rest) }
	head := "---\nname: trace\n" +
		"description: Memory of past sessions; use when the user refers to earlier work, or when a past session may have settled the question, before saying you cannot confirm something.\n" +
		"---\n"
	body := "\n# TRACE memory\n\n" +
		"TRACE keeps what was said in the user's past Claude Code and Codex sessions: their messages, the agents' replies\n" +
		"and tool calls. Search it when the user refers to earlier work, when a past session may already have settled the\n" +
		"question, and before saying you cannot confirm something.\n\n" +
		"- " + cmd("search", " <words>") + ": the hits, newest and best matches first, each with the user's message that\n" +
		"  opened its exchange and the agent's last text in it. `-oneline` lists them a line each.\n" +
		"- Search matches words, not meaning: use the words that were likely said; when nothing fits, try synonyms and the\n" +
		"  other language the user writes in.\n" +
		"- " + cmd("show", " <session>#<seq>") + ": the turns around a hit.\n" +
		"- `-all` also searches thinking, tool results and injected text; `-since` and `-until` keep a time window;\n" +
		"  `-who user` keeps the user's events (an answer there may quote the agent's question). Flags go before the words.\n" +
		"- " + cmd("rule list", "") + ": the rules and decisions the user set.\n" + // -home after list (review d997d1fc)
		"- Finding nothing does not show it was never said: say what you searched.\n"
	return head + skillMark + " (" + skillHash(head+body) + ") -->\n" + body
}

func skillHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// skillOwner says whose the file b at a skill's place is: "" when TRACE wrote it and nobody changed it since,
// otherwise why it is left alone.
func skillOwner(b []byte) string {
	m := skillMarkLine.FindSubmatchIndex(b)
	switch {
	case m == nil:
		return "was not written by TRACE"
	case skillHash(string(b[:m[0]])+string(b[m[1]:])) != string(b[m[2]:m[3]]):
		return "was edited since TRACE wrote it"
	}
	return ""
}

// readSkill reads the file at a skill's place: not there is nil, nil; a link or anything else not a plain file is
// refused, never read through or written through.
func readSkill(path string) ([]byte, error) {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path, errLink)
	}
	return os.ReadFile(path)
}

// skillFolders refuses a skill whose skills or trace folder is a link (a symlink, a junction): install would write
// into, and uninstall remove from, the folder it names (review 7f26b562).
func skillFolders(path string) error {
	for _, d := range []string{filepath.Dir(filepath.Dir(path)), filepath.Dir(path)} {
		st, err := os.Lstat(d)
		if os.IsNotExist(err) {
			continue
		} else if err != nil {
			return err
		} else if !st.IsDir() {
			return fmt.Errorf("%s: %w", d, errLink)
		}
	}
	return nil
}

// beforeSkillWrite runs after the skill or its .gitignore is read and before it is written or removed: tests change
// the file there.
var beforeSkillWrite = func(path string) {}

// linkSkill puts the new skill in place: tests make it fail.
var linkSkill = os.Link

// restoreSkill puts the previous skill back when the new one did not go in: tests make it fail too (task 249).
var restoreSkill = os.Link

// captureSkill moves the skill at path to a new name beside it, in one rename, and returns that name when the file
// moved still holds want; otherwise it puts the file back by a hard link (never over one made meanwhile) and says why.
// So nothing saved there after the read is replaced or removed (review 6b576e93).
func captureSkill(path string, want []byte) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".SKILL-*.tmp")
	if err != nil {
		return "", err
	}
	aside := f.Name()
	f.Close()
	if err := os.Rename(path, aside); err != nil {
		os.Remove(aside)
		return "", fmt.Errorf("could not be moved aside: %v", err)
	}
	if got, err := readSkill(aside); err == nil && bytes.Equal(got, want) {
		return aside, nil
	}
	if err := os.Link(aside, path); err != nil {
		return "", fmt.Errorf("%w; that version is kept at %s", errSkillChanged, aside)
	}
	os.Remove(aside)
	return "", errSkillChanged
}

// errSkillChanged is a skill someone changed while TRACE read it: left alone, said so; any other failure is an error
// (review 48ebeafb).
var errSkillChanged = errors.New("changed while TRACE read it")

// leftAlone says a changed skill was left alone and gives nil; any other error is returned.
func leftAlone(w io.Writer, path string, err error) error {
	if errors.Is(err, errSkillChanged) {
		fmt.Fprintf(w, "skill left alone: %s %v\n", path, err)
		return nil
	}
	return err
}

// writeSkill writes TRACE's skill at path unless it already says the same, through a temporary file renamed over it;
// a file there that TRACE did not write, or that was edited since, is left alone, and said so. The .gitignore that
// keeps it out of a project's commits is written first; when another one is there, the skill is not written (it holds
// this computer's paths), and said so.
func writeSkill(path, exe, home string, w io.Writer) error {
	want := []byte(skillText(exe, home))
	if err := skillFolders(path); err != nil {
		return err
	}
	old, err := readSkill(path)
	if err != nil {
		return err
	}
	if old != nil {
		if why := skillOwner(old); why != "" {
			fmt.Fprintf(w, "skill left alone: %s %s\n", path, why)
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if kept, err := ignoreSkill(path, true); err != nil {
		return err
	} else if !kept {
		fmt.Fprintf(w, "skill not written: %s holds a .gitignore TRACE did not write, so the skill, which holds this computer's paths, could be committed\n", filepath.Dir(path))
		return nil
	}
	if bytes.Equal(old, want) {
		return nil
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".SKILL-*.tmp")
	if err != nil {
		if old == nil { // a first install that wrote nothing leaves no .gitignore alone (task 249, review fbe8850d804e)
			err = errors.Join(err, unignoreEmpty(path, ""))
		}
		return err
	}
	defer os.Remove(f.Name()) // gone after the rename; left only by a failure
	_, err = f.Write(want)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if old == nil { // a full disk, say: the same (task 249)
			err = errors.Join(err, unignoreEmpty(path, f.Name()))
		}
		return err
	}
	beforeSkillWrite(path)
	// a file made or changed there since it was read is never replaced (reviews 75c2826d, 6b576e93): TRACE's own is
	// first moved aside and checked (captureSkill), then the new one goes in by a hard link, which fails when the name
	// is taken meanwhile.
	aside := ""
	if old != nil {
		if aside, err = captureSkill(path, old); err != nil {
			return leftAlone(w, path, err)
		}
	}
	err = linkSkill(f.Name(), path)
	if aside != "" && err != nil && !os.IsExist(err) { // the new one did not go in: the old one goes back (review d997d1fc)
		if lerr := restoreSkill(aside, path); lerr != nil { // the .gitignore stays: it keeps that copy, with this computer's paths, out of commits (task 249, Diego #209)
			return fmt.Errorf("%v; the previous skill is kept at %s, which TRACE's .gitignore beside it keeps out of a project's commits until you move it back to %s or delete it", err, aside, filepath.Base(path))
		}
	}
	if aside != "" {
		os.Remove(aside)
	}
	if os.IsExist(err) {
		fmt.Fprintf(w, "skill left alone: %s appeared while install wrote it\n", path)
		return nil
	} else if err != nil {
		if old == nil { // a first install that did not go in (no hard links there) leaves no .gitignore alone (task 249)
			err = errors.Join(err, unignoreEmpty(path, f.Name()))
		}
		return err
	}
	fmt.Fprintf(w, "skill written: %s (Claude Code lists it in every session: when to search this memory)\n", path)
	return nil
}

// removeSkill removes TRACE's skill at path, the .gitignore beside it, and its folder when nothing else is in it; a file TRACE did not write, or that was edited since, stays.
func removeSkill(path string, w io.Writer) error {
	if err := skillFolders(path); err != nil {
		return err
	}
	old, err := readSkill(path)
	if err != nil || old == nil {
		return err
	}
	if why := skillOwner(old); why != "" {
		fmt.Fprintf(w, "skill left alone: %s %s\n", path, why)
		return nil
	}
	beforeSkillWrite(path)
	aside, err := captureSkill(path, old) // an edit saved since the read is kept (review 6b576e93)
	if err != nil {
		return leftAlone(w, path, err) // a skill that could not be moved is an error: uninstall must not forget it (review 48ebeafb)
	}
	if err := os.Remove(aside); err != nil {
		return err
	}
	fmt.Fprintf(w, "skill removed: %s\n", path)
	// a copy an earlier failure left, or a skill an install put back meanwhile, keeps its .gitignore (reviews 24136fa5780593cd, ae86a07fcf9a0df4)
	if left, err := skillsLeft(path, true); err != nil || left {
		fmt.Fprintf(w, "%s kept: a skill or a copy of one (.SKILL-*.tmp) is still there, with this computer's paths\n", filepath.Join(filepath.Dir(path), ".gitignore"))
		return err
	}
	_, err = ignoreSkill(path, false)
	os.Remove(filepath.Dir(path)) // only when empty
	return err
}

// unignoreEmpty removes the temporary file tmp, then TRACE's .gitignore beside the skill at path, and the folder when
// empty, unless a copy of a skill an earlier failure left (.SKILL-*.tmp) is still there: the .gitignore keeps that
// copy, which holds this computer's paths, out of a project's commits (task 249, advise trace-249).
func unignoreEmpty(path, tmp string) error {
	if tmp != "" {
		if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if kept, err := skillsLeft(path, true); err != nil || kept {
		return err
	}
	_, err := ignoreSkill(path, false)
	os.Remove(filepath.Dir(path)) // only when empty
	return err
}

// skillsLeft says whether the folder of the skill at path holds a copy of a skill an earlier failure left
// (.SKILL-*.tmp), or, with skill, a SKILL.md: TRACE's .gitignore keeps those out of commits, so it stays (task 249,
// Diego #209). The folder is read as it is, never as a pattern (a folder named project[1]); unreadable, it is taken
// as holding one (review 62e2b9674cff0742).
func skillsLeft(path string, skill bool) (bool, error) {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return true, err
	}
	for _, e := range entries {
		if n := e.Name(); skill && n == filepath.Base(path) || strings.HasPrefix(n, ".SKILL-") && strings.HasSuffix(n, ".tmp") {
			return true, nil
		}
	}
	return false, nil
}

// skillIgnore is the .gitignore install leaves in the skill's folder: in a project under git, TRACE's files there (the
// skill holds this computer's paths) are ignored while untracked, with no git run and no .git looked for (G1, G9; Codex,
// advice on task 242); a file the user adds beside them is not (review 7f26b562).
const skillIgnore = "# written by trace install: its skill holds this computer's paths\n/SKILL.md\n/.gitignore\n/.SKILL-*.tmp\n"

// ignoreSkill writes skillIgnore beside the skill at path, or with add false removes it, and says whether TRACE's
// .gitignore is (or was) there: one that is not TRACE's is left alone, and gives false.
func ignoreSkill(path string, add bool) (bool, error) {
	p := filepath.Join(filepath.Dir(path), ".gitignore")
	old, err := readSkill(p)
	switch {
	case err != nil:
		return false, err
	case old != nil && string(old) != skillIgnore:
		return false, nil
	case !add && old != nil: // moved aside and checked first: rules saved there meanwhile stay (review d997d1fc)
		beforeSkillWrite(p)
		aside, err := captureSkill(p, old)
		if errors.Is(err, errSkillChanged) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		return true, os.Remove(aside)
	case add && old == nil:
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // one made meanwhile is not truncated (review 75c2826d)
		if os.IsExist(err) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		_, err = f.WriteString(skillIgnore)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err == nil, err
	}
	return true, nil
}
