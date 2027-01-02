package main

// The daily copy of the memory somewhere else (SPEC V): the store, the raw copies and backup_also, to a folder or
// over ssh, started by the start and stop hooks once a day, checked and restored by hand.

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// backupState is <data>/backup.json (SPEC V3).
type backupState struct {
	LastAttempt string               `json:"last_attempt"`
	LastSuccess string               `json:"last_success"`
	LastError   string               `json:"last_error,omitempty"`
	StoreBytes  int64                `json:"store_bytes"`
	SentBytes   int64                `json:"sent_bytes"` // mirror bytes the last run sent
	Seconds     float64              `json:"seconds"`
	Files       map[string]sentStamp `json:"files"`              // each mirrored file as last sent, by its path in the host folder
	FilesTo     string               `json:"files_to,omitempty"` // where Files were sent (backup_to/host): another place starts over
}

// sentStamp is a mirrored file's size and modification time when it was listed.
type sentStamp struct {
	Size  int64 `json:"size"`
	Mtime int64 `json:"mtime"`
}

// listed is a local file to mirror: where it is and its stamp.
type listed struct {
	path  string
	stamp sentStamp
}

// dest is a backup destination's host folder (SPEC V2). Paths are slash paths inside it.
type dest interface {
	put(rel string, r io.Reader, size int64) error // exactly size bytes of r into rel, through the staging folder
	files(rel string) (map[string]int64, error)    // every file under rel, with its size
	remove(rels []string) error
	get(rel string, w io.Writer) error
}

func backupOn() bool { return cfg.BackupTo != "" && cfg.BackupTo != "none" }

func backupStatePath() string { return filepath.Join(dataDir(activeHome, cfg), "backup.json") }

// readBackupState is backup.json, empty when there is none or it cannot be read.
func readBackupState() backupState {
	s, _ := loadBackupState()
	return s
}

// loadBackupState is backup.json, empty when there is none; one it cannot read or decode is an error (review
// bb399a74: -check and -adopt must not take it as empty). Files is never nil, even for "files": null.
func loadBackupState() (backupState, error) {
	s, err := readBackupStateFile()
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return s, err
}

// readBackupStateFile reads and decodes backup.json in one read; a missing one is fs.ErrNotExist.
func readBackupStateFile() (backupState, error) {
	var s backupState
	b, err := os.ReadFile(backupStatePath())
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err != nil {
		s = backupState{}
	}
	if s.Files == nil {
		s.Files = map[string]sentStamp{}
	}
	return s, err
}

// recordedState is backup.json read once (gone after a look it would read as no records: Codex review c361400b),
// refused when it is missing, cannot be read, or records nothing: no copy and no success ({} or null, Codex review
// 531cd471). A store-only backup has a success, so it passes.
func recordedState() (backupState, error) {
	s, err := readBackupStateFile()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return s, fmt.Errorf("no backup.json, so no record of what was sent: run trace backup first (%w)", err)
	case err != nil:
		return s, err
	case len(s.Files) == 0 && s.LastSuccess == "":
		return s, errors.New("backup.json records no copy and no success: run trace backup first")
	}
	return s, nil
}

// writeBackupState replaces backup.json whole, so a write cut halfway leaves the old one (review 8d0f52dc).
func writeBackupState(s backupState) error { return writeBeat(backupStatePath(), s) }

var notHostChar = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// backupPlace is where this machine's copies go, as backup.json's files_to records it: placeOf the destination
// openDest would open, for -adopt, which opens none.
func backupPlace() string {
	if remoteDest(cfg.BackupTo) {
		host, p, _ := strings.Cut(cfg.BackupTo, ":")
		return placeOf(sshDest{host, path.Join(homeRelative(p), backupHost())})
	}
	return placeOf(folderDest{localDir(cfg.BackupTo), backupHost()})
}

// placeOf is an opened destination's place, the one recorded and printed: a run and a check name the folder they
// opened, even if backup_to's link moves meanwhile (codex-review after a06f31f61). Over ssh host: gives host:<host> in
// the remote home, the text restore -from takes back to the same folder (review 33cdb189).
func placeOf(d dest) string {
	switch d := d.(type) {
	case sshDest:
		return d.host + ":" + d.base
	case folderDest:
		return d.dir + "/" + d.sub
	}
	return ""
}

// localDir is the folder a local backup_to reaches, resolved once: absolute (a relative one names another folder from
// each folder backup runs in, review eace2114) and through its links, so .. after a link means what the system means
// for writing, listing and the recorded place alike (codex-review after 7d8d73987). Unresolvable, it is kept as given.
func localDir(to string) string {
	to = resolveFolder(to)
	if a, err := filepath.Abs(to); err == nil {
		return a
	}
	return to
}

// resolveFolder is the folder p names as the system reaches it, unchanged when that cannot be told. Unix follows a
// link before a .. after it; Windows takes .. off the path first and only then follows junctions and links, so there
// the path is cleaned before it is resolved (codex-review after dabaa1eea).
func resolveFolder(p string) string {
	if runtime.GOOS == "windows" {
		if a, err := filepath.Abs(p); err == nil {
			p = a
		}
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// backupHost is this machine's folder name at the destination.
func backupHost() string {
	h, _ := os.Hostname()
	return cmp.Or(notHostChar.ReplaceAllString(h, "_"), "host")
}

// openDest is this host's folder at the destination `to` (SPEC V2).
func openDest(to string) (dest, error) {
	return openDestAt(to, backupHost())
}

// openDestAt is the folder sub at to: host:path over ssh, else a folder, which must exist. A path with a drive
// letter or a leading separator is a folder.
func openDestAt(to, sub string) (dest, error) {
	if remoteDest(to) {
		host, p, _ := strings.Cut(to, ":")
		return sshDest{host, path.Join(homeRelative(p), sub)}, nil
	}
	if st, err := os.Stat(to); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("the backup folder %s is not there", to)
	}
	return folderDest{localDir(to), sub}, nil
}

// stagingDir is the folder, in this host's folder at the destination, where a file is written before it is renamed
// into place: outside raw/, also/ and store/, so a transfer cut halfway is never taken for a copy, and only what is
// there is cleaned (task 250: a file of the user's ending in .part is not a leftover).
const stagingDir = ".staging"

// stagedName is a temporary file TRACE made in the staging folder, the only kind cleaned there: a direct child of
// that name format, never a nested path or another file someone keeps there (reviews 48f6527c, 0f126810).
var stagedName = regexp.MustCompile(`^\.staging/[0-9a-f]{16}\.tmp$`)

// leftover says p is one of TRACE's own temporary files, in the staging folder: cleaned, never restored or checked as
// a copy. Nothing TRACE makes is left among the copies (review 8d714db2: a name reserved there could be a real copy's).
func leftover(p string) bool { return stagedName.MatchString(p) }

// mirroredRaw says p, a path in a backup, is a raw copy restore takes and -check opens.
func mirroredRaw(p string) bool { return strings.HasPrefix(p, "raw/") && !leftover(p) }

// rawNotAFolder names a backup whose raw folder is a file: restore would bring no copies, and -check must say so too
// (review 0f126810).
func rawNotAFolder(all map[string]int64, from string) error {
	if _, ok := all["raw"]; ok {
		return fmt.Errorf("%s/raw is a file, not the raw copies' folder", from)
	}
	return nil
}

// remoteDest says to is host:path, reached over ssh, and not a local folder.
func remoteDest(to string) bool {
	host, _, remote := strings.Cut(to, ":")
	return remote && host != "" && filepath.VolumeName(to) == "" && !filepath.IsAbs(to) && !strings.ContainsAny(host, `/\`)
}

// homeRelative drops a leading ~ or ~/ from a remote path: it is quoted, so the shell would not expand it, and ssh
// runs commands in the home folder already.
func homeRelative(p string) string {
	if rest, ok := strings.CutPrefix(p, "~"); ok && (rest == "" || rest[0] == '/') {
		return strings.TrimPrefix(rest, "/")
	}
	return p
}

// openSent opens local to send it as rel. A raw copy opens through openLeaf: a link or a hard link there is refused,
// never sent, since what it names may be a file never meant to leave (review 7bf21e67); the store copy and a
// backup_also folder, the user's own, open as they are.
func openSent(rel, local string) (*os.File, error) {
	// config.json's identity just before the open as well as after it: a link to its place opens whatever version is
	// there then, which an editor may replace before the check after (codex-review after 87fe64d30)
	before, err := configIdentity()
	if err != nil {
		return nil, err
	}
	f, err := openSentFile(rel, local)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if before != nil && os.SameFile(st, before) {
		f.Close()
		return nil, fmt.Errorf("%s: this home's config.json, never in the copy", local)
	}
	return refuseConfig(f, st, local)
}

// openSentFile opens local as openSent sends it, before the config.json checks.
func openSentFile(rel, local string) (*os.File, error) {
	if !strings.HasPrefix(rel, "raw/") {
		// never waiting, and only a regular file: one swapped for a FIFO since listing is refused (codex-review after
		// e64c1cfe5)
		f, err := os.OpenFile(local, os.O_RDONLY|openNoWait, 0)
		if err != nil {
			return nil, err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			f.Close()
			return nil, cmp.Or(err, fmt.Errorf("%s: not a regular file", local))
		}
		return f, nil
	}
	sub := filepath.FromSlash(strings.TrimPrefix(rel, "raw/"))
	// the raw folder as listed: a folder below it swapped for a link out of it is not opened as a root (review
	// f2ebcce7); "-archive ." lists paths with no folder before them (review 8746cfae)
	root, err := os.OpenRoot(cmp.Or(strings.TrimSuffix(local, sub), "."))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return openLeaf(root, sub, os.O_RDONLY)
}

// sentConfig is this home's config.json as a run found it when it started (takeConfigIdentity), nil when there is
// none; every file opened to be sent is checked against it (codex-review after 8a69b92e6, 082f60335).
var sentConfig os.FileInfo

// takeConfigIdentity sets sentConfig for this run; config.json there but unreadable stops the run, never let through.
func takeConfigIdentity() error {
	f, st, err := openConfigIdentity()
	if err != nil {
		return err
	}
	sentConfig = st
	// on Unix the very handle its identity was read from is held for the run, so its inode cannot be given to another
	// file meanwhile and that one taken for config.json (codex-review after 186128b63, a9ad0e2c5); on Windows an open
	// file could stop install rewriting it
	if f != nil && runtime.GOOS != "windows" {
		heldConfig = f
	} else if f != nil {
		f.Close()
	}
	return nil
}

// heldConfig keeps config.json's inode in use while a run lives (Unix only); releaseConfigIdentity closes it.
var heldConfig *os.File

// releaseConfigIdentity ends what takeConfigIdentity began.
func releaseConfigIdentity() {
	if heldConfig != nil {
		heldConfig.Close()
		heldConfig = nil
	}
	sentConfig = nil
}

// configIdentity is config.json's identity read now, through an open handle: on Windows os.Stat loads it only when
// compared, so a config replaced meanwhile would be the one compared (codex-review after 27bbd1730). nil when there is
// none; an error when it is there but cannot be read.
func configIdentity() (os.FileInfo, error) {
	f, st, err := openConfigIdentity()
	if f != nil {
		f.Close()
	}
	return st, err
}

// openConfigIdentity opens config.json and reads its identity from that handle, which it returns open (nil, nil, nil
// when there is none).
func openConfigIdentity() (*os.File, os.FileInfo, error) {
	// never waiting: a config.json swapped for a FIFO is refused at once (codex-review after 317fff457)
	f, err := os.OpenFile(filepath.Join(activeHome, "config.json"), os.O_RDONLY|openNoWait, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("config.json: %w", err)
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	if err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("config.json: %w", err)
	}
	return f, st, nil
}

// refuseConfig closes f and refuses it when it is this home's config.json, under whatever name: never in the copy
// (SPEC V1), even through a link swapped in after the listing.
// Checked against the one the run started with and the one there now, so one replaced whole meanwhile (an editor's
// atomic save) is refused too; config.json there but unreadable now refuses, never lets through (codex-review after
// 88b72c90f).
func refuseConfig(f *os.File, st os.FileInfo, local string) (*os.File, error) {
	if atConfigPlace(local) {
		f.Close()
		return nil, fmt.Errorf("%s: this home's config.json, never in the copy", local)
	}
	now, err := configIdentity()
	if err != nil {
		f.Close()
		return nil, err
	}
	for _, conf := range []os.FileInfo{sentConfig, now} {
		if conf != nil && os.SameFile(st, conf) {
			f.Close()
			return nil, fmt.Errorf("%s: this home's config.json, never in the copy", local)
		}
	}
	return f, nil
}

// folderDest is a host folder, sub, in the folder dir on a disk this machine sees. Every write, removal and restore
// read goes through one os.Root opened at dir, the configured destination (task 250): a folder below it swapped for a
// link out of it is not followed out.
type folderDest struct{ dir, sub string }

// at is rel's place under the root.
func (d folderDest) at(rel string) string { return filepath.Join(d.sub, filepath.FromSlash(rel)) }

// put writes exactly size bytes of r into rel: to a new file in the staging folder, then renamed into place, so a link
// at rel is refused and never written through, and a transfer cut halfway leaves rel as it was (task 250).
func (d folderDest) put(rel string, r io.Reader, size int64) error {
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	dst := d.at(rel)
	if st, err := root.Lstat(dst); err == nil && !st.Mode().IsRegular() {
		return fmt.Errorf("%s: %w", filepath.Join(d.dir, dst), errLink)
	}
	tmp, err := stage(root, filepath.Join(d.sub, stagingDir), r, size)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	if err = root.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
		err = root.Rename(tmp, dst) // replaces a hard link's name, never writes through it
	}
	if err != nil {
		root.Remove(tmp)
	}
	return err
}

// stage writes exactly size bytes of r to a new file of a random name, made exclusively, in the folder dir under root,
// and returns its name; a failure, a short read included, leaves nothing.
func stage(root *os.Root, dir string, r io.Reader, size int64) (string, error) {
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp := filepath.Join(dir, randomName()+".tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(r, size))
	if err = cmp.Or(err, f.Close()); err == nil && n != size {
		err = fmt.Errorf("%d bytes of %d", n, size)
	}
	if err != nil {
		root.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

func (d folderDest) files(rel string) (map[string]int64, error) {
	m := map[string]int64{}
	base := filepath.Join(d.dir, d.sub)
	err := filepath.WalkDir(filepath.Join(base, filepath.FromSlash(rel)), func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return ignoreMissing(err)
		}
		if !e.Type().IsRegular() { // a link in the backup is named, not skipped: a restore must not end with its copies
			return fmt.Errorf("%s: %w", p, errLink) // left out (review 2d03f0d4)
		}
		info, err := e.Info()
		if err == nil {
			r, _ := filepath.Rel(base, p)
			m[filepath.ToSlash(r)] = info.Size()
		}
		return err
	})
	return m, err
}

// ignoreMissing is err unless it says a file is not there (a folder not made yet).
func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (d folderDest) remove(rels []string) error {
	if len(rels) == 0 {
		return nil
	}
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var errs []error
	for _, r := range rels {
		errs = append(errs, root.Remove(d.at(r)))
	}
	return errors.Join(errs...)
}

// get reads rel through openLeaf: a link or a hard link in the backup folder is refused, not read, since what it names
// may be a file never meant to come into this home (task 250).
func (d folderDest) get(rel string, w io.Writer) error {
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := openLeaf(root, d.at(rel), os.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

// sshDest is a host folder on another machine, reached with the system's ssh, never asking for anything (BatchMode)
// and never waiting long (SPEC V2).
type sshDest struct{ host, base string }

const sshTimeout = 10 * time.Minute

// shq is s single-quoted for a POSIX shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (d sshDest) run(command string, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), sshTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "--", d.host, command)
	var errOut bytes.Buffer
	c.Stdin, c.Stdout, c.Stderr = in, out, &errOut
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 3 { // linkChk found a link (task 268)
			err = errLink
		}
		return fmt.Errorf("ssh %s: %w: %s", d.host, err, strings.Join(strings.Fields(errOut.String()), " "))
	}
	return nil
}

// at is rel's path at the destination; one starting with - gets ./ before it, so find, mkdir, mv, rm and cat never
// take it for an option (task 268).
func (d sshDest) at(rel string) string { return dashSafe(path.Join(d.base, rel)) }

func dashSafe(p string) string {
	if strings.HasPrefix(p, "-") {
		return "./" + p
	}
	return p
}

// linkChk is a shell function: linkChk <base> <path>... exits 3 naming the first link among base itself and every
// folder or file from base down to each path, so no put, get, remove or listing goes through a link planted at the
// destination (task 268). Each path is cut at / by parameter expansion, not field splitting, so it runs the same in
// sh, bash and zsh (a login shell on macOS, review 03217283d6f4355b) and any name is taken as it is. Known limit: a
// link swapped in after the check, while the command runs, is not caught.
const linkChk = `linkChk() { b=$1; shift; [ -L "$b" ] && { printf 'LINK %s\n' "$b" >&2; exit 3; }; ` +
	`for t; do d=$b; r=${t#"$b"}; r=${r#/}; while [ -n "$r" ]; do d=$d/${r%%/*}; ` +
	`[ -L "$d" ] && { printf 'LINK %s\n' "$d" >&2; exit 3; }; case $r in */*) r=${r#*/};; *) r=;; esac; done; done; }; `

// put sends size bytes of r on stdin into a new file in the staging folder and renames it into rel only when it holds
// exactly size bytes; one that does not is removed (task 250). No link at the destination is gone through (task 268).
// shortcut: one connection per file, slow on a first run over many raw files; batch them if that bites.
func (d sshDest) put(rel string, r io.Reader, size int64) error {
	p, tmp := d.at(rel), shq(d.at(stagingDir+"/"+randomName()+".tmp"))
	// umask 077: the copies are private there too; a folder at rel would take the file inside it, so it is refused
	// (review 2d03f0d4). mv across two file systems copies and deletes, so a cut could leave part of a file over the
	// complete copy at rel: when rel is there, a hard link from it into the staging folder proves both are one file
	// system first (ln fails across two, and the put fails with nothing moved); the probe is a staged name, cleaned if a
	// cut leaves it. A new rel has no copy to lose: a cut leaves it unrecorded, sent again next run (reviews 0f126810,
	// 8d714db2; advise trace-250-xdev).
	probe := shq(d.at(stagingDir + "/" + randomName() + ".tmp"))
	// A new rel is made by ln from the staged file: whole at once, and refused across two file systems too (review
	// 61602bec: a cut mv there would leave part of a file that restore takes). linkChk first, over the staging folder,
	// the copy's folders and the copy itself; set -C: the staged file is new, never written through a link (task 268).
	// When rel's folder is on another file system than the staging folder (a disk mounted inside the backup folder:
	// df -P names two), the bytes go into a new file beside rel instead, created exclusively (set -C), checked, and
	// renamed over rel within that folder, atomic; only a file this command created is removed on failure, and a
	// connection cut halfway leaves it there, never deleted by its name's shape (task 279, advise trace-279).
	staging, dir := shq(d.at(stagingDir)), shq(dashSafe(path.Dir(p)))
	beside := shq(dashSafe(path.Dir(p)) + "/.trace-" + randomName() + ".tmp")
	return d.run(fmt.Sprintf("%slinkChk %s %s %s %s %s && umask 077 && mkdir -p %s %s || exit 1; "+
		// the two rows with their usage numbers blanked (they change under writes, review fd74bebf15ef6f75): file
		// system and mount point; a df that fails fails the put
		"f=$(df -P %s %s) || exit 1; if [ $(($(printf '%%s\\n' \"$f\" | tail -n 2 | awk '{ $2 = $3 = $4 = $5 = \"\"; print }' | uniq | wc -l))) -eq 1 ]; then "+
		"set -C && cat > %s && [ $(($(wc -c < %s))) -eq %d ] && [ ! -d %s ] && "+
		"{ if [ -e %s ]; then ln %s %s && rm -f %s && mv %s %s; else ln %s %s && rm -f %s; fi; } || { rm -f %s %s; exit 1; }; "+
		// nothing at all of that name may be there (a FIFO passes set -C, review 6332bd065d68577c); the file is ours from
		// its creation, so a write that fails later removes it; it is opened once (fd 3) and written through that, never
		// reopened by name (review d0a5e9669d0396f4)
		"else m=; set -C; { ! [ -e %s ] && ! [ -L %s ] && exec 3> %s && m=1 && cat >&3 && exec 3>&- && [ $(($(wc -c < %s))) -eq %d ] && [ ! -d %s ] && mv -f %s %s; } || { [ -z \"$m\" ] || rm -f %s; exit 1; }; fi",
		linkChk, shq(d.at("")), tmp, probe, shq(p), beside, staging, dir,
		staging, dir,
		tmp, tmp, size, shq(p),
		shq(p), shq(p), probe, probe, tmp, shq(p), tmp, shq(p), tmp, tmp, probe,
		beside, beside, beside, beside, size, shq(p), beside, shq(p), beside), io.LimitReader(r, size), io.Discard)
}

// randomName is 16 hex digits: a name no other file has, for a temporary one.
var randomName = func() string { // a var: a test makes two names meet (task 279)
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (d sshDest) files(rel string) (map[string]int64, error) {
	var out bytes.Buffer
	p := shq(d.at(rel))
	// Every record ends with a NUL, which no name holds (task 251): "<wc -c's size line>\n<path>" for a plain file,
	// "L\n<path>" for anything neither a folder nor a plain file (a link, a FIFO: named, review 8ea862b8; a raw/ that is
	// a link would else list no copies, review 8d714db2). The name is printed by the shell, never quoted by wc, and a
	// file whose wc or printf fails fails the listing instead of dropping out (advise trace-251).
	// shortcut: one wc per file, 25 s for 10,000 files on the Mac mini; a stat per platform if the raw folder grows ten times.
	// linkChk first: a host folder, or one on the way, that is a link (dangling too) is errLink, not an empty listing
	// (task 268; advise trace-251-p3)
	if err := d.run(fmt.Sprintf("%sLC_ALL=C; export LC_ALL; linkChk %s %s; if [ -d %s ]; then find %s "+
		`\( ! -type d ! -type f -exec sh -c 'for f; do printf "L\n%%s\000" "$f" || exit 1; done' sh {} + \) -o `+
		`\( -type f -exec sh -c 'for f; do wc -c < "$f" && printf "%%s\000" "$f" || exit 1; done' sh {} + \); fi`,
		linkChk, shq(d.at("")), p, p, p), nil, &out); err != nil {
		return nil, err
	}
	m, err := nulFiles(out.String(), d.at(""))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", d.host, err)
	}
	return m, nil
}

// nulFiles reads the ssh listing's NUL-ended records of the files under base, by their path inside it. A record cut
// short, one of no size, a path outside base, or a thing that is not a plain file (errLink) fails the whole listing:
// a copy left out would read as one never sent.
func nulFiles(out, base string) (map[string]int64, error) {
	m := map[string]int64{}
	if out == "" {
		return m, nil
	}
	if !strings.HasSuffix(out, "\x00") {
		return nil, fmt.Errorf("the backup's listing was cut short")
	}
	for _, rec := range strings.Split(out[:len(out)-1], "\x00") {
		head, name, ok := strings.Cut(rec, "\n")
		if ok && head == "L" { // the host folder itself too, a link (review efd9fd80124336da)
			return nil, fmt.Errorf("%s is not a plain file or folder: %w", name, errLink)
		}
		rel, inside := strings.CutPrefix(name, base+"/")
		if !ok || !inside || rel == "" {
			return nil, fmt.Errorf("a file name in the backup cannot be read (%q)", rec)
		}
		size, err := strconv.ParseInt(strings.TrimSpace(head), 10, 64)
		if err != nil || size < 0 {
			return nil, fmt.Errorf("a file in the backup has no size (%q)", rec)
		}
		m[rel] = size
	}
	return m, nil
}

func (d sshDest) remove(rels []string) error {
	if len(rels) == 0 {
		return nil
	}
	quoted := make([]string, len(rels))
	for i, r := range rels {
		quoted[i] = shq(d.at(r))
	}
	// the paths once, as arguments: a cleanup batch stays within the command's length (review 03217283d6f4355b)
	return d.run(linkChk+"set -- "+strings.Join(quoted, " ")+` && linkChk `+shq(d.at(""))+` "$@" && rm -f "$@"`, nil, io.Discard)
}

// get reads rel when it, and every folder from the host folder down to it, is no link, and it is a plain file with
// no second hard link but those in the staging folder, which a put cut between its ln and its rm leaves (review
// e8422ab425310a62): read-only, nothing is removed (task 268, as folderDest.get's openLeaf).
func (d sshDest) get(rel string, w io.Writer) error {
	p, staging := shq(d.at(rel)), shq(d.at(stagingDir))
	return d.run(fmt.Sprintf(`%slinkChk %s %s; [ -e %s ] || { printf 'no such file\n' >&2; exit 1; }; [ -f %s ] || exit 3; `+
		// one x per name, a name's newline counts nothing (review of 8f6323a31); find's own status, not a pipe's
		// (review b9a877d513575204); test -ef compares device and inode, where macOS find -samefile reads only the
		// inode (review 24cfd64fc372cc4f); the copy's path goes in T, since GNU find replaces {} inside any argument
		// (review 60eb90534a2005bd)
		`s=0; if [ -d %s ]; then T=%s; export T; x=$(find %s -type f -exec sh -c 'test "$1" -ef "$T"' sh {} \; -exec printf x \;) || exit 1; s=${#x}; fi; `+
		`n=$(find %s -prune -links +$((s+1)) -print) || exit 1; [ -z "$n" ] || { printf 'HARD LINK %%s\n' %s >&2; exit 3; }; cat %s`,
		linkChk, shq(d.at("")), p, p, p, staging, p, staging, p, p, p), nil, w)
}

// cmdBackup makes a copy now, one at a time (the lock next to the store), or with -check checks the newest.
func cmdBackup(o opts) error {
	// the home's backup.json, destination and retention would be shared: a run could prune the home's snapshots and
	// mark the home backed up (task 278, advise trace-278)
	if o.otherStore {
		return fmt.Errorf("backup copies this home's store only; %s is another: give it a home of its own (-home) with a backup destination of its own; nothing done (SPEC V1)", o.dbPath)
	}
	if !backupOn() {
		return errors.New("no backup destination: install again with -backup-to <folder or host:path>")
	}
	if o.check {
		return checkBackup(o)
	}
	lock, err := tryLock(o.dbPath + ".backup.lock")
	if err != nil {
		return err
	}
	if lock == nil {
		fmt.Println("a backup is running; skipped")
		return nil
	}
	defer lock.Close()
	if o.adopt {
		return adoptStamps()
	}
	st, err := runBackup(o, time.Now().UTC())
	if err == nil {
		fmt.Printf("copied to %s: the store (%d bytes gzipped), %d bytes of new or changed files, in %.0f s\n",
			st.FilesTo, st.StoreBytes, st.SentBytes, st.Seconds)
	}
	return err
}

// adoptStamps binds backup.json's stamps that name no place to this destination, sending nothing (decision #177).
func adoptStamps() error {
	// an unreadable backup.json is refused, not overwritten (review 0bc905bb); a missing or empty one has nothing to
	// adopt, and one written here would let -check pass with no records (Codex reviews c53026b7, 531cd471)
	st, err := recordedState()
	if err != nil {
		return fmt.Errorf("backup -adopt: %w", err)
	}
	place := backupPlace()
	if st.FilesTo != "" && st.FilesTo != place { // only stamps from before (no place) or this one's (codex-review after ef57f6967)
		return fmt.Errorf("backup -adopt: backup.json records copies sent to another destination, %s: run trace backup to send them to %s", st.FilesTo, place)
	}
	st.FilesTo = place
	if err := writeBackupState(st); err != nil {
		return err
	}
	fmt.Printf("adopted %d recorded copies as sent to %s; a copy missing there or of another size is sent again\n", len(st.Files), st.FilesTo)
	return nil
}

// runBackup makes one copy and records it in backup.json, success or not (SPEC V1, V3).
func runBackup(o opts, now time.Time) (backupState, error) {
	st, warn, err := stateForWrite()
	if err != nil {
		return st, err
	}
	st.LastAttempt = now.Format(time.RFC3339)
	err = copyAll(o, &st, now)
	st.Seconds = time.Since(now).Seconds()
	st.LastError = ""
	if e := errors.Join(warn, err); e != nil { // the set-aside warning stays even when the copy succeeds
		st.LastError = e.Error()
	}
	if err == nil {
		st.LastSuccess = st.LastAttempt
	}
	if warn != nil {
		fmt.Fprintln(os.Stderr, "trace:", warn)
	}
	return st, errors.Join(err, writeBackupState(st))
}

// stateForWrite is backup.json for a run about to rewrite it. One that cannot be read is first set aside as
// backup.json.unreadable (one kept), and warn says so; the run starts from empty stamps, so all is sent again. If it
// cannot be set aside, err stops the run before anything is written (advise trace-250-r3).
func stateForWrite() (st backupState, warn, err error) {
	st, lerr := loadBackupState()
	if lerr == nil {
		return st, nil, nil
	}
	p := backupStatePath()
	if err := os.Rename(p, p+".unreadable"); err != nil {
		return st, nil, fmt.Errorf("backup.json cannot be read (%v) nor set aside: %w", lerr, err)
	}
	return st, fmt.Errorf("backup.json could not be read (%v): kept as backup.json.unreadable; every file is sent again", lerr), nil
}

// copyAll sends what a copy holds, in order: leftover staging files out, a snapshot of the store taken, the mirrors,
// then that snapshot published and the old store copies out, so a run that fails leaves the last complete copy as it
// was, and the store never says more was read than the mirror holds. A file is recorded in st.Files as it is sent; the files gone from the source drop out only when every file
// was sent. A <name>.part an older TRACE left is not removed: it cannot be told from a file of the user's (task 250).
func copyAll(o opts, st *backupState, now time.Time) error {
	// config.json's identity first, before the destination is opened or listed, so it is the one this run started with
	// (publish review of v0.3.124, sixth pass; advise trace-250-r23)
	if err := takeConfigIdentity(); err != nil {
		return err
	}
	defer releaseConfigIdentity()
	d, all, err := openChecked(o)
	if err != nil {
		return err
	}
	markStale(st, placeOf(d), all)
	if err := d.remove(matching(all, leftover)); err != nil {
		return err
	}
	removeAbandonedSnapshots()
	snap, err := storeSnapshot(o.dbPath) // before the mirrors, published after them
	if err != nil {
		return err
	}
	defer removeSnapshot(snap)
	list, err := listToSend(o, st, all)
	if err == nil {
		st.SentBytes, err = sendChanged(d, list, st.Files)
	}
	if err != nil {
		return err
	}
	// files gone from the source drop out; the others keep the stamp they were sent with
	maps.DeleteFunc(st.Files, func(rel string, _ sentStamp) bool { _, ok := list[rel]; return !ok })
	// the store copy, taken before the mirrors, is published, and old ones pruned, last, once the mirrors are sent: a
	// run failing halfway neither replaces nor prunes the last complete copy, nor leaves one more per failed run (publish
	// review of v0.3.124, second pass; codex-review after a9913488a)
	name, err := copyName(now, matching(all, isStoreCopy))
	if err != nil {
		return err
	}
	if st.StoreBytes, err = storePut(d, snap, name); err != nil {
		return err
	}
	return pruneCopies(d, all, name, cmp.Or(cfg.BackupKeep, 7))
}

// openChecked opens the destination and lists it, refusing one inside what the backup copies or whose raw is a file.
func openChecked(o opts) (dest, map[string]int64, error) {
	d, err := openDest(cfg.BackupTo)
	if err != nil {
		return nil, nil, err
	}
	if err := destInSource(d, o.archive); err != nil {
		return nil, nil, err
	}
	all, err := d.files("")
	if err != nil {
		return nil, nil, err
	}
	if err := rawNotAFolder(all, cfg.BackupTo); err != nil { // a backup restore would refuse is no success (review 146eb81f)
		return nil, nil, err
	}
	return d, all, nil
}

// markStale marks unsent the stamps that cannot be trusted at the place to, whose listing is all.
func markStale(st *backupState, to string, all map[string]int64) {
	// the stamps say what was sent to one place: at another, back at an earlier one, or with no place kept (a backup.json
	// from before), nothing is taken as sent (publish review of v0.3.124; advise trace-250-legacy, option B); backup -adopt binds
	// them to this place instead. They are marked unsent, not dropped, so a run that fails first leaves backup -check
	// naming them (review 0bc905bb)
	if st.FilesTo != to {
		for rel := range st.Files {
			st.Files[rel] = sentStamp{Size: -1}
		}
		st.FilesTo = to
	}
	// a file the destination lacks, or holds at another size, is sent again whatever its stamp says: one an older TRACE
	// removed as a .part leftover, or one lost there (review e0571e8e). Its stamp is marked, not dropped, and at once, so
	// a run that fails before sending it leaves backup -check still naming it (review c07483d3).
	for rel, s := range st.Files {
		if size, ok := all[rel]; !ok || size != s.Size {
			st.Files[rel] = sentStamp{Size: -1}
		}
	}
}

// listToSend lists the mirrors to send, marks them unsent in st, and records on disk that this run has not finished.
func listToSend(o opts, st *backupState, all map[string]int64) (map[string]listed, error) {
	list, err := mirrorList(o.archive)
	// nothing of a snapshot folder, this run's or an abandoned one's, from a raw or backup_also folder holding the data
	// folder (codex-review after 87b48f1c7: -archive may point there too)
	// config.json as the run started and as it is after listing: a link to one saved since is left out, not a failure
	// later when opened (codex-review after aa8e635c3)
	confNow, cerr := configIdentity()
	if cerr != nil {
		return nil, cerr
	}
	receipts := underFolder(filepath.Join(dataDir(activeHome, cfg), receiptsDir)) // TRACE's own, by identity (task 253)
	maps.DeleteFunc(list, func(_ string, f listed) bool {
		target := throughLink(f.path) // a backup_also link is sent as what it names (publish review ab1516c6)
		return inSnapshotFolder(f.path) || inSnapshotFolder(target) || receipts(f.path) || receipts(target) || isConfigFile(f.path, sentConfig) || isConfigFile(f.path, confNow)
	})
	if err == nil {
		names := slices.Collect(maps.Keys(list))
		kept := matching(all, keptCopy)
		err = cmp.Or(refuseBadNames(names), refuseKeptCase(names, kept)) // before any byte is sent
	}
	markUnsent(list, st.Files) // what was listed, even by a listing that failed
	// on disk before any mirror is replaced: a run killed halfway sends those again (publish review of v0.3.124, fourth
	// pass)
	// saying this attempt has not finished: the run's last write replaces it with how it ended, and a run killed before
	// that leaves this, not an older run's error (codex-review after ec7aefdf8)
	if err == nil {
		mid := *st
		mid.LastError = "the backup started at " + st.LastAttempt + " is running or did not finish" // seen by a start mid-run
		err = writeBackupState(mid)
	}
	return list, err
}

// matching are the paths of m that keep accepts, sorted.
func matching(m map[string]int64, keep func(string) bool) []string {
	var out []string
	for p := range m {
		if keep(p) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// storeCopy sends a consistent copy of the store, made with VACUUM INTO in the data folder and gzipped there; both
// temporary files are deleted whatever happens. It returns the gzipped size.
// storeSnapshot writes a consistent gzipped copy of the store to a temporary file next to it and returns its path, to
// be removed by the caller. It is taken before the mirrors are sent: what the store says was read from a transcript is
// then never more than the copy holds (codex-review after 107ee3681).
// It is made in a folder of its own, made new for this run, so no file of the user's is overwritten or removed; the
// caller removes that folder with removeSnapshot (codex-review after 53e6e0039). Its mark is held locked until then,
// so no other run takes it for abandoned (codex-review after 49a385eeb).
//
// Ownership (task 253): before anything goes in the folder, TRACE writes a receipt in <data>/receiptsDir naming it,
// with a random token, and the mark holds the same token. Only a folder whose mark matches its receipt is ever taken
// for an abandoned snapshot: a mark planted without one, or left empty by a version before, is never removed. The folder
// stays open from its making to its removal, so a folder swapped in under its name is never the one cleaned.
//
// SQLite writes the copy by its path name (vacuum into, which takes a missing or an empty file); the folder is checked
// to be still the one made, with no store.db in it, before, and still the one made after; the copy is then read,
// compressed and sent through the folder opened, and only names that were not there are removed. Known limit: a folder
// swapped in under the name during the vacuum gets the store's copy as its store.db, if missing or empty, and it stays
// there (advise trace-253).
func storeSnapshot(dbPath string) (*snapshot, error) {
	s, token, err := newSnapshotFolder()
	if err != nil {
		return nil, err
	}
	err = s.markWith(token)
	if err == nil {
		err = s.vacuum(dbPath)
	}
	if err == nil {
		err = s.gzip()
	}
	if slices.Contains(s.stillOurs(), "store.db") && s.root.Remove("store.db") == nil { // through the folder made
		delete(s.ours, "store.db")
	}
	if err != nil {
		removeSnapshot(s)
		return nil, err
	}
	return s, nil
}

// newSnapshotFolder makes the snapshot folder in the data folder, writes its receipt with a new token, and opens it as
// the folder made: one swapped in under its name later is never used (Codex review 5530814e).
func newSnapshotFolder() (*snapshot, string, error) {
	dir, err := os.MkdirTemp(dataDir(activeHome, cfg), "backup-store-*")
	if err != nil {
		return nil, "", err
	}
	s := &snapshot{dir: dir, name: filepath.Base(dir)}
	made, err := os.Lstat(dir)
	if err != nil {
		return nil, "", err
	}
	token := randomName() + randomName()
	if s.receipt, err = writeReceipt(s.name, token); err != nil {
		if r := openAs(dir, made); r != nil { // only the folder made, still empty
			r.Close()
			removeFolderOnly(dir)
		}
		return nil, "", err
	}
	if s.root = openAs(dir, made); s.root == nil {
		dropReceipt(s.name, s.receipt)
		return nil, "", fmt.Errorf("the snapshot folder %s changed as it was made", dir)
	}
	return s, token, nil
}

// vacuum writes the store's copy as store.db in the snapshot folder, which must be, by its name, the folder opened
// before and after.
func (s *snapshot) vacuum(dbPath string) error {
	if !s.stillAtName() {
		return fmt.Errorf("the snapshot folder %s was replaced", s.dir)
	}
	// made new and empty first, which vacuum into takes: a store.db there already, or put there meanwhile, is never
	// this run's (Codex review f3697b3b)
	f, err := s.create("store.db", os.O_WRONLY)
	if err != nil {
		return fmt.Errorf("the new snapshot folder %s: %w", s.dir, err)
	}
	f.Close()
	err = vacuumInto(dbPath, filepath.Join(s.dir, "store.db"))
	if err == nil && !s.stillAtName() {
		err = fmt.Errorf("the snapshot folder %s was replaced while the store was copied", s.dir)
	}
	return err
}

// stillAtName says the snapshot's name still names the folder opened.
func (s *snapshot) stillAtName() bool {
	opened, err := s.root.Stat(".")
	now, lerr := os.Lstat(s.dir)
	return err == nil && lerr == nil && now.IsDir() && os.SameFile(opened, now)
}

// snapshot is a store snapshot's folder, open from its making to its removal, and its mark, held locked.
type snapshot struct {
	root      *os.Root
	dir, name string
	mark      *os.File
	ours      map[string]os.FileInfo // the files this run made there, each created new, by name and identity
	receipt   os.FileInfo            // its receipt as written
}

// create makes name new in the folder, through it, and records it as this run's (Codex review f3697b3b).
func (s *snapshot) create(name string, flag int) (*os.File, error) {
	f, err := s.root.OpenFile(name, flag|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil { // made but not known as made: removed now, never later by name (Codex advise trace-253)
		f.Close()
		s.root.Remove(name)
		return nil, err
	}
	if s.ours == nil {
		s.ours = map[string]os.FileInfo{}
	}
	s.ours[name] = st
	return f, nil
}

// openOwn opens name, which this run made, through the folder, only if it is still the file made and, if nonEmpty,
// holds something: a folder swapped during the vacuum leaves the run's own store.db empty (Codex advise trace-253).
func (s *snapshot) openOwn(name string, nonEmpty bool) (*os.File, error) {
	f, err := openLeaf(s.root, name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && (s.ours[name] == nil || !os.SameFile(st, s.ours[name]) || nonEmpty && st.Size() == 0) {
		err = fmt.Errorf("%s in the snapshot folder %s is not the one this run made, or is empty", name, s.dir)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// stillOurs is, of the files this run made, those still there as made: one replaced since is not removed.
func (s *snapshot) stillOurs() []string {
	var names []string
	for n, made := range s.ours {
		if now, err := s.root.Lstat(n); err == nil && os.SameFile(now, made) {
			names = append(names, n)
		}
	}
	return names
}

// markWith makes the mark, holding token, through the open folder, and locks it.
func (s *snapshot) markWith(token string) error {
	f, err := s.root.OpenFile(snapshotMark, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	s.mark = f
	// locked before the token is in it: another run sharing the data folder never finds it matching and unheld
	// (publish review of v0.3.127)
	if ok, err := lockHandle(f); !ok {
		return cmp.Or(err, errors.New("the new snapshot folder's mark is held"))
	}
	_, err = f.WriteString(token)
	return err
}

// snapshotToken is the token storeSnapshot makes: 32 lowercase hex digits (two randomName).
var snapshotToken = regexp.MustCompile(`^[0-9a-f]{32}$`)

// receiptsDir, in the data folder, holds one receipt per snapshot folder TRACE made: its name, holding the token its
// mark holds. Never mirrored, never restored into.
const receiptsDir = ".trace-snapshot-receipts"

func receiptPath(name string) string { return filepath.Join(dataDir(activeHome, cfg), receiptsDir, name) }

// receiptsRoot opens the receipts folder as a folder, never through a link put at its name (Codex advise trace-253).
func receiptsRoot(name string, make bool) (*os.Root, error) {
	dir := filepath.Dir(receiptPath(name))
	if make {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	if root := openSameDir(dir); root != nil {
		return root, nil
	}
	return nil, fmt.Errorf("%s is not a folder of its own", dir)
}

// writeReceipt records that TRACE made the snapshot folder name with token: a new file, through the receipts folder.
// It returns the receipt's identity.
func writeReceipt(name, token string) (os.FileInfo, error) {
	root, err := receiptsRoot(name, true)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString(token)
	st, serr := f.Stat()
	if err = cmp.Or(err, serr, f.Sync(), f.Close()); err != nil {
		if now, lerr := root.Lstat(name); serr == nil && lerr == nil && os.SameFile(now, st) { // only the one written
			root.Remove(name)
		}
		return nil, err
	}
	return st, nil
}

// dropReceipt removes name's receipt only while it is still the file id: one put in its place, or in a receipts
// folder put in place of the first, stays (Codex review fce0ca15).
func dropReceipt(name string, id os.FileInfo) {
	root, err := receiptsRoot(name, false)
	if err != nil {
		return
	}
	defer root.Close()
	if now, err := root.Lstat(name); err == nil && id != nil && os.SameFile(now, id) {
		root.Remove(name)
	}
}

// readReceipt is the token of name's receipt and the receipt's identity, read through the receipts folder opened as a
// folder (not a link) as a plain file of its own (no link, no hard link): nil when there is none such (Codex review
// f3697b3b).
func readReceipt(name string) (string, os.FileInfo) {
	root := openSameDir(filepath.Dir(receiptPath(name)))
	if root == nil {
		return "", nil
	}
	defer root.Close()
	f, err := openLeaf(root, name, os.O_RDONLY)
	if err != nil {
		return "", nil
	}
	defer f.Close()
	st, err := f.Stat()
	b, rerr := io.ReadAll(io.LimitReader(f, 64))
	if err != nil || rerr != nil {
		return "", nil
	}
	return string(b), st
}

// snapshotMark is the file storeSnapshot puts first in each snapshot folder and holds locked while the run lives: the
// only proof a folder is TRACE's.
const snapshotMark = ".trace-backup-snapshot"

// snapshotFile says name may be in a snapshot folder: the mark, the store copy, its gzip, or SQLite's own files beside
// it (a run killed mid-VACUUM leaves store.db-journal; codex-review after 49a385eeb).
func snapshotFile(name string) bool {
	switch name { // exactly these: a user's store.db.notes is not one (codex-review after 87b48f1c7)
	case snapshotMark, "store.db", "store.db.gz", "store.db-journal", "store.db-wal", "store.db-shm":
		return true
	}
	return false
}

// removeAbandonedSnapshots removes the snapshot folders a killed run left in the data folder: a backup-store-* folder
// holding snapshotMark, otherwise only snapshotFile names, whose mark no live run holds locked; any other is left
// (codex-review after f9fee9aad, 49a385eeb; advise trace-250-r9).
func removeAbandonedSnapshots() {
	data := dataDir(activeHome, cfg)
	found, _ := os.ReadDir(data) // read, not globbed: a data folder named with [ ] is no pattern (codex-review after dcc9890b7)
	for _, f := range found {
		if !f.IsDir() || !strings.HasPrefix(f.Name(), "backup-store-") {
			continue
		}
		removeAbandoned(filepath.Join(data, f.Name()), f.Name())
	}
}

// removeAbandoned removes the snapshot folder dir if it is TRACE's and no live run holds it: a receipt for name, the
// folder opened once (openSameDir) and everything after through it, only snapshotFile names in it, each a plain file,
// and its mark, opened without being made, locked, and holding the receipt's token (task 253).
func removeAbandoned(dir, name string) {
	token, receipt := readReceipt(name)
	if receipt == nil {
		return // no receipt: not shown to be TRACE's, so it stays
	}
	root := openSameDir(dir)
	if root == nil {
		return
	}
	names, ours := snapshotNames(root)
	var mark *os.File
	if ours {
		mark = ownMark(root, token, receipt)
	}
	if mark == nil {
		root.Close()
		return
	}
	if cleanSnapshot(root, dir, mark, names) {
		dropReceipt(name, receipt)
	}
}

// ownMark is the folder's mark, opened as a plain file without being made and locked, when it holds token; nil when it
// is missing, held by a live run, or holds anything else.
func ownMark(root *os.Root, token string, receipt os.FileInfo) *os.File {
	if !snapshotToken.MatchString(token) { // empty, or not one TRACE makes: proves nothing (Codex review 5530814e)
		return nil
	}
	f, err := openLeaf(root, snapshotMark, os.O_RDWR)
	if err != nil {
		return nil
	}
	st, err := f.Stat()
	// the receipt must be a file of its own, not the mark (Codex review f3697b3b); a mark not yet holding a whole token
	// is a live run's in the making, never locked here (Codex review b4e80697)
	if err != nil || os.SameFile(st, receipt) || st.Size() != int64(len(token)) {
		f.Close()
		return nil
	}
	if ok, _ := lockHandle(f); ok {
		if b, err := io.ReadAll(io.LimitReader(f, int64(len(token))+1)); err == nil && string(b) == token { // bounded (Codex review fce0ca15)
			return f
		}
	}
	f.Close()
	return nil
}

// snapshotNames lists the open folder and says whether it is a snapshot folder: the mark there, and only snapshotFile
// names, each a plain file.
func snapshotNames(root *os.Root) ([]string, bool) {
	d, err := root.Open(".")
	if err != nil {
		return nil, false
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	ours, marked := err == nil, false
	var names []string
	for _, e := range entries {
		marked = marked || e.Name() == snapshotMark
		ours = ours && e.Type().IsRegular() && snapshotFile(e.Name())
		names = append(names, e.Name())
	}
	return names, ours && marked
}

// cleanSnapshot removes names through the open folder root, holding mark until they are gone; then the mark, and dir,
// as a folder only, if it is still the folder root opened and nothing else is in it. A file put there under another
// name stays, and so does the folder; a file that cannot be removed keeps the mark, so the folder stays known as a
// snapshot (codex-review after 6f968caca, 3be929e07). It says whether the mark went: the folder is no longer a
// snapshot. Known limit: removal is by name, so a file another process (the same user too) puts at one of names after
// its identity was checked is removed (advise trace-253; follow-up story).
func cleanSnapshot(root *os.Root, dir string, mark *os.File, names []string) bool {
	// the mark held must still be the file at its name, before anything is removed and again right before the mark is:
	// one put there since keeps the folder as it is (Codex review fce0ca15)
	failed := !markAtName(root, mark) || removeNames(root, names) || !markAtName(root, mark)
	if mark != nil {
		mark.Close()
	}
	if failed || root.Remove(snapshotMark) != nil {
		root.Close()
		return false
	}
	opened, err := root.Stat(".")
	root.Close()
	if now, lerr := os.Lstat(dir); err == nil && lerr == nil && now.IsDir() && os.SameFile(opened, now) {
		removeFolderOnly(dir) // a folder swapped in since, empty, is the one residual (advise trace-253)
	}
	return true
}

// markAtName says the mark held is the file at the mark's name in root; with none held there is nothing to compare.
func markAtName(root *os.Root, mark *os.File) bool {
	if mark == nil {
		return true
	}
	held, err := mark.Stat()
	now, lerr := root.Lstat(snapshotMark)
	return err == nil && lerr == nil && os.SameFile(held, now)
}

// openSameDir opens dir as a root, or nil when it is not a folder or was swapped between the look and the open.
func openSameDir(dir string) *os.Root {
	before, err := os.Lstat(dir)
	if err != nil {
		return nil
	}
	return openAs(dir, before)
}

// openAs opens dir as a root when it is still the folder before is: nil otherwise.
func openAs(dir string, before os.FileInfo) *os.Root {
	if !before.IsDir() {
		return nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	if now, err := root.Stat("."); err != nil || !os.SameFile(now, before) {
		root.Close()
		return nil
	}
	return root
}

// removeNames removes names under root but the mark, and says whether one that is there could not be removed.
func removeNames(root *os.Root, names []string) (failed bool) {
	for _, n := range names {
		if n == snapshotMark {
			continue
		}
		if err := root.Remove(n); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = true
		}
	}
	return failed
}

// removeSnapshot releases the mark and removes the folder storeSnapshot made, through the folder it opened then, and
// its receipt once the mark is gone.
func removeSnapshot(s *snapshot) {
	if s.mark == nil { // the mark there is not this run's: it stays, and so does the folder (Codex advise trace-253)
		removeNames(s.root, s.stillOurs())
		s.root.Close()
		dropReceipt(s.name, s.receipt)
		return
	}
	if cleanSnapshot(s.root, s.dir, s.mark, s.stillOurs()) {
		dropReceipt(s.name, s.receipt)
	}
}

// isConfigFile says p is this home's config.json: never in the copy (SPEC V1), even from a backup_also folder holding
// the home, and under any name a link to it has there (publish review of v0.3.124, third pass; codex-review after
// 742ad5e95). conf is config.json's own stat, nil when there is none.
func isConfigFile(p string, conf os.FileInfo) bool {
	if atConfigPlace(p) {
		return true
	}
	if conf == nil {
		return false
	}
	a, err := os.Stat(p)
	return err == nil && os.SameFile(a, conf)
}

// atConfigPlace says p is the home's config.json by its place, whatever file is there now: an editor saving it again
// and again during a run never slips between two identities (codex-review after 317fff457).
func atConfigPlace(p string) bool {
	if filepath.Base(p) != "config.json" {
		return false
	}
	dir, err1 := os.Stat(filepath.Dir(p))
	home, err2 := os.Stat(activeHome)
	return err1 == nil && err2 == nil && os.SameFile(dir, home)
}

// refuseBadNames fails on a name that is not UTF-8, and when two names have the same key under ToLower(ToUpper(name)), naming both, on every
// destination: one that folds case would keep only one of them. Not a full Unicode folding, and no other equivalence a
// destination may apply (publish review of v0.3.124, fifth pass; advise trace-250-r20, r21).
func refuseBadNames(names []string) error {
	seen := map[string][2]string{} // the case key of a name, or of a folder on its way -> that prefix, the first name with it
	for _, rel := range slices.Sorted(slices.Values(names)) {
		// a line break is kept: the ssh listing frames names with NUL (task 251)
		if !utf8.ValidString(rel) { // backup.json's JSON would keep another name, and -check look for that (task 253)
			return fmt.Errorf("%q is not valid UTF-8, which backup.json cannot keep as it is: rename it", rel)
		}
		// each folder on the way too: raw/P/uno and raw/p/dos land in one folder there (task 252)
		for i := range len(rel) + 1 {
			if i < len(rel) && rel[i] != '/' {
				continue
			}
			k := caseKey(rel[:i])
			other, ok := seen[k]
			if !ok {
				seen[k] = [2]string{rel[:i], rel}
			} else if other[0] != rel[:i] {
				return fmt.Errorf("%s and %s differ only in case, and a destination may keep only one: rename one", other[1], rel)
			}
		}
	}
	return nil
}

// refuseKeptCase fails, naming both, when a name to send, or a folder on its way, is apart only in case from one of
// the copies kept at the destination: there a destination that folds case merges them, and restore on one that folds
// case could keep only one (task 253). The same name passes; kept copies apart only among themselves do not stop
// this run, as nothing it sends adds to that.
func refuseKeptCase(send, kept []string) error {
	seen := map[string][2]string{} // case key of a name to send, or of a folder on its way -> that prefix, the name
	for _, rel := range send {
		eachPrefix(rel, func(p string) {
			if _, ok := seen[caseKey(p)]; !ok {
				seen[caseKey(p)] = [2]string{p, rel}
			}
		})
	}
	var err error
	for _, rel := range slices.Sorted(slices.Values(kept)) {
		eachPrefix(rel, func(p string) {
			if s, ok := seen[caseKey(p)]; ok && s[0] != p && err == nil {
				err = fmt.Errorf("%s and %s, already at the destination, differ only in case, and a destination may keep only one: rename %s", s[1], rel, s[1])
			}
		})
	}
	return err
}

// keptCopy says p, a path at the destination, is a raw or also copy for refuseKeptCase, its first folder told case
// folded: RAW/p/A is the copy raw/p/a would replace where case is folded (publish review of v0.3.127).
func keptCopy(p string) bool {
	k := caseKey(p)
	return (strings.HasPrefix(k, "raw/") || strings.HasPrefix(k, "also/")) && !leftover(p)
}

// eachPrefix calls f with each folder on the way to rel, then rel.
func eachPrefix(rel string, f func(string)) {
	for i := range len(rel) + 1 {
		if i == len(rel) || rel[i] == '/' {
			f(rel[:i])
		}
	}
}

// inSnapshotFolder says p is in a snapshot folder: a backup-store-* folder right in the data folder holding the mark as
// a regular file. Never mirrored, a live run's or an abandoned one's; a folder elsewhere with a file of that name is
// the user's (codex-review after c497e9cc2, 49a385eeb, 87b48f1c7).
func inSnapshotFolder(p string) bool {
	dir := filepath.Dir(p)
	// only the names a snapshot holds: a user's store.db.notes there is mirrored (codex-review after 6f968caca)
	// told case folded, as restore tells them: a link spelling BACKUP-STORE-x/STORE.DB reaches it where case is folded
	// (advise trace-253, publish review ab1516c6)
	if !snapshotFile(caseKey(filepath.Base(p))) || !strings.HasPrefix(caseKey(filepath.Base(dir)), "backup-store-") {
		return false
	}
	parent, err1 := os.Stat(filepath.Dir(dir))
	data, err2 := os.Stat(dataDir(activeHome, cfg))
	mark, err3 := os.Lstat(filepath.Join(dir, snapshotMark))
	return err1 == nil && err2 == nil && err3 == nil && os.SameFile(parent, data) && mark.Mode().IsRegular() &&
		sameAsSpelledByTRACE(p)
}

// sameAsSpelledByTRACE says p, in a snapshot folder, is the file at the name TRACE gives it (lower case, as MkdirTemp
// and snapshotFile spell them): where case is told apart, a user's STORE.DB beside store.db is another file and is
// mirrored (Codex review d508727e).
func sameAsSpelledByTRACE(p string) bool {
	dir := filepath.Dir(p)
	canon := filepath.Join(filepath.Dir(dir), caseKey(filepath.Base(dir)), caseKey(filepath.Base(p)))
	if canon == p {
		return true
	}
	a, err1 := os.Stat(p)
	b, err2 := os.Stat(canon)
	return err1 == nil && err2 == nil && os.SameFile(a, b)
}

// storePut sends the snapshot's gz, through the folder it was made in, as name and returns its size.
func storePut(d dest, s *snapshot, name string) (int64, error) {
	f, err := s.openOwn("store.db.gz", true)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), d.put(name, f, info.Size())
}

// vacuumInto writes a consistent copy of the store at dbPath to dst, through a read-only connection.
func vacuumInto(dbPath, dst string) error {
	db, err := openReadOnly(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec("vacuum into ?", dst)
	return err
}

// gzip compresses store.db to store.db.gz, both through the open folder; the gz must be new, so nothing there is ever
// truncated, and it is the run's own, to remove, once made (Codex advise trace-253).
func (s *snapshot) gzip() error {
	in, err := s.openOwn("store.db", true)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := s.create("store.db.gz", os.O_WRONLY)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	_, err = io.Copy(zw, in)
	return cmp.Or(err, zw.Close(), out.Close())
}

// only the names TRACE gives them: a user's own store/trace-manual.db.gz is neither pruned nor restored (publish review
// of v0.3.124, fourth pass)
var storeCopyName = regexp.MustCompile(`^store/trace-(\d{4}-\d{2}-\d{2}-\d{4})\.db\.gz$`)

// isStoreCopy says p is a store copy TRACE named: its shape and a time that exists (codex-review after be53c0984).
func isStoreCopy(p string) bool {
	m := storeCopyName.FindStringSubmatch(p)
	if m == nil {
		return false
	}
	_, err := time.Parse("2006-01-02-1504", m[1])
	return err == nil
}

// copyName names this run's store copy by the minute now, or a minute after the newest of copies (sorted) when that
// is not earlier: a clock set back, or a second run in the same minute, still makes the copy restore and -check take
// as the newest (task 252).
func copyName(now time.Time, copies []string) (string, error) {
	const layout = "2006-01-02-1504"
	at := now.Format(layout)
	if n := len(copies); n > 0 {
		newest := storeCopyName.FindStringSubmatch(copies[n-1])[1]
		if at <= newest {
			t, _ := time.Parse(layout, newest) // isStoreCopy parsed it
			at = t.Add(time.Minute).Format(layout)
		}
	}
	name := "store/trace-" + at + ".db.gz"
	if !isStoreCopy(name) { // past 9999-12-31 23:59: a name restore would not see (Codex review c361400b)
		return "", fmt.Errorf("the newest store copy there, %s, leaves no later name: remove it", copies[len(copies)-1])
	}
	return name, nil
}

// pruneCopies deletes this host's store copies older than the newest keep, by name order, and nothing else; all is the
// listing from before this run's copy, made as name, which is the newest.
func pruneCopies(d dest, all map[string]int64, name string, keep int) error {
	if keep < 1 { // a negative backup_keep is the default, not a crash (publish review of v0.3.124, third pass)
		keep = 7
	}
	old := matching(all, func(p string) bool { return p != name && isStoreCopy(p) })
	return d.remove(old[:max(0, len(old)-keep+1)])
}

// mirrorList is every file to mirror: the raw copies under raw/, each backup_also folder under also/<n>/.
// rawStep runs at each step of mirrorList's look at the raw folder ("opened", "listed", "recheck"): tests change the
// folder there.
var rawStep = func(stage string) {}

func mirrorList(raw string) (map[string]listed, error) {
	// the raw folder opened once, and listed and told by that: renamed away and put back meanwhile, it is still the
	// folder listed, and its files never pass as also/ copies (task 253, publish review of v0.3.126)
	// resolved once: the folder opened and the paths its files are sent by are the same, whatever a link on the way
	// names later (Codex review f3697b3b)
	folder := raw
	if raw != "" {
		folder = resolveFolder(raw)
	}
	root, was, err := openRawFolder(folder)
	if err != nil {
		return nil, fmt.Errorf("the raw folder %s: %w", raw, err)
	}
	if root != nil {
		defer root.Close()
	}
	rawStep("opened")
	list, err := listRawIn(root, folder)
	under := underFolderID(was)
	rawStep("listed")
	for i, folder := range cfg.BackupAlso {
		more, e := listFiles(folder, fmt.Sprintf("also/%d", i))
		err = cmp.Or(err, e)
		for k, v := range more {
			if !under(v.path) { // raw files go only as raw/, with its checks (publish review of v0.3.124, fifth pass)
				list[k] = v
			}
		}
	}
	// under told raw files by the folder as it was: one made, removed or swapped meanwhile would let its files through
	// as also/ copies (review b0b45fa5, task 252)
	rawStep("recheck")
	err = cmp.Or(err, rawChanged(raw, folder, was))
	dropRawFromAlso(list, was)
	return list, err
}

// rawChanged fails when the raw folder, by the name given and by the resolved path its files are sent by, is not the
// folder was listed (nil: none was there): a link redirected to the folder moved away, with another at its old place,
// passes the first look alone (publish review ab1516c6).
func rawChanged(raw, folder string, was os.FileInfo) error {
	is, ierr := os.Stat(cmp.Or(raw, "\x00"))
	res, rerr := os.Stat(cmp.Or(folder, "\x00"))
	if (was != nil) != (ierr == nil) || was != nil && (!os.SameFile(was, is) || rerr != nil || !os.SameFile(was, res)) {
		return fmt.Errorf("the raw folder %s appeared, went or changed while the backup listed it: run it again", raw)
	}
	return nil
}

// dropRawFromAlso takes out of list the also/ copies whose path is in the raw folder was now, at the end of the
// listing: another folder at its name meanwhile passed the look above (publish review a437d5cf).
func dropRawFromAlso(list map[string]listed, was os.FileInfo) {
	under := underFolderID(was)
	maps.DeleteFunc(list, func(rel string, f listed) bool { // a link there to a raw file too (Codex review 8d994912)
		return strings.HasPrefix(rel, "also/") && (under(f.path) || under(throughLink(f.path)))
	})
}

// throughLink is what p names when p itself is a link (a backup_also link is sent as its target), else p.
func throughLink(p string) string {
	if st, err := os.Lstat(p); err == nil && st.Mode()&fs.ModeSymlink != 0 {
		if target, err := filepath.EvalSymlinks(p); err == nil {
			return target
		}
	}
	return p
}

// destInSource fails when this host's folder at a folder destination is the raw folder or a backup_also folder, or lies
// inside one: each run would copy the copies before it (publish review of v0.3.124, seventh pass; advise trace-250-r24).
func destInSource(d dest, raw string) error {
	f, ok := d.(folderDest)
	if !ok {
		return nil
	}
	host := filepath.Join(f.dir, f.sub)
	for _, folder := range append([]string{raw}, cfg.BackupAlso...) {
		if folder != "" && overlap(host, folder) {
			return fmt.Errorf("the backup folder %s and %s, which the backup copies, overlap: pick folders apart", host, folder)
		}
	}
	return nil
}

// overlap says whether folder a is b, or lies inside it, or holds it: by name, resolved through what exists of each,
// as either may not be there yet (codex-review after 0cf2d1259), and by identity where they are. underFolder looks
// from a path's folder up, so a folder itself counts through a name below it.
func overlap(a, b string) bool { return inside(a, b) || inside(b, a) }

// inside says folder a is b or lies inside it, by resolved name or by identity.
func inside(a, b string) bool {
	return within(resolvedPath(a), resolvedPath(b)) || underFolder(b)(filepath.Join(a, "x"))
}

// within says p is dir or below it, by name (filepath.Rel folds case on Windows).
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && filepath.IsLocal(rel)
}

// resolvedPath is p as localDir resolves it, through its longest part that exists, the rest appended: a folder not
// made yet under a link is told by where the link leads (advise trace-250-r25). The missing names are cut off as
// written, never cleaned: <link>/../new must reach <link>/.., which the system resolves through the link, not the
// link's own folder (Codex review ac82462c).
func resolvedPath(p string) string {
	sep := func(r rune) bool { return r < 128 && os.IsPathSeparator(uint8(r)) }
	missing := ""
	for d := p; ; {
		if _, err := os.Lstat(d); err == nil {
			return filepath.Join(localDir(d), missing)
		}
		i := strings.LastIndexFunc(d, sep)
		if i <= len(filepath.VolumeName(d)) { // nothing of it exists, up to the root
			return localDir(p)
		}
		missing = filepath.Join(d[i+1:], missing)
		d = d[:i]
	}
}

// dotDotPastMissing says p has a .. among the names past its longest part that exists, as resolvedPath cuts them.
func dotDotPastMissing(p string) bool {
	sep := func(r rune) bool { return r < 128 && os.IsPathSeparator(uint8(r)) }
	for d := p; d != ""; {
		if _, err := os.Lstat(d); err == nil {
			return false
		}
		i := strings.LastIndexFunc(d, sep)
		if i <= len(filepath.VolumeName(d)) {
			return false
		}
		if d[i+1:] == ".." {
			return true
		}
		d = d[:i]
	}
	return false
}

// underFolder says whether a listed path lies inside folder, told by the folders' identity, not their names: a
// case-sensitive RAW beside raw is not raw (codex-review after 757115848). Each folder is looked at once.
func underFolder(folder string) func(string) bool {
	target, err := os.Stat(cmp.Or(folder, "\x00"))
	if err != nil {
		return func(string) bool { return false }
	}
	return underFolderID(target)
}

// underFolderID is underFolder for the folder whose identity is target (nil: none, so nothing is inside).
func underFolderID(target os.FileInfo) func(string) bool {
	if target == nil {
		return func(string) bool { return false }
	}
	seen := map[string]bool{}
	var inside func(dir string) bool
	inside = func(dir string) bool {
		if v, ok := seen[dir]; ok {
			return v
		}
		st, err := os.Stat(dir)
		v := err == nil && os.SameFile(st, target)
		if parent := filepath.Dir(dir); !v && parent != dir {
			v = inside(parent)
		}
		seen[dir] = v
		return v
	}
	return func(p string) bool { return inside(filepath.Dir(p)) }
}

// listFiles lists the files under folder by their path under prefix, with their size and time now. A missing folder
// lists nothing. Under raw/ only plain files: a link there is not sent, since its target may be a file never meant to
// leave (review 7bf21e67); a backup_also folder is the user's own and stays mirrored as it was.
func listFiles(folder, prefix string) (map[string]listed, error) {
	m := map[string]listed{}
	if folder == "" { // no raw copies (-archive ""): never the filesystem's root (review d2161504)
		return m, nil
	}
	// resolved once: .. after a link means the folder the system reaches, for the walk and every path it lists alike
	// (publish review of v0.3.124, third pass); a folder not there keeps its name, and lists nothing
	folder = resolveFolder(folder)
	// the folder itself may be a link (a junction too), on purpose: a trailing separator walks through it, while links
	// below it are not followed (review f2ebcce7)
	err := filepath.WalkDir(folder+string(filepath.Separator), func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return ignoreMissing(err)
		}
		info, err := listedInfo(p, e, prefix == "raw")
		if err == nil && info != nil {
			r, _ := filepath.Rel(folder, p)
			m[prefix+"/"+filepath.ToSlash(r)] = listed{p, sentStamp{info.Size(), info.ModTime().UnixNano()}}
		}
		return err
	})
	return m, err
}

// openRawFolder opens the raw folder as the system reaches it, and its identity; nil, nil when there is none.
// Only a missing folder is none: one that cannot be opened or looked at fails the backup (Codex review 5530814e).
func openRawFolder(raw string) (*os.Root, os.FileInfo, error) {
	if raw == "" {
		return nil, nil, nil
	}
	root, err := os.OpenRoot(raw) // already resolved by mirrorList
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	st, err := root.Stat(".")
	if err != nil {
		root.Close()
		return nil, nil, err
	}
	return root, st, nil
}

// listRawIn lists the raw folder through root, opened at folder, as listFiles does under raw/: only plain files, a
// link an error. No root lists nothing.
func listRawIn(root *os.Root, folder string) (map[string]listed, error) {
	m := map[string]listed{}
	if root == nil {
		return m, nil
	}
	err := fs.WalkDir(root.FS(), ".", func(rel string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return ignoreMissing(err)
		}
		p := filepath.Join(folder, filepath.FromSlash(rel))
		info, err := listedInfo(p, e, true)
		if err == nil && info != nil {
			m["raw/"+rel] = listed{p, sentStamp{info.Size(), info.ModTime().UnixNano()}}
		}
		return err
	})
	return m, err
}

// listedInfo is what a listed file p is sent as, or nil when it is not sent: under raw only a plain file, and a link
// there is an error; elsewhere a link is sent as its target. Never a FIFO.
func listedInfo(p string, e fs.DirEntry, raw bool) (fs.FileInfo, error) {
	link := e.Type()&fs.ModeSymlink != 0
	if raw && link { // never sent, and named: dropped unnoticed it would leave
		return nil, fmt.Errorf("%s: %w", p, errLink) // the copy without it (advise trace-250-r7)
	}
	if raw && !e.Type().IsRegular() {
		return nil, nil
	}
	info, err := e.Info()
	if link { // a backup_also link is sent as its target: listed so, or it goes every run
		info, err = os.Stat(p) // (review 48f6527c)
	}
	if err != nil || !info.Mode().IsRegular() { // a FIFO, or a link to one, would hold the backup open waiting for
		return nil, err // a writer (publish review of v0.3.124)
	}
	return info, nil
}

// sendOrder is the order files are sent in: a set-aside copy (told by its file name, asideName: a transcript's, a
// prompt log's at its hashed place or an alias, review 028e003700f88083) before the live one that replaced it, so a
// run failing between the two never leaves the destination without the old copy (advise trace-250-r8; codex-review
// after 53e6e0039); then by path.
func sendOrder(list map[string]listed) []string {
	setAside := func(rel string) bool { return asideName.MatchString(path.Base(rel)) }
	return slices.SortedFunc(maps.Keys(list), func(a, b string) int {
		if ra, rb := setAside(a), setAside(b); ra != rb {
			if ra {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
}

// markUnsent marks each listed file not sent yet, or changed since it was, before any is sent, so a run that fails
// halfway, or whose listing fails, leaves -check naming it (publish review of v0.3.124; codex-review after 1ee0c06cd,
// 5da48eec4).
func markUnsent(list map[string]listed, sent map[string]sentStamp) {
	for rel, f := range list {
		if !utf8.ValidString(rel) { // backup.json would keep another name for it (Codex review f3697b3b); refused anyway
			continue
		}
		if was, ok := sent[rel]; !ok || was != f.stamp {
			sent[rel] = sentStamp{Size: -1}
		}
	}
}

// sendChanged sends each listed file whose stamp differs from the one last sent, up to its listed size, recording
// each in sent as it goes (a run that fails halfway does not send those again), and returns the bytes sent.
func sendChanged(d dest, list map[string]listed, sent map[string]sentStamp) (int64, error) {
	var n int64
	markUnsent(list, sent)
	for _, rel := range sendOrder(list) {
		f := list[rel]
		if was, ok := sent[rel]; ok && was == f.stamp { // ok: an empty file of 1970 is no zero stamp (review eebed089)
			if strings.HasPrefix(rel, "raw/") { // opened as it would be sent: a hard link made to it since is refused
				h, err := openSent(rel, f.path) // (advise trace-250-r7)
				if err != nil {
					return n, err
				}
				h.Close()
			}
			continue
		}
		stamp, err := sendFile(d, rel, f.path)
		if err != nil {
			return n, err
		}
		sent[rel] = stamp
		n += stamp.Size
	}
	return n, nil
}

// sendFile opens local once and sends it as rel as that handle has it: its size and time come from the handle, so a
// file replaced since it was listed goes whole, with its own stamp, never cut at the listed size (task 250).
func sendFile(d dest, rel, local string) (sentStamp, error) {
	f, err := openSent(rel, local)
	if err != nil {
		return sentStamp{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return sentStamp{}, err
	}
	stamp := sentStamp{st.Size(), st.ModTime().UnixNano()}
	return stamp, d.put(rel, f, stamp.Size)
}

// checkBackup checks the newest store copy with integrity_check, fetched to the temp folder, and each mirrored
// file's size against backup.json (SPEC V5).
func checkBackup(o opts) error {
	d, err := openDest(cfg.BackupTo)
	if err != nil {
		return err
	}
	all, err := d.files("")
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "trace-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	newest, err := fetchStore(d, all, filepath.Join(tmp, "trace.db"))
	if err == nil {
		err = integrity(filepath.Join(tmp, "trace.db"))
	}
	sent, serr := sentHere(d)
	if serr != nil {
		return serr
	}
	if err = errors.Join(err, mirrorSizes(all, sent), rawNotAFolder(all, cfg.BackupTo), plainAtFolder(d, all, sent)); err != nil {
		return err
	}
	fmt.Printf("%s: integrity ok; %d mirrored files ok\n", newest, len(sent))
	return nil
}

// plainAtFolder, at a folder destination, names each copy restore would take that is not a plain file: every raw copy
// there, recorded or not, since restore takes them all (review c07483d3), and each recorded also/ copy (publish review
// of v0.3.124). Over ssh it checks nothing (task 251).
func plainAtFolder(d dest, all map[string]int64, sent map[string]sentStamp) error {
	f, ok := d.(folderDest)
	if !ok {
		return nil
	}
	return f.plain(matching(all, func(p string) bool {
		_, recorded := sent[p]
		return mirroredRaw(p) || recorded && strings.HasPrefix(p, "also/")
	}))
}

// sentHere is what backup.json records as sent to d, refused when there is no backup.json, it cannot be read, or its
// stamps are another place's.
func sentHere(d dest) (map[string]sentStamp, error) {
	state, err := recordedState() // no records: the mirror would be checked against nothing (task 252)
	if err != nil {
		return nil, fmt.Errorf("backup -check: %w", err)
	}
	// a place recorded counts with no files too: a store-only backup's record names its destination (task 253); stamps
	// that name no place are refused only when there are some, as before
	if to := placeOf(d); (len(state.Files) > 0 || state.FilesTo != "") && state.FilesTo != to {
		// the stamps are another destination's, or name none: checking this one against them says nothing (publish review)
		hint := "run trace backup first"
		if state.FilesTo == "" { // -adopt takes only stamps that name no place (codex-review after d2316e58b)
			hint += ", or trace backup -adopt if they were sent here"
		}
		return nil, fmt.Errorf("backup.json records copies sent to %q, not %s: %s", state.FilesTo, to, hint)
	}
	return state.Files, nil
}

// plain names each of rels that is not a plain file with one link at the folder destination, opened as restore would
// open it (openLeaf): a backup -check that passes is one a restore can read (review eebed089). The ssh side is task 251.
func (d folderDest) plain(rels []string) error {
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var errs []error
	for _, rel := range rels {
		f, err := openLeaf(root, d.at(rel), os.O_RDONLY)
		if err != nil { // gone since the listing too: restore would miss it (review 223d2f0d)
			errs = append(errs, err)
			continue
		}
		f.Close()
	}
	return errors.Join(errs...)
}

// fetchStore gunzips the newest store copy of the listing all into dst and returns its name.
func fetchStore(d dest, all map[string]int64, dst string) (string, error) {
	copies := matching(all, isStoreCopy)
	if len(copies) == 0 {
		return "", errors.New("no store copy there")
	}
	newest := copies[len(copies)-1]
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(d.get(newest, pw)) }()
	defer pr.Close()
	zr, err := gzip.NewReader(pr)
	if err != nil {
		return newest, err
	}
	return newest, writeVia(dst, zr)
}

// writeVia writes r to dst through a temporary file of a new name, so nothing left at a fixed name, a link included,
// is written through (task 227); the rename replaces a link at dst, not its target.
func writeVia(dst string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dst), "trace-*.part") // short: a long name plus a suffix could pass the name limit (Codex review)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // gone after the rename; left only by a failure
	_, err = io.Copy(f, r)
	if err = cmp.Or(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), dst)
}

func integrity(dbPath string) error {
	if st, err := os.Stat(dbPath); err != nil || st.Size() == 0 { // SQLite takes an empty file for an empty database
		return fmt.Errorf("the store copy is empty or unreadable (%v)", err)
	}
	db, err := openReadOnly(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	var ok string
	if err := db.QueryRow("pragma integrity_check").Scan(&ok); err != nil || ok != "ok" {
		return fmt.Errorf("the store copy fails its integrity check: %v %s", err, ok)
	}
	return nil
}

// mirrorSizes names each file backup.json says was sent whose size at the destination differs.
func mirrorSizes(at map[string]int64, sent map[string]sentStamp) error {
	var bad []string
	for rel, s := range sent {
		if size, ok := at[rel]; !ok || size != s.Size {
			bad = append(bad, rel)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return fmt.Errorf("%d mirrored files missing or of another size: %s", len(bad), strings.Join(bad, ", "))
	}
	return nil
}

// restoreFrom rebuilds this home from the host folder from (SPEC R2): the newest store copy and the raw mirror, into a
// home with no store.
func restoreFrom(o opts) error {
	if err := restoreTargets(&o); err != nil {
		return err
	}
	d, err := openFrom(o)
	if err != nil {
		return err
	}
	all, err := d.files("")
	if err != nil {
		return err
	}
	if err := rawNotAFolder(all, o.from); err != nil { // no copies would come, so no store either (review 48f6527c)
		return fmt.Errorf("%w; nothing restored", err)
	}
	raw := matching(all, mirroredRaw)
	// the store, its SQLite files, and this home's own settings: a config.json from the backup would redirect the next
	// backups (Codex review 88df5f46)
	data := dataDir(activeHome, cfg)
	keep := append(storeFiles(o.dbPath), filepath.Join(o.home, "config.json"), backupStatePath(), filepath.Join(data, receiptsDir))
	if err := rawOntoStore(raw, o.archive, keep); err != nil {
		return err
	}
	if err := rawInSnapshotFolders(raw, o.archive, data); err != nil {
		return err
	}
	if err := restoreRaw(d, raw, o.archive); err != nil {
		return err
	}
	if err := restoreStore(d, all, o.dbPath); err != nil { // last: a store there means the restore is done
		return err
	}
	fmt.Printf("restored %s and %d raw copies into %s; folders of backup_also stay at %s/also.\n"+
		"next: trace install -host claude-code -home %q (it asks the name and scope again: config.json is not in the copy), then trace search to check\n",
		o.dbPath, len(raw), o.archive, o.from, o.home)
	return nil
}

// restoreTargets checks the store path restore is to fill and resolves -db, -home and -archive once, as the system
// reaches them, for every check and write after: joined or cleaned first, <link>/.. would be checked as one folder and
// written as another (Codex reviews 5d7e89b5, ac82462c).
func restoreTargets(o *opts) error {
	if err := noStoreYet(o.dbPath); err != nil {
		return err
	}
	for _, p := range []string{o.dbPath, o.archive} {
		if dotDotPastMissing(p) { // resolving would drop it with the missing folder: not where the path says (Codex review 2ea5fc15)
			return fmt.Errorf("%s has a .. after a folder that is not there; nothing done", p)
		}
	}
	o.dbPath, o.home = resolvedPath(o.dbPath), resolvedPath(o.home)
	if o.archive != "" {
		o.archive = resolvedPath(o.archive)
	}
	// the store on, in or around the home's own settings would leave them unreadable (Codex review 8fbf0522)
	settings := []string{filepath.Join(o.home, "config.json"), backupStatePath()}
	if i, j, err := firstClash(storeFiles(o.dbPath), settings); err != nil || i >= 0 {
		return cmp.Or(err, fmt.Errorf("-db %s would be restored as or around %s; nothing done", o.dbPath, settings[max(j, 0)]))
	}
	return noSidecars(o.dbPath)
}

// noStoreYet fails unless db names a store file that is not there: not a folder (a trailing separator, or a last name
// . or .. that resolving would clean away: Codex reviews fab6e7e1, 8fbf0522), not one there, not a dangling link.
func noStoreYet(db string) error {
	if b := filepath.Base(db); db == "" || os.IsPathSeparator(db[len(db)-1]) || b == "." || b == ".." {
		return fmt.Errorf("-db %q names no store file; nothing done", db)
	}
	if _, err := os.Lstat(db); err == nil {
		return fmt.Errorf("%s exists; restore -from fills a home with no store; nothing done", db)
	} else if !errors.Is(err, fs.ErrNotExist) { // a dangling link, a folder it cannot read: not a home with no store
		return fmt.Errorf("%s: %w; nothing done", db, err)
	}
	return nil
}

// rawOntoStore fails, before anything is written, when a raw copy would land on one of the files keep (-archive at the
// home): a WAL there would be applied to the restored store (Codex review c53026b7). By resolved name, apart from case
// too, as a folder that folds case takes TRACE.DB for trace.db (Codex review 88df5f46); restoreStore looks again for
// the store's files before the store lands. A kept file that is a link leading nowhere cannot be told by where it
// leads, so it is refused (Codex review 386d5310).
func rawOntoStore(raw []string, archive string, keep []string) error {
	dsts := make([]string, len(raw))
	for i, rel := range raw {
		dsts[i] = filepath.Join(archive, filepath.FromSlash(strings.TrimPrefix(rel, "raw/")))
	}
	i, j, err := firstClash(dsts, keep)
	if err == nil && i >= 0 {
		err = fmt.Errorf("%s would be restored as or around %s: restore the raw copies elsewhere (-archive); nothing done", raw[i], keep[j])
	}
	return err
}

// rawInSnapshotFolders fails, before anything is written, when a raw copy would land as one of a snapshot's own names
// (snapshotFile) right in a backup-store-* folder of the data folder: a crafted backup could plant a mark there beside
// a user's file (task 253). A user's other file there, or one named backup-store-*, restores as it was backed up (Codex
// review 5530814e). Told by resolved name, case folded, and by the identity of the data folder, as firstClash tells
// paths.
func rawInSnapshotFolders(raw []string, archive, data string) error {
	ids := entryIDs{}
	dataKey, dataID := caseKey(resolvedPath(data)), ids.stat(resolvedPath(data))
	folders := snapshotFolderIDs(resolvedPath(data))
	for _, rel := range raw {
		dst := resolvedPath(filepath.Join(archive, filepath.FromSlash(strings.TrimPrefix(rel, "raw/"))))
		rest, byName := strings.CutPrefix(caseKey(dst), dataKey+string(filepath.Separator))
		if byName && snapshotEntry(rest) || dataID != nil && snapshotByID(ids.of(dst), dataID, folders) {
			return fmt.Errorf("%s would be restored as a snapshot's own file in a backup-store-* folder of the data folder %s: restore the raw copies elsewhere (-archive); nothing done", rel, data)
		}
	}
	return nil
}

// snapshotEntry says rest, a case-folded path below the data folder, is <backup-store-*>/<a snapshot's own name>.
func snapshotEntry(rest string) bool {
	folder, name, ok := strings.Cut(rest, string(filepath.Separator))
	return ok && strings.HasPrefix(folder, "backup-store-") && !strings.ContainsRune(name, filepath.Separator) && snapshotFile(name)
}

// snapshotByID says one of a path's entryIDs is <backup-store-*>/<a snapshot's own name> in the folder data, or a
// snapshot's own name in one of folders, the backup-store-* folders there, by identity.
// Only the path's own entry: a folder named store.db above it is not a snapshot's file (advise trace-253).
func snapshotByID(entries []entryID, data os.FileInfo, folders []os.FileInfo) bool {
	if len(entries) == 0 || entries[0].dir == nil {
		return false
	}
	e := entries[0]
	inFolder := !strings.ContainsRune(e.name, filepath.Separator) && snapshotFile(e.name) &&
		slices.ContainsFunc(folders, func(f os.FileInfo) bool { return os.SameFile(e.dir, f) })
	return inFolder || os.SameFile(e.dir, data) && snapshotEntry(e.name)
}

// snapshotFolderIDs are the backup-store-* folders right in data, by identity.
func snapshotFolderIDs(data string) []os.FileInfo {
	found, _ := os.ReadDir(data)
	var out []os.FileInfo
	for _, f := range found {
		if strings.HasPrefix(caseKey(f.Name()), "backup-store-") {
			// a folder itself, never a link: cleanup takes none, so the folder a link names is not a snapshot's
			// (publish review ac0eb7d0)
			if st, err := os.Lstat(filepath.Join(data, f.Name())); err == nil && st.IsDir() {
				out = append(out, st)
			}
		}
	}
	return out
}

// firstClash is the first of dsts that is, lies inside or holds one of keep, as indexes (-1 for none), told by
// resolved name apart from case and by the identity of the folders on the way. A kept file that is a link leading
// nowhere is an error.
func firstClash(dsts, keep []string) (int, int, error) {
	ids := entryIDs{}
	keys, kept, err := keptIDs(ids, keep)
	if err != nil {
		return -1, -1, err
	}
	for i, d := range dsts {
		dst := resolvedPath(d)
		got := ids.of(dst)
		for j, k := range keys {
			byName := nested(caseKey(dst), caseKey(k)) || nested(caseKey(k), caseKey(dst))
			if byName || sameOrBelow(got, kept[j]) || sameOrBelow(kept[j], got) {
				return i, j, nil
			}
		}
	}
	return -1, -1, nil
}

// keptIDs are keep resolved and their entryIDs; a kept file that is a link leading nowhere is an error.
func keptIDs(ids entryIDs, keep []string) ([]string, [][]entryID, error) {
	keys, kept := make([]string, len(keep)), make([][]entryID, len(keep))
	for j, p := range keep {
		if st, err := os.Lstat(p); err == nil && st.Mode()&fs.ModeSymlink != 0 {
			if _, err := os.Stat(p); err != nil {
				return nil, nil, fmt.Errorf("%s is a link leading nowhere (%v): remove it first; nothing done", p, err)
			}
		}
		keys[j] = resolvedPath(p)
		kept[j] = ids.of(keys[j])
	}
	return keys, kept, nil
}

// entryID is a path told by identity: the nearest folder above it that exists, by identity, and the rest of the way
// from there, case folded. Two paths that reach one place by different names (a bind mount of the home as -archive)
// give one entryID, the place there yet or not (Codex reviews 146b2ca9, 06ea799a).
type entryID struct {
	dir  os.FileInfo
	name string
}

// entryIDs looks each folder up once.
type entryIDs map[string]os.FileInfo

func (c entryIDs) stat(dir string) os.FileInfo {
	st, ok := c[dir]
	if !ok {
		st, _ = os.Stat(dir)
		c[dir] = st
	}
	return st
}

// of is the entryID of p and of each folder above it, p's first; one with no folder above it that exists has a nil dir.
func (c entryIDs) of(p string) []entryID {
	var up []string // p, then each folder above it
	for ; filepath.Dir(p) != p; p = filepath.Dir(p) {
		up = append(up, p)
	}
	out := make([]entryID, len(up))
	for i, q := range up {
		for a := filepath.Dir(q); ; a = filepath.Dir(a) {
			if st := c.stat(a); st != nil {
				rest, _ := filepath.Rel(a, q)
				out[i] = entryID{st, caseKey(rest)}
				break
			}
			if filepath.Dir(a) == a {
				break
			}
		}
	}
	return out
}

// sameOrBelow says the path whose entryIDs are a is the one whose entryIDs are b, or lies below it: b's own entry is
// among a's. A path whose folder is not there has no own entry to compare, and none is told by a missing folder.
func sameOrBelow(a, b []entryID) bool {
	if len(b) == 0 || b[0].dir == nil {
		return false
	}
	return slices.ContainsFunc(a, func(e entryID) bool {
		return e.dir != nil && e.name == b[0].name && os.SameFile(e.dir, b[0].dir)
	})
}

// nested says path a is b or lies below it, by name: raw/config.json/child would make config.json a folder (Codex
// review 531cd471), raw/<home> a file where the home's folder goes (Codex review 386d5310).
func nested(a, b string) bool { return a == b || strings.HasPrefix(a, b+string(filepath.Separator)) }

// storeFiles are the store and the SQLite files beside it.
func storeFiles(dbPath string) []string {
	return []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal"}
}

// noSidecars fails when a SQLite file of an earlier store is left beside dbPath: its pages would be applied to the
// restored store when it opens (Codex review c361400b).
func noSidecars(dbPath string) error {
	for _, p := range storeFiles(dbPath)[1:] {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s is there, from an earlier store: move it away first; nothing done", p)
		}
	}
	return nil
}

// openFrom opens the host folder -from names, writing nothing, refused when it names none or the restore would write
// into it.
func openFrom(o opts) (dest, error) {
	if _, p, _ := strings.Cut(o.from, ":"); remoteDest(o.from) && strings.Trim(path.Clean(homeRelative(p)), "/.") == "" {
		// host:, host:/, host:~, host:. and the like name no host folder: the remote home or root is not a backup
		// (advise trace-250-close2, review 10ac9d08)
		return nil, fmt.Errorf("restore -from %s names no host folder; give <dest>/<host>", o.from)
	}
	dir, sub := splitFrom(o.from)
	if sub == "." || sub == ".." { // <host>/. would make a linked host folder the root itself (codex-review after 34908b6d0)
		return nil, fmt.Errorf("restore -from %s names no host folder; give <dest>/<host>", o.from)
	}
	d, err := openDestAt(dir, sub) // writes nothing
	if err != nil {
		return nil, err
	}
	return d, restoreOutside(d, o)
}

// restoreOutside fails, before anything is written, when a folder backup's host folder and -archive overlap, or the
// store's folder lies inside the host folder: the restore would write into the backup it reads (task 252). A store
// folder that holds the host folder writes only its own file there, so it is allowed.
func restoreOutside(d dest, o opts) error {
	f, ok := d.(folderDest)
	if !ok {
		return nil
	}
	host := filepath.Join(f.dir, f.sub) // f.dir is resolved; resolvedPath resolves f.sub
	if o.archive != "" && overlap(host, o.archive) {
		return fmt.Errorf("the backup folder %s and the raw folder %s overlap: restore elsewhere; nothing done", host, o.archive)
	}
	if db := filepath.Dir(o.dbPath); inside(db, host) {
		return fmt.Errorf("the backup folder %s and the store's folder %s overlap: restore elsewhere; nothing done", host, db)
	}
	return nil
}

// restoreRaw fetches the backup's raw copies (raw/<path>) into archive, every one written through one root opened at
// it, so none lands outside (tasks 227, 237); it stops at the first that fails.
func restoreRaw(d dest, raw []string, archive string) error {
	if len(raw) == 0 {
		return nil // a store-only backup, -archive "" included, opens no raw folder (review d2161504)
	}
	root, err := openRaw(archive)
	if err != nil {
		return err
	}
	defer root.Close()
	var written []wroteFile // every copy this run wrote, as the raw folder holds it
	for _, rel := range raw {
		dst := filepath.Join(archive, filepath.FromSlash(strings.TrimPrefix(rel, "raw/")))
		if err := linkBelow(archive, dst); err != nil { // also refuses a name that climbs out; names a link already there
			return err
		}
		in, _ := rawRel(archive, dst) // below archive: linkBelow checked it
		if err := wroteAlready(root, archive, rel, in, written); err != nil {
			return err
		}
		if err := fetchFile(d, rel, root, in); err != nil {
			return err
		}
		st, err := root.Lstat(in)
		if err != nil {
			return err
		}
		written = append(written, wroteFile{rel, st})
	}
	return nil
}

// wroteFile is a copy restore wrote: its name in the backup and the file the raw folder holds for it.
type wroteFile struct {
	rel string
	st  os.FileInfo
}

// wroteAlready fails, naming both, when the file the raw folder holds at in is one this run wrote under another name:
// the folder takes the two names as one (apart only in case, or in Unicode normalization, or any other equivalence it
// applies) and would keep only one. Where it tells them apart, both are restored (advise trace-250-r25, r26). The store
// comes after the copies, so a restore stopped here is not done.
func wroteAlready(root *os.Root, archive, rel, in string, written []wroteFile) error {
	st, err := root.Lstat(in)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, w := range written {
		if os.SameFile(st, w.st) {
			return fmt.Errorf("%s and %s are one file in %s, which keeps only one: restore into a folder that tells them apart", w.rel, rel, archive)
		}
	}
	return nil
}

// caseKey is the key two names apart only in case share: Σ, σ and ς alike, as ToLower alone does not tell.
func caseKey(s string) string { return strings.ToLower(strings.ToUpper(s)) }

// splitFrom splits -from into the destination and its host folder, at its last separator.
func splitFrom(from string) (string, string) {
	// a trailing separator does not make the host folder the root: a host that is a link is then refused as one, with
	// or without it (advise trace-250-close); a local path keeps its file system root (/host/, C:\host\: review
	// 61602bec)
	if !remoteDest(from) {
		return splitLocal(from)
	}
	if trimmed := strings.TrimRight(from, `/`); trimmed != "" {
		from = trimmed
	}
	i := strings.LastIndexAny(from, `/\`)
	if i < 0 {
		return from, ""
	}
	if strings.HasSuffix(from[:i], ":") { // host:/<host>: the remote root stays, not the remote home (review 8ea862b8)
		return from[:i+1], from[i+1:]
	}
	return from[:i], from[i+1:]
}

// splitLocal is splitFrom for a local folder. It cuts at the last separator without cleaning: .. after a link means
// what the system means once openDestAt resolves the folder (codex-review after a06f31f61); ./server:copies keeps its
// ./ and stays a folder (review 146eb81f).
func splitLocal(from string) (string, string) {
	sep := func(r rune) bool { return r < 128 && os.IsPathSeparator(uint8(r)) }
	t := strings.TrimRightFunc(from, sep)
	if t == "" || t == filepath.VolumeName(from) {
		t = from
	}
	i := strings.LastIndexFunc(t, sep)
	switch {
	case i < 0:
		return ".", t
	case i == len(filepath.VolumeName(t)): // the file system root, / or C:\
		return t[:i+1], t[i+1:]
	}
	return t[:i], t[i+1:]
}

// fetchFile copies rel from the backup d to dst under the raw folder root, whole or not at all.
func fetchFile(d dest, rel string, root *os.Root, dst string) error {
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(d.get(rel, pw)) }()
	defer pr.Close()
	return writeNewIn(root, dst, rel, pr)
}

// restoreStore gunzips the newest store copy beside dbPath, checks it is an intact database, and only then links it to
// dbPath, which a store made there meanwhile keeps (task 252): a broken copy never becomes the store.
func restoreStore(d dest, all map[string]int64, dbPath string) error {
	tmp := filepath.Join(filepath.Dir(dbPath), ".trace-"+randomName()+".restore")
	defer func() {
		for _, p := range []string{tmp, tmp + "-wal", tmp + "-shm", tmp + "-journal"} {
			os.Remove(p)
		}
	}()
	newest, err := fetchStore(d, all, tmp)
	if err != nil {
		return err
	}
	if err := integrity(tmp); err != nil {
		return fmt.Errorf("%s: %w; nothing restored as the store", newest, err)
	}
	if err := noSidecars(dbPath); err != nil { // again, right before it lands: one made during the restore (Codex review c53026b7)
		return err
	}
	if err := os.Link(tmp, dbPath); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s appeared during the restore and is not replaced", dbPath)
	} else if err != nil {
		return err
	}
	return os.Remove(tmp) // checked: left, the store would have a second name
}

// spawnBackup starts a detached trace backup with the hook's own flags. A variable so tests do not start the test
// binary.
var spawnBackup = startBackup

func startBackup(flags []string) error {
	exe, _ := os.Executable() // "" when unknown, which Start refuses
	return startDetached(exec.Command(exe, append([]string{"backup"}, flags...)...))
}

// backupAtHook starts the day's backup at SessionStart and Stop (SPEC V3). One that does not start shows as late in
// the start block (V4), which a hook's stderr would not.
var hookBackup = backupAtHook // none for another store with no -archive (runHook, SPEC I8b)

func backupAtHook(in hookInput, dbPath string, flags []string) {
	if in.Event == "SessionStart" || in.Event == "Stop" {
		wakeBackup(dbPath, flags, time.Now())
	}
}

// lockTime is when the backup lock was last touched. A missing lock is made dated 1970, so it reads as long cooled
// down and any touch after is seen: made dated now, the lock would seem touched by another hook (task 252).
func lockTime(lockPath string) (time.Time, error) {
	if f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
		f.Close()
		// until then it reads as touched now: a hook looking then waits; left so, it would skip the first backup for two
		// hours unsaid (Codex review 2ea5fc15)
		if err := os.Chtimes(lockPath, time.Unix(0, 0), time.Unix(0, 0)); err != nil {
			return time.Time{}, err
		}
	}
	st, err := os.Stat(lockPath)
	if err != nil {
		return time.Time{}, err
	}
	return st.ModTime(), nil
}

// beforeWakeLock runs between wakeBackup's first look at the cooldown and its lock: tests run a second hook there.
var beforeWakeLock = func() {}

// wakeBackup starts one backup when a destination is set, the last success is older than 24 hours, and the lock next
// to the store is free and older than 2 hours; it touches the lock, so the next hooks wait 2 hours.
func wakeBackup(dbPath string, flags []string, now time.Time) error {
	if !backupOn() || !olderThan(readBackupState().LastSuccess, now, 24*time.Hour) {
		return nil
	}
	lockPath := dbPath + ".backup.lock"
	seen, err := lockTime(lockPath)
	if err != nil || now.Sub(seen) < 2*time.Hour {
		return err
	}
	beforeWakeLock()
	lock, err := tryLock(lockPath)
	if err != nil || lock == nil {
		return err
	}
	// again under the lock: a backup may have just finished (codex-review after a44113515), or a hook that found the
	// cooldown over at the same time may have just started one, touching the lock since this one looked (task 252)
	if !stillDue(lockPath, seen, now) {
		lock.Close()
		return nil
	}
	before, berr := readStateFile() // as this hook found it, under the lock
	// before letting go: a hook right after sees the cooldown (codex-review after ec7aefdf8); untouched, two hooks could
	// both find it due, so none starts (Codex review 88df5f46)
	terr := os.Chtimes(lockPath, now, now)
	lock.Close()
	if terr != nil {
		return terr
	}
	if err := spawnBackup(flags); err != nil { // recorded, so the start block says so (V4)
		return recordNoStart(lockPath, before, berr, now, err)
	}
	return nil
}

// stillDue says, under the lock, that no hook touched it since it read seen and no backup succeeded in the last day.
func stillDue(lockPath string, seen, now time.Time) bool {
	st, err := os.Stat(lockPath)
	return err == nil && st.ModTime().Equal(seen) && olderThan(readBackupState().LastSuccess, now, 24*time.Hour)
}

// recordNoStart records in backup.json that the backup did not start, unless backup.json changed since it was read as
// before, or could not be read then (berr): a backup that ran meanwhile owns it.
func recordNoStart(lockPath string, before []byte, berr error, now time.Time, why error) error {
	// only with the lock again: a backup that took it in between owns backup.json (review 33cdb189)
	relock, lerr := tryLock(lockPath)
	if lerr != nil || relock == nil {
		return lerr
	}
	defer relock.Close()
	// a backup that ran meanwhile changed it: its record stands (publish review of v0.3.124, fourth pass); the whole
	// file compared as found, not a time, so neither a clock set back nor a run of the same second fools it
	// (codex-review after be53c0984, 2f5052095)
	found, ferr := readStateFile()
	if ferr != nil || berr != nil {
		return errors.Join(berr, ferr) // unreadable, not told apart from changed (codex-review after f7c5315b7)
	}
	if !bytes.Equal(found, before) {
		return nil
	}
	st, warn, serr := stateForWrite()
	if serr != nil {
		return serr
	}
	st.LastAttempt = now.UTC().Format(time.RFC3339)
	st.LastError = errors.Join(warn, fmt.Errorf("the backup did not start: %w", why)).Error()
	return writeBackupState(st)
}

// readStateFile is backup.json's bytes, nil when there is none; any other failure to read it is an error.
func readStateFile() ([]byte, error) {
	b, err := os.ReadFile(backupStatePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// olderThan says whether the RFC 3339 time ts is more than d before now; an empty or unreadable one is.
func olderThan(ts string, now time.Time, d time.Duration) bool {
	t, err := time.Parse(time.RFC3339, ts)
	return err != nil || now.Sub(t) > d
}

// backupWarning is the start block's line when the copy fails or is late (SPEC V4): nothing before the first run.
func backupWarning(now time.Time) string {
	if !backupOn() {
		return ""
	}
	st, err := loadBackupState()
	if err != nil { // the next copy sets it aside; only if it cannot does the copy stop (advise trace-250-r3, review eace2114)
		return clip("trace: backup.json cannot be read: the next daily copy keeps it as backup.json.unreadable and sends everything again, or, if it cannot, stops until it is fixed or removed: "+
			strings.Join(strings.Fields(err.Error()), " "), 196) + "\n"
	}
	if st.LastAttempt == "" || (st.LastError == "" && !olderThan(st.LastSuccess, now, 48*time.Hour)) {
		return ""
	}
	line := fmt.Sprintf("trace: the daily copy of this memory to %s last succeeded %s; run `trace backup` to see why",
		cfg.BackupTo, cmp.Or(st.LastSuccess, "never"))
	if st.LastError != "" {
		line += ": " + strings.Join(strings.Fields(st.LastError), " ")
	}
	return clip(line, 196) + "\n"
}

// backupStatus is trace stats' line (SPEC V4).
func backupStatus() string {
	if !backupOn() {
		return ""
	}
	st := readBackupState()
	return fmt.Sprintf("-- daily copy to %s\nlast success %s, last attempt %s %s\n", cfg.BackupTo,
		cmp.Or(st.LastSuccess, "never"), cmp.Or(st.LastAttempt, "never"), st.LastError)
}

// backupStays is what uninstall says about the copies (SPEC V6).
func backupStays() string {
	if !backupOn() {
		return ""
	}
	return fmt.Sprintf("the daily copies at %s stay where they are; delete them there if you no longer want them\n", cfg.BackupTo)
}

const backupHint = "daily copy not set (no terminal to ask): install again with -backup-to <folder or host:path>, or -backup-to none\n"

// backupAnswer is the backup_to this install saves, and whether it saves one: -backup-to, else the person's answer
// when none is saved; a destination is tested first (SPEC V6).
func (o opts) backupAnswer(saved config) (string, bool, error) {
	to, save := strings.TrimSpace(o.backupTo), true
	switch {
	case o.given["backup-to"]:
	case saved.BackupTo != "":
		return "", false, nil
	case !person():
		fmt.Print(backupHint)
		return "", false, nil
	default:
		to, save = askBackup()
	}
	if !save || to == "none" {
		return to, save, nil
	}
	to, err := checkedDest(to)
	if err != nil {
		return "", false, fmt.Errorf("the daily copy cannot go to %q: %w; nothing done", to, err)
	}
	fmt.Printf("the daily copy goes to %s: it holds your whole memory, so it must be a disk or machine only you control\n", to)
	return to, true, nil
}

// askBackup asks the person whether and where; a blank answer saves nothing, so the next install asks again.
func askBackup() (string, bool) {
	a := strings.TrimSpace(ask("Copy this memory every day to another disk or machine? The copy holds your whole memory, so only to a place you control. (yes/no) "))
	switch {
	case a == "":
		return "", false
	case !saidYes(a):
		return "none", true
	}
	return strings.TrimSpace(ask("Where: a folder, or host:path for ssh? ")), true
}

// addBackupAnswer puts backupAnswer's answer in set, when there is one to save.
func (o opts) addBackupAnswer(saved config, set map[string]any) error {
	to, save, err := o.backupAnswer(saved)
	if save {
		set["backup_to"] = to
	}
	return err
}

// checkedDest is to as saved, after a test write there: a folder as the one tested, absolute and resolved, since the
// hooks' backups run from other folders and .. after a link must keep naming it (codex-review after 9240bebd9).
func checkedDest(to string) (string, error) {
	d, err := openDest(to)
	if err != nil {
		return to, err
	}
	if f, folder := d.(folderDest); folder {
		to = f.dir
	}
	return to, probeDest(d)
}

// probeDest writes a small file to the destination through the staging folder and a rename, then deletes it.
func probeDest(d dest) error {
	probe := stagingDir + "/" + randomName() + ".tmp" // a name of its own: a file "probe" there is not touched (review 2d03f0d4)
	if err := d.put(probe, strings.NewReader("trace\n"), 6); err != nil {
		return err
	}
	return d.remove([]string{probe})
}

// saveBackupTo writes the answer into config.json, for a Codex install, after the integration is written.
func saveBackupTo(home, to string, save bool) error {
	if !save {
		return nil
	}
	p, err := planConfig(home, map[string]any{"backup_to": to})
	if err != nil {
		return err
	}
	return writeConfig(p, io.Discard)
}
