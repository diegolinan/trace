package main

// The daily copy of the memory somewhere else (SPEC V): the store, the raw copies and backup_also, to a folder or
// over ssh, started by the start and stop hooks once a day, checked and restored by hand.

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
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
	"slices"
	"strconv"
	"strings"
	"time"
)

// backupState is <data>/backup.json (SPEC V3).
type backupState struct {
	LastAttempt string               `json:"last_attempt"`
	LastSuccess string               `json:"last_success"`
	LastError   string               `json:"last_error,omitempty"`
	StoreBytes  int64                `json:"store_bytes"`
	SentBytes   int64                `json:"sent_bytes"` // mirror bytes the last run sent
	Seconds     float64              `json:"seconds"`
	Files       map[string]sentStamp `json:"files"` // each mirrored file as last sent, by its path in the host folder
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
	put(rel, local string, size int64) error    // the first size bytes of local, through rel.part
	files(rel string) (map[string]int64, error) // every file under rel, with its size
	remove(rels []string) error
	get(rel string, w io.Writer) error
}

func backupOn() bool { return cfg.BackupTo != "" && cfg.BackupTo != "none" }

func backupStatePath() string { return filepath.Join(dataDir(activeHome, cfg), "backup.json") }

// readBackupState is backup.json, empty when there is none or it cannot be read.
func readBackupState() backupState {
	s := backupState{Files: map[string]sentStamp{}}
	if b, err := os.ReadFile(backupStatePath()); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

func writeBackupState(s backupState) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	return os.WriteFile(backupStatePath(), b, 0o644)
}

var notHostChar = regexp.MustCompile(`[^A-Za-z0-9_-]`)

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
	host, p, remote := strings.Cut(to, ":")
	if remote && host != "" && filepath.VolumeName(to) == "" && !filepath.IsAbs(to) && !strings.ContainsAny(host, `/\`) {
		return sshDest{host, path.Join(homeRelative(p), sub)}, nil
	}
	if st, err := os.Stat(to); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("the backup folder %s is not there", to)
	}
	return folderDest(filepath.Join(to, sub)), nil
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
	if !strings.HasPrefix(rel, "raw/") {
		return os.Open(local)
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

// folderDest is a host folder on a disk this machine sees.
type folderDest string

func (d folderDest) put(rel, local string, size int64) error {
	dst := filepath.Join(string(d), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := openSent(rel, local)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst + ".part")
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(in, size))
	if err = cmp.Or(err, out.Close()); err == nil && n != size {
		err = fmt.Errorf("%s: %d bytes of %d", local, n, size)
	}
	if err != nil {
		return err
	}
	return os.Rename(dst+".part", dst)
}

func (d folderDest) files(rel string) (map[string]int64, error) {
	m := map[string]int64{}
	err := filepath.WalkDir(filepath.Join(string(d), filepath.FromSlash(rel)), func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return ignoreMissing(err)
		}
		info, err := e.Info()
		if err == nil {
			r, _ := filepath.Rel(string(d), p)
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
	var errs []error
	for _, r := range rels {
		errs = append(errs, os.Remove(filepath.Join(string(d), filepath.FromSlash(r))))
	}
	return errors.Join(errs...)
}

func (d folderDest) get(rel string, w io.Writer) error {
	f, err := os.Open(filepath.Join(string(d), filepath.FromSlash(rel)))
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
		return fmt.Errorf("ssh %s: %v: %s", d.host, err, strings.Join(strings.Fields(errOut.String()), " "))
	}
	return nil
}

func (d sshDest) at(rel string) string { return path.Join(d.base, rel) }

// put sends the file on stdin into rel.part and renames it only when it holds exactly size bytes.
// shortcut: one connection per file, slow on a first run over many raw files; batch them if that bites.
func (d sshDest) put(rel, local string, size int64) error {
	f, err := openSent(rel, local)
	if err != nil {
		return err
	}
	defer f.Close()
	p, part := d.at(rel), shq(d.at(rel)+".part")
	return d.run(fmt.Sprintf("mkdir -p %s && cat > %s && [ $(($(wc -c < %s))) -eq %d ] && mv %s %s",
		shq(path.Dir(p)), part, part, size, part, shq(p)), io.LimitReader(f, size), io.Discard)
}

func (d sshDest) files(rel string) (map[string]int64, error) {
	var out bytes.Buffer
	p := shq(d.at(rel))
	if err := d.run(fmt.Sprintf("if [ -d %s ]; then find %s -type f -exec wc -c {} +; fi", p, p), nil, &out); err != nil {
		return nil, err
	}
	return wcFiles(out.String(), d.base), nil
}

// wcFiles reads wc -c's lines ("<size> <path>") of the files under base, by their path inside it; its total line and
// anything outside base are left out.
func wcFiles(out, base string) map[string]int64 {
	m := map[string]int64{}
	for _, line := range strings.Split(out, "\n") {
		n, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		rel, inside := strings.CutPrefix(strings.TrimLeft(name, " "), base+"/")
		if size, err := strconv.ParseInt(n, 10, 64); err == nil && inside {
			m[rel] = size
		}
	}
	return m
}

func (d sshDest) remove(rels []string) error {
	if len(rels) == 0 {
		return nil
	}
	quoted := make([]string, len(rels))
	for i, r := range rels {
		quoted[i] = shq(d.at(r))
	}
	return d.run("rm -f "+strings.Join(quoted, " "), nil, io.Discard)
}

func (d sshDest) get(rel string, w io.Writer) error {
	return d.run("cat "+shq(d.at(rel)), nil, w)
}

// cmdBackup makes a copy now, one at a time (the lock next to the store), or with -check checks the newest.
func cmdBackup(o opts) error {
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
	st, err := runBackup(o, time.Now().UTC())
	if err == nil {
		fmt.Printf("copied to %s/%s: the store (%d bytes gzipped), %d bytes of new or changed files, in %.0f s\n",
			cfg.BackupTo, backupHost(), st.StoreBytes, st.SentBytes, st.Seconds)
	}
	return err
}

// runBackup makes one copy and records it in backup.json, success or not (SPEC V1, V3).
func runBackup(o opts, now time.Time) (backupState, error) {
	st := readBackupState()
	st.LastAttempt = now.Format(time.RFC3339)
	err := copyAll(o, &st, now)
	st.Seconds = time.Since(now).Seconds()
	st.LastError = ""
	if err != nil {
		st.LastError = err.Error()
	} else {
		st.LastSuccess = st.LastAttempt
	}
	return st, errors.Join(err, writeBackupState(st))
}

// copyAll sends what a copy holds, in order: leftover .part files out, the store, the old store copies out, then the
// mirrors. st.Files changes only when every file was sent.
func copyAll(o opts, st *backupState, now time.Time) error {
	d, err := openDest(cfg.BackupTo)
	if err != nil {
		return err
	}
	all, err := d.files("")
	if err != nil {
		return err
	}
	if err := d.remove(matching(all, func(p string) bool { return strings.HasSuffix(p, ".part") })); err != nil {
		return err
	}
	name := "store/trace-" + now.Format("2006-01-02-1504") + ".db.gz"
	if st.StoreBytes, err = storeCopy(d, o.dbPath, name); err != nil {
		return err
	}
	if err := pruneCopies(d, all, name, cmp.Or(cfg.BackupKeep, 7)); err != nil {
		return err
	}
	list, err := mirrorList(o.archive)
	if err == nil {
		st.SentBytes, err = sendChanged(d, list, st.Files)
	}
	if err == nil {
		st.Files = stamps(list) // files gone from the source drop out
	}
	return err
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
func storeCopy(d dest, dbPath, name string) (int64, error) {
	tmp := filepath.Join(dataDir(activeHome, cfg), "backup-store.db")
	defer os.Remove(tmp)
	defer os.Remove(tmp + ".gz")
	os.Remove(tmp) // VACUUM INTO refuses a file that exists
	err := vacuumInto(dbPath, tmp)
	if err == nil {
		err = gzipFile(tmp, tmp+".gz")
	}
	info, statErr := os.Stat(tmp + ".gz")
	if err = cmp.Or(err, statErr); err != nil {
		return 0, err
	}
	return info.Size(), d.put(name, tmp+".gz", info.Size())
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

func gzipFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	_, err = io.Copy(zw, in)
	return cmp.Or(err, zw.Close(), out.Close())
}

var storeCopyName = regexp.MustCompile(`^store/trace-[^/]*\.db\.gz$`)

// pruneCopies deletes this host's store copies older than the newest keep, by name order, and nothing else; all is the
// listing from before this run's copy, made as name, which is the newest.
func pruneCopies(d dest, all map[string]int64, name string, keep int) error {
	old := matching(all, func(p string) bool { return p != name && storeCopyName.MatchString(p) })
	return d.remove(old[:max(0, len(old)-keep+1)])
}

// mirrorList is every file to mirror: the raw copies under raw/, each backup_also folder under also/<n>/.
func mirrorList(raw string) (map[string]listed, error) {
	list, err := listFiles(raw, "raw")
	for i, folder := range cfg.BackupAlso {
		more, e := listFiles(folder, fmt.Sprintf("also/%d", i))
		err = cmp.Or(err, e)
		for k, v := range more {
			list[k] = v
		}
	}
	return list, err
}

// listFiles lists the files under folder by their path under prefix, with their size and time now. A missing folder
// lists nothing. Under raw/ only plain files: a link there is not sent, since its target may be a file never meant to
// leave (review 7bf21e67); a backup_also folder is the user's own and stays mirrored as it was.
func listFiles(folder, prefix string) (map[string]listed, error) {
	m := map[string]listed{}
	if folder == "" { // no raw copies (-archive ""): never the filesystem's root (review d2161504)
		return m, nil
	}
	// the folder itself may be a link (a junction too), on purpose: a trailing separator walks through it, while links
	// below it are not followed (review f2ebcce7)
	err := filepath.WalkDir(folder+string(filepath.Separator), func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return ignoreMissing(err)
		}
		if prefix == "raw" && !e.Type().IsRegular() {
			return nil
		}
		info, err := e.Info()
		if err == nil {
			r, _ := filepath.Rel(folder, p)
			m[prefix+"/"+filepath.ToSlash(r)] = listed{p, sentStamp{info.Size(), info.ModTime().UnixNano()}}
		}
		return err
	})
	return m, err
}

// sendChanged sends each listed file whose stamp differs from the one last sent, up to its listed size, recording
// each in sent as it goes (a run that fails halfway does not send those again), and returns the bytes sent.
func sendChanged(d dest, list map[string]listed, sent map[string]sentStamp) (int64, error) {
	var n int64
	for _, rel := range slices.Sorted(maps.Keys(list)) {
		f := list[rel]
		if sent[rel] == f.stamp {
			continue
		}
		if err := d.put(rel, f.path, f.stamp.Size); err != nil {
			return n, err
		}
		sent[rel] = f.stamp
		n += f.stamp.Size
	}
	return n, nil
}

func stamps(list map[string]listed) map[string]sentStamp {
	m := make(map[string]sentStamp, len(list))
	for k, v := range list {
		m[k] = v.stamp
	}
	return m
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
	if err = errors.Join(err, mirrorSizes(all, readBackupState().Files)); err != nil {
		return err
	}
	fmt.Printf("%s: integrity ok; %d mirrored files ok\n", newest, len(readBackupState().Files))
	return nil
}

// fetchStore gunzips the newest store copy of the listing all into dst and returns its name.
func fetchStore(d dest, all map[string]int64, dst string) (string, error) {
	copies := matching(all, storeCopyName.MatchString)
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
	if _, err := os.Stat(o.dbPath); err == nil {
		return fmt.Errorf("%s exists; restore -from fills a home with no store; nothing done", o.dbPath)
	}
	dir, sub := splitFrom(o.from)
	d, err := openDestAt(dir, sub)
	if err != nil {
		return err
	}
	all, err := d.files("")
	if err != nil {
		return err
	}
	raw := matching(all, func(p string) bool { return strings.HasPrefix(p, "raw/") })
	if err := restoreRaw(d, raw, o.archive); err != nil {
		return err
	}
	if _, err := fetchStore(d, all, o.dbPath); err != nil { // last: a store there means the restore is done
		return err
	}
	fmt.Printf("restored %s and %d raw copies into %s; folders of backup_also stay at %s/also.\n"+
		"next: trace install -host claude-code -home %q (it asks the name and scope again: config.json is not in the copy), then trace search to check\n",
		o.dbPath, len(raw), o.archive, o.from, o.home)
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
	for _, rel := range raw {
		dst := filepath.Join(archive, filepath.FromSlash(strings.TrimPrefix(rel, "raw/")))
		if err := linkBelow(archive, dst); err != nil { // also refuses a name that climbs out; names a link already there
			return err
		}
		in, _ := rawRel(archive, dst) // below archive: linkBelow checked it
		if err := fetchFile(d, rel, root, in); err != nil {
			return err
		}
	}
	return nil
}

// splitFrom splits -from into the destination and its host folder, at its last separator.
func splitFrom(from string) (string, string) {
	i := strings.LastIndexAny(from, `/\`)
	if i < 0 {
		return from, ""
	}
	return from[:i], from[i+1:]
}

// fetchFile copies rel from the backup d to dst under the raw folder root, whole or not at all.
func fetchFile(d dest, rel string, root *os.Root, dst string) error {
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(d.get(rel, pw)) }()
	defer pr.Close()
	return writeWholeIn(root, dst, pr)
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
func backupAtHook(in hookInput, dbPath string, flags []string) {
	if in.Event == "SessionStart" || in.Event == "Stop" {
		wakeBackup(dbPath, flags, time.Now())
	}
}

// wakeBackup starts one backup when a destination is set, the last success is older than 24 hours, and the lock next
// to the store is free and older than 2 hours; it touches the lock, so the next hooks wait 2 hours.
func wakeBackup(dbPath string, flags []string, now time.Time) error {
	if !backupOn() || !olderThan(readBackupState().LastSuccess, now, 24*time.Hour) {
		return nil
	}
	lockPath := dbPath + ".backup.lock"
	if st, err := os.Stat(lockPath); err == nil && now.Sub(st.ModTime()) < 2*time.Hour {
		return nil
	}
	lock, err := tryLock(lockPath)
	if err != nil || lock == nil {
		return err
	}
	lock.Close()
	os.Chtimes(lockPath, now, now)
	if err := spawnBackup(flags); err != nil { // recorded, so the start block says so (V4)
		st := readBackupState()
		st.LastAttempt, st.LastError = now.UTC().Format(time.RFC3339), "the backup did not start: "+err.Error()
		return writeBackupState(st)
	}
	return nil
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
	st := readBackupState()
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

// checkedDest is to as saved, after a test write there: a folder made absolute, since the hooks' backups run from
// other folders.
func checkedDest(to string) (string, error) {
	d, err := openDest(to)
	if err != nil {
		return to, err
	}
	if _, folder := d.(folderDest); folder {
		to, _ = filepath.Abs(to)
	}
	return to, probeDest(d)
}

// probeDest writes a small file to the destination through .part and a rename, then deletes it.
func probeDest(d dest) error {
	f, err := os.CreateTemp("", "trace-probe-")
	if err != nil {
		return err
	}
	f.WriteString("trace\n")
	f.Close()
	defer os.Remove(f.Name())
	if err := d.put("probe", f.Name(), 6); err != nil {
		return err
	}
	return d.remove([]string{"probe"})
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
