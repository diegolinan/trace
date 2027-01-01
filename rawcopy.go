package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// promptLogsDir holds, under raw/.claude, the copies of prompt logs not named history.jsonl (task 264).
const promptLogsDir = "prompt-logs"

// keepLine says what of each line of a file the import reads as host goes into its raw copy: with a scope, decided by
// the line's content alone (task 264, advise trace-264g), whatever the file is named, read as now or was read as
// before, and however its path is spelled: a transcript's record whole, a prompt only when its project is in scope as
// the store decides; nil keeps every byte (SPEC P3).
func (im *importer) keepLine(host string) func([]byte) []byte {
	if strings.TrimSpace(im.scope) == "" {
		return nil
	}
	transcript := host != "prompt-log"
	return func(line []byte) []byte {
		if len(bytes.TrimSpace(line)) == 0 { // a blank line holds nothing: kept, so the copy keeps the file's shape
			return line
		}
		if !transcript { // a prompt log is read whole lines only (readHistory)
			if im.keepRecord(false, line) {
				return line
			}
			return nil // a prompt log is never mended (mendRow.source): its lines can go
		}
		// one JSON text is kept or left whole: a single value leaves nothing after it whose reading a blank could change,
		// so restore reads it as the import did, a row or none (advise trace-291j)
		if json.Valid(line) && im.keepRecord(true, line) {
			return line
		}
		// in a transcript what is left out becomes spaces, so the copy keeps every byte's place: mend reads an
		// event's line at the offset the import stored, in the copy too (review 310c2c9837810376, advise trace-264j)
		out := blanked(line)
		// each record the store reads from the line, in the same places (recordSpans: spliced, cut short, #81843, or
		// inside a valid text that is no record), is kept or left on its own, the walk's rules for what follows a cut
		// included (task 291, advises trace-291a, 291b); a value the store reads no row of is kept only when it reads
		// nothing from it either (inert), so restore, reading the copy, reads the stored rows and no more (advise
		// trace-291j).
		_, spans, _ := recordSpans(line)
		for _, s := range spans {
			if rec := line[s.at : s.at+s.n]; !s.guardOnly && im.keepRecord(true, rec) {
				copy(out[s.at:], rec)
			}
		}
		return out
	}
}

// blanked is line with every byte but its newline turned to a space.
func blanked(line []byte) []byte {
	out := bytes.Repeat([]byte{' '}, len(line))
	if bytes.HasSuffix(line, []byte("\n")) {
		out[len(out)-1] = '\n'
	}
	return out
}

// keepRecord says one JSON record goes into a scoped raw copy: a transcript's own record, told by a type and by
// holding none of a prompt's fields (reviews 8882a7d43508eacf, 9eb364c3cdac7893), or a prompt whose project is in
// scope. Fields are told by the decoder itself, as readHistory's struct reads them: any letter case, ſ as s, a null
// one there too (reviews 772c8288bbe15004, 3bc94f87ba67726b); anything else, unreadable or neither, is left out.
func (im *importer) keepRecord(transcript bool, rec []byte) bool {
	if !transcript { // a prompt log's line: kept when readHistory may store it, not on its project alone
		_, ok := im.historyPrompt(rec)
		return ok
	}
	var f struct {
		Type, Display, Project json.RawMessage
		Pasted                 json.RawMessage `json:"pastedContents"`
		Parent                 json.RawMessage `json:"parentUuid"`
	}
	if json.Unmarshal(rec, &f) != nil || string(bytes.TrimSpace(rec)) == "null" {
		return false
	}
	prompt := len(f.Display) > 0 || len(f.Project) > 0 || len(f.Pasted) > 0
	if transcript && !prompt { // a type or a parent: recordStart's keys, whose session fields the store reads (review 99244ab71b131dbd)
		return len(f.Type) > 0 || len(f.Parent) > 0
	}
	// its project read by readHistory's own struct (the last of two spellings wins alike), a null or missing one as
	// "" (SPEC P3; advise trace-264d)
	var h struct {
		Project string `json:"project"`
	}
	return json.Unmarshal(rec, &h) == nil && inScope(h.Project, im.scope)
}

// copyLines copies r to w; when keep is set, line by line what it returns for each (nil: nothing), never the whole
// span in memory (advise trace-264g).
func copyLines(w io.Writer, r io.Reader, keep func([]byte) []byte) error {
	if keep == nil {
		_, err := io.Copy(w, r)
		return err
	}
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if out := keep(line); len(line) > 0 && len(out) > 0 {
			if _, werr := w.Write(out); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// unfiltered says a file the import reads is not copied at all: one that is itself a raw copy (.gz), a prompt log's or
// a transcript's, whose lines keepLine cannot read and whose copy would be compressed twice, which restore cannot read
// (advise trace-258-f; advise trace-264; reviews e482499b534342ea, e5abb9aef27ff31f).
func (im *importer) unfiltered(_, path string) bool {
	return strings.HasSuffix(path, ".gz")
}

// plainFolders says each of dirs, in order, is a plain folder: false at the first one missing, an error at one that
// is a link or no folder (a junction reads as irregular), as a linked folder would lead outside raw/ (review
// 772c8288bbe15004).
func plainFolders(dirs ...string) (bool, error) {
	for _, d := range dirs {
		if st, err := os.Lstat(d); os.IsNotExist(err) {
			return false, nil
		} else if err != nil {
			return false, err
		} else if !st.IsDir() {
			return false, fmt.Errorf("%s: %w", d, errLink)
		}
	}
	return true, nil
}

// otherPromptLogs is the copies of prompt logs by other names in dir (raw/.claude/prompt-logs, task 264), each log's
// set-aside copies before its copy, as promptLogs orders them; a set-aside copy whose log's copy is gone is read too
// (advise trace-264). Only plain files: a FIFO would block the restore.
func otherPromptLogs(dir string) ([]string, error) {
	if ok, err := plainFolders(filepath.Dir(dir), dir); !ok || err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var primaries []string
	plain := map[string]bool{} // the copies listed as plain files: a link of that name is never read (review 62ae9fa5351a8124)
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".gz") {
			continue
		}
		plain[name] = true
		// found in the name as it is: a lower-cased copy can be longer (Ⱥ, review 6af93d645b1e162c)
		if loc := asideName.FindStringIndex(name); loc != nil && loc[0] > 0 && isAside(name, name[:loc[0]+len(".replaced-")]) {
			name = name[:loc[0]] + ".gz"
		}
		if !slices.Contains(primaries, name) {
			primaries = append(primaries, name)
		}
	}
	slices.Sort(primaries)
	var logs []string
	for _, p := range primaries {
		l, err := promptLogs(filepath.Join(dir, p))
		if err != nil {
			return logs, err
		}
		if !plain[p] { // promptLogs ends with the copy itself, here only a set-aside one was found
			l = l[:len(l)-1]
		}
		logs = append(logs, l...)
	}
	return logs, nil
}
