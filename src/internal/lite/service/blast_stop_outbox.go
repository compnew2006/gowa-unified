package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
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

const blastStopOutboxFileName = "blast-stop-outbox.jsonl"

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
	if existing, err := os.ReadFile(path); err == nil && len(existing) > 0 &&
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
	if info, err := f.Stat(); err == nil && info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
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
// Partial/corrupt lines are skipped here (replay quarantines the
// partial tail; valid entries before it still block).
func blastStopOutboxEntries(st *store.Store) []blastStopOutboxEntry {
	path := blastStopOutboxPath(st)
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		invalidateBlastStopOutboxCache(path)
		return nil
	}
	blastStopOutboxCacheMu.Lock()
	defer blastStopOutboxCacheMu.Unlock()
	if blastStopOutboxCached.path == path &&
		blastStopOutboxCached.size == info.Size() &&
		blastStopOutboxCached.modTime.Equal(info.ModTime()) {
		return blastStopOutboxCached.entries
	}
	lines, err := readBlastStopOutboxLines(path)
	if err != nil {
		return nil
	}
	var entries []blastStopOutboxEntry
	for _, line := range lines {
		if entry, ok := parseBlastStopOutboxLine(line.text); ok {
			entries = append(entries, entry)
		}
	}
	blastStopOutboxCached = blastStopOutboxCache{
		path: path, size: info.Size(), modTime: info.ModTime(), entries: entries,
	}
	return entries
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
// DB-derived latest-stop map (preview/create analysis).
func blastFileStopTimes(st *store.Store, tenantID string, into map[string]time.Time) {
	for _, entry := range blastStopOutboxEntries(st) {
		if entry.TenantID != tenantID {
			continue
		}
		at := entry.stoppedAt()
		for _, k := range entry.entryKeys() {
			if strings.HasPrefix(k, "lid:") {
				continue // phone-keyed map; LID handled below
			}
			if at.After(into[k]) {
				into[k] = at
			}
		}
	}
}

// blastFileUnresolvedLID reports whether a file entry is an
// unresolved LID STOP attributed to this device pair (or unknown
// device, fail closed like the DB rule).
func blastFileUnresolvedLID(st *store.Store, tenantID, connectionID, deviceID string) bool {
	// A LID paired with a phone in cached_messages/links is
	// resolved (recipient-scoped), matching the DB rule.
	for _, entry := range blastStopOutboxEntries(st) {
		if entry.TenantID != tenantID || entry.Phone != "" {
			continue
		}
		key, ok := store.CanonicalBlastIdentity(entry.Key)
		if !ok || !strings.HasPrefix(key, "lid:") {
			continue
		}
		if phone, err := st.BlastPhoneForLID(context.Background(), tenantID,
			strings.TrimPrefix(key, "lid:")); err == nil && phone != "" {
			continue
		}
		if entry.DeviceID == "" ||
			(entry.DeviceID == deviceID && entry.ConnectionID == connectionID) {
			return true
		}
	}
	return false
}

// blastFileStopForRecipient returns the latest file STOP instant
// naming this recipient under any identity form the caller knows
// (phone, JID, plus DB-expanded linked keys passed in extraKeys).
func blastFileStopForRecipient(st *store.Store, tenantID, phone, jid string, extraKeys []string) time.Time {
	want := map[string]bool{}
	for _, raw := range append([]string{phone, jid}, extraKeys...) {
		if k, ok := store.CanonicalBlastIdentity(raw); ok {
			want[k] = true
		}
	}
	var latest time.Time
	for _, entry := range blastStopOutboxEntries(st) {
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
	return latest
}

// blastFileOptedOut is the merged-read suppression predicate for
// callers outside the store transaction (away reply, watcher):
// a file STOP blocks unless a strictly newer consent is recorded
// in the DB (same timing rule as everywhere).
func blastFileOptedOut(ctx context.Context, st *store.Store, tenantID, phone, jid string) bool {
	at := blastFileStopForRecipient(st, tenantID, phone, jid, nil)
	if at.IsZero() {
		return false
	}
	// A strictly newer recorded opt-in lifts it (replay will
	// supersede the entry); without one the file STOP stands.
	consentPhone := phone
	if key, ok := store.CanonicalBlastIdentity(phone); ok && strings.HasPrefix(key, "lid:") {
		if linked, err := st.BlastPhoneForLID(ctx, tenantID, strings.TrimPrefix(key, "lid:")); err == nil && linked != "" {
			consentPhone = linked
		}
	}
	if optedInAt, err := st.LatestBlastOptInAt(ctx, tenantID, consentPhone); err == nil &&
		optedInAt.After(at) {
		return false
	}
	return true
}

// replayBlastStopOutboxFile applies every file-outboxed STOP to
// the DB and removes the applied entries. Best-effort and quiet
// when no file exists; failures keep their entries for the next
// replay (suppression merges the file meanwhile — round 4). A
// crash-truncated partial last line is quarantined; valid entries
// before it still apply. Returns how many entries were applied.
func replayBlastStopOutboxFile(ctx context.Context, st *store.Store) int {
	applied, _ := replayBlastStopOutboxFileStatus(ctx, st)
	return applied
}

// replayBlastStopOutboxFileStatus is replayBlastStopOutboxFile
// plus the unresolved count: entries (valid or corrupt) still in
// the file because applying them failed. FAIL-CLOSED (Instinct on
// #264): while unresolved > 0, no preview/create/send decision
// may succeed — merged read still blocks the named recipient as
// defense in depth, but an unapplied STOP record means suppression
// state is not provably complete, so decisions refuse outright
// until replay lands or an operator quarantines the record.
func replayBlastStopOutboxFileStatus(ctx context.Context, st *store.Store) (int, int) {
	path := blastStopOutboxPath(st)
	if path == "" {
		return 0, 0
	}
	blastStopOutboxMu.Lock()
	defer blastStopOutboxMu.Unlock()
	lines, err := readBlastStopOutboxLines(path)
	if err != nil {
		return 0, 0 // no outbox file: nothing to replay
	}
	if len(lines) == 0 {
		return 0, 0
	}
	var remaining []string
	applied := 0
	changed := false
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
			remaining = append(remaining, line.text)
			continue
		}
		stoppedAt := entry.stoppedAt()
		if err := st.RecordBlastOptOutPendingAt(ctx, entry.TenantID, entry.Key, entry.Keyword,
			entry.Fingerprint, entry.DeviceID, entry.ConnectionID, stoppedAt); err != nil {
			log.Printf("lite blast: STOP outbox replay record failed (kept for retry; merged read still blocks): %v", err)
			remaining = append(remaining, line.text)
			continue
		}
		if entry.Phone != "" && entry.LID != "" {
			_ = st.LinkBlastLID(ctx, entry.TenantID, entry.Phone, entry.LID)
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
	if !changed {
		return 0, len(remaining)
	}
	defer invalidateBlastStopOutboxCache(path)
	// Rewrite with only the remaining entries (or remove the file
	// when all applied), atomically: temp file + fsync + rename +
	// dir fsync. A crash before the rename replays applied entries
	// idempotently.
	if len(remaining) == 0 {
		if err := os.Remove(path); err != nil {
			log.Printf("lite blast: remove drained STOP outbox failed: %v", err)
			return applied, len(remaining)
		}
		_ = syncDir(filepath.Dir(path))
		return applied, len(remaining)
	}
	tmp := path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("lite blast: rewrite STOP outbox failed: %v", err)
		return applied, len(remaining)
	}
	for _, line := range remaining {
		if _, err := out.WriteString(line + "\n"); err != nil {
			_ = out.Close()
			log.Printf("lite blast: rewrite STOP outbox failed: %v", err)
			return applied, len(remaining)
		}
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		log.Printf("lite blast: rewrite STOP outbox fsync failed: %v", err)
		return applied, len(remaining)
	}
	if err := out.Close(); err != nil {
		log.Printf("lite blast: rewrite STOP outbox close failed: %v", err)
		return applied, len(remaining)
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("lite blast: rewrite STOP outbox rename failed: %v", err)
		return applied, len(remaining)
	}
	_ = syncDir(filepath.Dir(path))
	return applied, len(remaining)
}

// replayBlastStopOutbox is the BlastService seam (engine
// start/tick, preview, create).
func (s *BlastService) replayBlastStopOutbox(ctx context.Context) int {
	if s == nil || s.st == nil {
		return 0
	}
	_, unresolved := replayBlastStopOutboxFileStatus(ctx, s.st)
	return unresolved
}
