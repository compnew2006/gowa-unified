package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Durable STOP file outbox (round 3, Instinct on #262; round 4
// merged-read): when every DB write for an inbound STOP fails, the
// STOP is appended to a JSONL file in the Lite storage directory
// (next to gowa-lite.db) with fsync before ingestion proceeds —
// the opt-out is durable and retryable even with the DB down.
// Replay runs at engine start, on every engine tick, and before
// preview/create: each entry is recorded as a pending STOP with
// its ORIGINAL message time and finalized; applied entries are
// removed from the file (rewrite via temp file + rename + fsync),
// unapplied entries are kept, never silently dropped. Replay is
// idempotent (pending PK + fingerprint-deduplicated tombstone +
// stop-time comparison), so a crash mid-replay replays safely and
// a late replay of an old STOP cannot outrank newer consent.
//
// MERGED READ (round 4): suppression never waits for replay to
// succeed. Every suppression check — preview/create analysis, the
// engine send decision and pre-send recheck, the mid-call watcher,
// and the away-reply guard — merges the file entries with the DB
// state at check time, so a STOP whose DB replay is still failing
// blocks exactly like a DB STOP. Reads are cached by
// (path, size, mtime) and the cache is invalidated on every
// append/replay rewrite in this process; an external change is
// picked up by the size/mtime check on the next read.
//
// PARTIAL LAST LINE (round 4): a crash mid-append can leave a
// truncated final line (no trailing newline, unparseable). It
// never poisons earlier entries: valid lines still apply/block,
// the partial tail is quarantined to blast-stop-outbox.corrupt
// (append + fsync, logged as audit) and removed from the outbox,
// and appends first terminate any unterminated tail with a
// newline so a new entry can never concatenate onto a partial
// line. A complete JSON entry missing only its newline still
// applies. Newline-terminated corrupt lines are kept in place
// (never silently dropped) and logged on every replay.
//
// CANCEL/RECOVERY LIMITS (documented, round 4): a file STOP blocks
// future decisions from the moment it is fsynced; it cannot recall
// a message already dispatched to the gateway, and a send already
// inside the gateway call is cancelled only if the sender honors
// context cancellation (else outcome_unknown, never resent). If
// BOTH the DB and the file append fail, ingestion errors for
// redelivery — that is the only path where a STOP is not yet
// durable, and it is never dedup-swallowed.

// UNREADABLE FILE (round 5): a MISSING outbox file means "no file
// STOPs" and is normal. A file that EXISTS but cannot be opened/
// read (permission, a directory squatting on the path, an I/O
// error or partial read mid-file), or that contains a corrupt or
// crash-truncated line not yet quarantined by replay, is an
// explicit ErrBlastStopOutboxUnreadable error on EVERY decision
// path — preview/create analysis, engine decision/recheck/
// watcher, away schedule/fire, opt-out removal. It is never
// silently read as "no records": suppression state is not
// provably complete, so the decision refuses/cancels
// (fail-closed) until replay quarantines the partial tail or an
// operator makes the file readable. Replay itself distinguishes
// the same cases: missing = nothing to do; unreadable =
// unresolved + error, pausing send decisions like an unapplied
// record.
//
// IDENTITY (round 5): every file-STOP check resolves the recipient
// through the same canonical identity expansion as the DB checks
// (store.BlastIdentityKeys: phone + linked/cached LIDs, and
// LID -> linked phone), so a STOP that exists only in the file
// under a linked LID blocks preview/create, send, watcher, away
// and opt-out removal exactly like a DB STOP under that LID.

const blastStopOutboxFileName = "blast-stop-outbox.jsonl"

// ErrBlastStopOutboxUnreadable: the STOP outbox file exists but
// cannot be read completely (or holds a corrupt/partial line
// replay has not quarantined yet). Fail-closed on every decision
// path (503, same code family as ErrBlastStopOutboxUnresolved);
// never treated as an empty outbox.
var ErrBlastStopOutboxUnreadable = errors.New("lite blast: STOP outbox file cannot be read completely; decisions are paused until it is readable")

func blastStopOutboxUnreadableErr(err error) error {
	return fmt.Errorf("%w: %v", ErrBlastStopOutboxUnreadable, err)
}

// blastStopOutboxEntry is one durable STOP record.
type blastStopOutboxEntry struct {
	TenantID      string `json:"tenant_id"`
	Key           string `json:"key"`
	Keyword       string `json:"keyword"`
	Fingerprint   string `json:"fingerprint"`
	DeviceID      string `json:"device_id"`
	ConnectionID  string `json:"connection_id"`
	Phone         string `json:"phone,omitempty"`
	LID           string `json:"lid,omitempty"`
	StoppedAtUnix int64  `json:"stopped_at_unix"`
}

// blastStopOutboxMu serializes appends/replays in-process (the
// single Lite process owns the storage directory).
var blastStopOutboxMu sync.Mutex

// blastStopOutboxPath is the outbox file next to the Lite DB, or
// "" for an in-memory DB (no durable storage exists to outbox to;
// DB failure there is unrecoverable by construction and ingestion
// retries instead).
func blastStopOutboxPath(st *store.Store) string {
	if st == nil {
		return ""
	}
	dbPath := st.Path()
	if dbPath == "" || dbPath == ":memory:" {
		return ""
	}
	return filepath.Join(filepath.Dir(dbPath), blastStopOutboxFileName)
}

// appendBlastStopOutbox appends one entry and fsyncs file + dir
// before returning: once this succeeds the STOP survives a crash.
func appendBlastStopOutbox(st *store.Store, entry blastStopOutboxEntry) error {
	path := blastStopOutboxPath(st)
	if path == "" {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	blastStopOutboxMu.Lock()
	defer blastStopOutboxMu.Unlock()
	// Crash-truncated partial tail: quarantine it now (audit
	// sidecar) and truncate it away, so this entry never
	// concatenates onto it and it cannot fail-close decisions
	// forever. A complete JSON entry missing only its newline is
	// terminated and kept.
	existing, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		// Exists but unreadable: appending blind could concatenate
		// onto an unknown partial tail. Fail so ingestion retries.
		return readErr
	}
	if readErr == nil && len(existing) > 0 &&
		existing[len(existing)-1] != '\n' {
		tailStart := strings.LastIndexByte(string(existing), '\n') + 1
		tail := strings.TrimSpace(string(existing[tailStart:]))
		if tail != "" {
			if _, ok := parseBlastStopOutboxLine(tail); !ok {
				if quarantineBlastStopPartial(path, tail) {
					if err := os.Truncate(path, int64(tailStart)); err != nil {
						return err
					}
				}
			}
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	if info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err != nil {
			_ = f.Close()
			return err
		} else if last[0] != '\n' {
			if _, err := f.Write([]byte{'\n'}); err != nil {
				_ = f.Close()
				return err
			}
		}
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	invalidateBlastStopOutboxCache(path)
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}

// blastStopOutboxLine is one physical line plus whether it was
// newline-terminated (an unterminated unparseable LAST line is a
// crash-truncated partial, quarantined — see file header).
type blastStopOutboxLine struct {
	text       string
	terminated bool
}

// readBlastStopOutboxLines reads every line without a scanner
// length cap silently truncating the tail.
func readBlastStopOutboxLines(path string) ([]blastStopOutboxLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var lines []blastStopOutboxLine
	reader := bufio.NewReader(f)
	for {
		raw, err := reader.ReadString('\n')
		if raw != "" {
			terminated := strings.HasSuffix(raw, "\n")
			if text := strings.TrimSpace(raw); text != "" {
				lines = append(lines, blastStopOutboxLine{text: text, terminated: terminated})
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return lines, nil
			}
			return lines, err
		}
	}
}

func parseBlastStopOutboxLine(text string) (blastStopOutboxEntry, bool) {
	var entry blastStopOutboxEntry
	if err := json.Unmarshal([]byte(text), &entry); err != nil ||
		entry.TenantID == "" || entry.Key == "" {
		return blastStopOutboxEntry{}, false
	}
	return entry, true
}

// quarantineBlastStopPartial appends a crash-truncated partial
// line to the .corrupt sidecar (fsync) as its audit record.
// Best-effort: on failure the caller keeps the line in the outbox.
func quarantineBlastStopPartial(path, line string) bool {
	sidecar := path + ".corrupt"
	f, err := os.OpenFile(sidecar, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("lite blast: quarantine partial STOP outbox line failed (kept in outbox): %v", err)
		return false
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		_ = f.Close()
		log.Printf("lite blast: quarantine partial STOP outbox line failed (kept in outbox): %v", err)
		return false
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		log.Printf("lite blast: quarantine partial STOP outbox line fsync failed (kept in outbox): %v", err)
		return false
	}
	if err := f.Close(); err != nil {
		log.Printf("lite blast: quarantine partial STOP outbox line close failed (kept in outbox): %v", err)
		return false
	}
	_ = syncDir(filepath.Dir(path))
	log.Printf("lite blast: quarantined partial STOP outbox line to %s: %q", sidecar, line)
	return true
}

// --- Merged read (round 4): file entries at suppression time ---

type blastStopOutboxCache struct {
	path    string
	size    int64
	modTime time.Time
	entries []blastStopOutboxEntry
}

var blastStopOutboxCacheMu sync.Mutex
var blastStopOutboxCached blastStopOutboxCache

func invalidateBlastStopOutboxCache(path string) {
	blastStopOutboxCacheMu.Lock()
	defer blastStopOutboxCacheMu.Unlock()
	if blastStopOutboxCached.path == path {
		blastStopOutboxCached = blastStopOutboxCache{}
	}
}

// blastStopOutboxEntries returns the valid file entries, cached by
// (path, size, mtime) with invalidation on in-process writes.
// Round 5 error contract: a MISSING file is (nil, nil) — no file
// STOPs, normal. A file that exists but cannot be stat'ed/opened/
// read completely, is a directory, or contains a corrupt or
// crash-truncated (partial) line replay has not quarantined yet,
// is an explicit ErrBlastStopOutboxUnreadable — the valid entries
// read so far are returned alongside it, but every caller must
// refuse the decision on the error, never read it as "empty".
// Errors are never cached, so fixing permissions/corruption is
// picked up on the next check. The read runs under the outbox
// mutex so it can never observe a torn append/replay rewrite.
func blastStopOutboxEntries(st *store.Store) ([]blastStopOutboxEntry, error) {
	path := blastStopOutboxPath(st)
	if path == "" {
		return nil, nil
	}
	blastStopOutboxMu.Lock()
	defer blastStopOutboxMu.Unlock()
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		invalidateBlastStopOutboxCache(path)
		return nil, nil
	}
	if err != nil {
		invalidateBlastStopOutboxCache(path)
		return nil, blastStopOutboxUnreadableErr(err)
	}
	if info.IsDir() {
		invalidateBlastStopOutboxCache(path)
		return nil, blastStopOutboxUnreadableErr(
			errors.New("STOP outbox path is a directory"))
	}
	blastStopOutboxCacheMu.Lock()
	if blastStopOutboxCached.path == path &&
		blastStopOutboxCached.size == info.Size() &&
		blastStopOutboxCached.modTime.Equal(info.ModTime()) {
		entries := blastStopOutboxCached.entries
		blastStopOutboxCacheMu.Unlock()
		return entries, nil
	}
	blastStopOutboxCacheMu.Unlock()
	lines, err := readBlastStopOutboxLines(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // drained between stat and open: no records
	}
	if err != nil {
		// Open/read failure or partial read: the entries read so
		// far are NOT a complete suppression state.
		invalidateBlastStopOutboxCache(path)
		return nil, blastStopOutboxUnreadableErr(err)
	}
	var entries []blastStopOutboxEntry
	corrupt := 0
	for _, line := range lines {
		if entry, ok := parseBlastStopOutboxLine(line.text); ok {
			entries = append(entries, entry)
		} else {
			corrupt++
		}
	}
	if corrupt > 0 {
		// Corrupt newline-terminated lines and an unquarantined
		// partial tail alike: an unparseable STOP record may name
		// anyone, so no decision may proceed on the valid subset.
		// Replay quarantines a partial tail (then this clears);
		// a corrupt complete line stays until an operator acts.
		invalidateBlastStopOutboxCache(path)
		return entries, blastStopOutboxUnreadableErr(fmt.Errorf(
			"%d corrupt/partial STOP outbox line(s)", corrupt))
	}
	blastStopOutboxCacheMu.Lock()
	blastStopOutboxCached = blastStopOutboxCache{
		path: path, size: info.Size(), modTime: info.ModTime(), entries: entries,
	}
	blastStopOutboxCacheMu.Unlock()
	return entries, nil
}

// entryKeys is every canonical identity key a file entry names
// (its key plus the learned phone/LID pair).
func (e blastStopOutboxEntry) entryKeys() []string {
	seen := map[string]bool{}
	var keys []string
	add := func(raw string) {
		if k, ok := store.CanonicalBlastIdentity(raw); ok && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	add(e.Key)
	add(e.Phone)
	if e.LID != "" {
		add("lid:" + e.LID)
	}
	return keys
}

func (e blastStopOutboxEntry) stoppedAt() time.Time {
	if e.StoppedAtUnix == 0 {
		// Legacy entry without a stop instant: receipt-time
		// policy — treated as now at read time, so it blocks
		// until replay stamps it durably.
		return time.Now().UTC()
	}
	return time.Unix(e.StoppedAtUnix, 0).UTC()
}

// blastFileStopTimes merges file STOP instants per phone into a
// DB-derived latest-stop map (preview/create analysis). A file
// read error propagates: the caller refuses the decision.
func blastFileStopTimes(st *store.Store, tenantID string, into map[string]time.Time) error {
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.TenantID != tenantID {
			continue
		}
		at := entry.stoppedAt()
		for _, k := range entry.entryKeys() {
			if strings.HasPrefix(k, "lid:") {
				continue // phone-keyed map; LID handled by expansion
			}
			if at.After(into[k]) {
				into[k] = at
			}
		}
	}
	return nil
}

// blastFileUnresolvedLID reports whether a file entry is an
// unresolved LID STOP attributed to this device pair (or unknown
// device, fail closed like the DB rule). Identity resolution is
// the shared one (round 5): a LID paired with a phone in
// blast_lid_links/cached_messages (BlastPhoneForLID) is resolved
// and recipient-scoped, matching the DB rule; a lookup or file
// error propagates so the caller fails closed instead of guessing.
func blastFileUnresolvedLID(ctx context.Context, st *store.Store, tenantID, connectionID, deviceID string) (bool, error) {
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.TenantID != tenantID || entry.Phone != "" {
			continue
		}
		key, ok := store.CanonicalBlastIdentity(entry.Key)
		if !ok || !strings.HasPrefix(key, "lid:") {
			continue
		}
		phone, err := st.BlastPhoneForLID(ctx, tenantID, strings.TrimPrefix(key, "lid:"))
		if err != nil {
			return false, err
		}
		if phone != "" {
			continue
		}
		if entry.DeviceID == "" ||
			(entry.DeviceID == deviceID && entry.ConnectionID == connectionID) {
			return true, nil
		}
	}
	return false, nil
}

// blastFileStopForRecipient returns the latest file STOP instant
// naming this recipient under any identity form the caller knows
// (phone, JID, plus DB-expanded linked keys passed in extraKeys —
// the shared BlastIdentityKeys expansion, round 5, so a file STOP
// under a linked LID names the phone recipient and vice versa).
// A file read error propagates.
func blastFileStopForRecipient(st *store.Store, tenantID, phone, jid string, extraKeys []string) (time.Time, error) {
	entries, err := blastStopOutboxEntries(st)
	if err != nil {
		return time.Time{}, err
	}
	want := map[string]bool{}
	for _, raw := range append([]string{phone, jid}, extraKeys...) {
		if k, ok := store.CanonicalBlastIdentity(raw); ok {
			want[k] = true
		}
	}
	var latest time.Time
	for _, entry := range entries {
		if entry.TenantID != tenantID {
			continue
		}
		for _, k := range entry.entryKeys() {
			if want[k] {
				if at := entry.stoppedAt(); at.After(latest) {
					latest = at
				}
				break
			}
		}
	}
	return latest, nil
}

// blastFileOptedOut is the merged-read suppression predicate for
// callers outside the store transaction (away reply, watcher):
// a file STOP blocks unless a strictly newer consent is recorded
// in the DB (same timing rule as everywhere). Round 5: identity
// expands through store.BlastIdentityKeys exactly like the DB
// check (a file-only STOP under a linked LID blocks the phone
// chat/recipient, and a phone-keyed file STOP blocks the LID
// chat), consent is checked under every phone form of the
// identity, and every error — file unreadable/corrupt, identity
// expansion, consent lookup — propagates so the caller fails
// closed instead of sending.
func blastFileOptedOut(ctx context.Context, st *store.Store, tenantID, phone, jid string) (bool, error) {
	keys, err := st.BlastIdentityKeys(ctx, tenantID, phone, jid)
	if err != nil {
		return false, err
	}
	at, err := blastFileStopForRecipient(st, tenantID, phone, jid, keys)
	if err != nil {
		return false, err
	}
	if at.IsZero() {
		return false, nil
	}
	// A strictly newer recorded opt-in lifts it (replay will
	// supersede the entry); without one the file STOP stands.
	for _, k := range keys {
		if strings.HasPrefix(k, "lid:") {
			continue
		}
		optedInAt, err := st.LatestBlastOptInAt(ctx, tenantID, k)
		if err != nil {
			return false, err
		}
		if optedInAt.After(at) {
			return false, nil
		}
	}
	return true, nil
}

// replayBlastStopOutboxFile applies every file-outboxed STOP to
// the DB and removes the applied entries. Quiet when no file
// exists; failures keep their entries for the next replay
// (suppression merges the file meanwhile — round 4). A
// crash-truncated partial last line is quarantined; valid entries
// before it still apply. Returns how many entries were applied.
func replayBlastStopOutboxFile(ctx context.Context, st *store.Store) int {
	applied, _, _ := replayBlastStopOutboxFileStatus(ctx, st)
	return applied
}

// replayBlastStopOutboxFileStatus is replayBlastStopOutboxFile
// plus the unresolved count and an explicit error. FAIL-CLOSED
// (Instinct on #264, completed round 5): while unresolved > 0 or
// err != nil, no preview/create/send decision may succeed —
// merged read still blocks the named recipient as defense in
// depth, but an unapplied or unreadable STOP record means
// suppression state is not provably complete, so decisions refuse
// outright until replay lands or an operator fixes the file.
// A MISSING file is (0, 0, nil): no records, normal. A file that
// exists but cannot be opened/read (permission, directory, I/O
// or partial-read error) is unresolved=1 with
// ErrBlastStopOutboxUnreadable — never "nothing to replay".
// Rewrite/remove/sync failures after applying are likewise
// errors with unresolved >= 1: the file state is not what the
// DB state claims, so decisions pause until a replay drains it.
func replayBlastStopOutboxFileStatus(ctx context.Context, st *store.Store) (int, int, error) {
	path := blastStopOutboxPath(st)
	if path == "" {
		return 0, 0, nil
	}
	blastStopOutboxMu.Lock()
	defer blastStopOutboxMu.Unlock()
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return 0, 1, blastStopOutboxUnreadableErr(
			errors.New("STOP outbox path is a directory"))
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, 1, blastStopOutboxUnreadableErr(err)
	}
	lines, err := readBlastStopOutboxLines(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil // no outbox file: nothing to replay
	}
	if err != nil {
		return 0, 1, blastStopOutboxUnreadableErr(err)
	}
	if len(lines) == 0 {
		return 0, 0, nil
	}
	var remaining []string
	applied := 0
	changed := false
	corruptRemaining := 0
	for i, line := range lines {
		entry, ok := parseBlastStopOutboxLine(line.text)
		if !ok {
			if i == len(lines)-1 && !line.terminated {
				// Crash mid-append: quarantine the partial
				// tail (audit sidecar), keep applying the
				// valid entries around it.
				if quarantineBlastStopPartial(path, line.text) {
					changed = true
					continue
				}
			}
			// Corrupt entry: keep it (never silently drop a
			// STOP) and surface it in the log for an operator.
			log.Printf("lite blast: keeping corrupt STOP outbox entry: %q", line.text)
			corruptRemaining++
			remaining = append(remaining, line.text)
			continue
		}
		// Learn the phone<->LID pair BEFORE recording (round 5):
		// the record's first-instant canonicalization expands
		// identity through the link, so a second copy recorded
		// under the other key form is lowered to this entry's
		// earlier instant too. A link failure keeps the entry.
		if entry.Phone != "" && entry.LID != "" {
			if err := st.LinkBlastLID(ctx, entry.TenantID, entry.Phone, entry.LID); err != nil {
				log.Printf("lite blast: STOP outbox replay link failed (kept for retry): %v", err)
				remaining = append(remaining, line.text)
				continue
			}
		}
		stoppedAt := entry.stoppedAt()
		if err := st.RecordBlastOptOutPendingAt(ctx, entry.TenantID, entry.Key, entry.Keyword,
			entry.Fingerprint, entry.DeviceID, entry.ConnectionID, stoppedAt); err != nil {
			log.Printf("lite blast: STOP outbox replay record failed (kept for retry; merged read still blocks): %v", err)
			remaining = append(remaining, line.text)
			continue
		}
		if _, err := st.FinalizeBlastOptOutPending(ctx, entry.TenantID, entry.Key); err != nil {
			log.Printf("lite blast: STOP outbox replay finalize failed (pending row retained): %v", err)
			// The pending row now blocks by stop time; keep the
			// entry so a later replay re-asserts finalization.
			remaining = append(remaining, line.text)
			continue
		}
		applied++
		changed = true
	}
	corruptErr := func() error {
		if corruptRemaining == 0 {
			return nil
		}
		return blastStopOutboxUnreadableErr(fmt.Errorf(
			"%d corrupt STOP outbox line(s) kept for operator review", corruptRemaining))
	}
	if !changed {
		return 0, len(remaining), corruptErr()
	}
	defer invalidateBlastStopOutboxCache(path)
	// Rewrite with only the remaining entries (or remove the file
	// when all applied), atomically: temp file + fsync + rename +
	// dir fsync. A crash before the rename replays applied entries
	// idempotently.
	rewriteErr := func(err error) (int, int, error) {
		log.Printf("lite blast: STOP outbox rewrite/remove failed (decisions paused): %v", err)
		unresolved := len(remaining)
		if unresolved == 0 {
			unresolved = 1
		}
		return applied, unresolved, fmt.Errorf("%w: %v", ErrBlastStopOutboxUnresolved, err)
	}
	if len(remaining) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return rewriteErr(err)
		}
		if err := syncDir(filepath.Dir(path)); err != nil {
			return rewriteErr(err)
		}
		return applied, 0, corruptErr()
	}
	tmp := path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return rewriteErr(err)
	}
	for _, line := range remaining {
		if _, err := out.WriteString(line + "\n"); err != nil {
			_ = out.Close()
			return rewriteErr(err)
		}
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return rewriteErr(err)
	}
	if err := out.Close(); err != nil {
		return rewriteErr(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return rewriteErr(err)
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return rewriteErr(err)
	}
	return applied, len(remaining), corruptErr()
}

// replayBlastStopOutbox is the BlastService seam (engine
// start/tick, preview, create, opt-out removal). Callers must
// refuse the decision on unresolved > 0 OR err != nil.
func (s *BlastService) replayBlastStopOutbox(ctx context.Context) (int, error) {
	if s == nil || s.st == nil {
		return 0, nil
	}
	_, unresolved, err := replayBlastStopOutboxFileStatus(ctx, s.st)
	return unresolved, err
}
