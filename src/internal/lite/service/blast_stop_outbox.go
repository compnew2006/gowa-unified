package service

import (
	"bufio"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Durable STOP file outbox (round 3, Instinct on #262): when every
// DB write for an inbound STOP fails, the STOP is appended to a
// JSONL file in the Lite storage directory (next to gowa-lite.db)
// with fsync before ingestion proceeds — the opt-out is durable
// and retryable even with the DB down. Replay runs at engine
// start, on every engine tick, and before preview/create: each
// entry is recorded as a pending STOP with its ORIGINAL message
// time and finalized; applied entries are removed from the file
// (rewrite via temp file + rename + fsync), unapplied or corrupt
// lines are kept, never silently dropped. Replay is idempotent
// (pending PK + fingerprint-deduplicated tombstone + stop-time
// comparison), so a crash mid-replay replays safely and a late
// replay of an old STOP cannot outrank newer consent.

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
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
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

// replayBlastStopOutboxFile applies every file-outboxed STOP to
// the DB and removes the applied entries. Best-effort and quiet
// when no file exists; failures keep their entries for the next
// replay. Returns how many entries were applied.
func replayBlastStopOutboxFile(ctx context.Context, st *store.Store) int {
	path := blastStopOutboxPath(st)
	if path == "" {
		return 0
	}
	blastStopOutboxMu.Lock()
	defer blastStopOutboxMu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return 0 // no outbox file: nothing to replay
	}
	var lines []string
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			lines = append(lines, line)
		}
	}
	_ = f.Close()
	if len(lines) == 0 {
		return 0
	}
	var remaining []string
	applied := 0
	for _, line := range lines {
		var entry blastStopOutboxEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.TenantID == "" || entry.Key == "" {
			// Corrupt entry: keep it (never silently drop a STOP)
			// and surface it in the log for an operator.
			log.Printf("lite blast: keeping corrupt STOP outbox entry: %q", line)
			remaining = append(remaining, line)
			continue
		}
		stoppedAt := time.Unix(entry.StoppedAtUnix, 0).UTC()
		if entry.StoppedAtUnix == 0 {
			stoppedAt = time.Now().UTC()
		}
		if err := st.RecordBlastOptOutPendingAt(ctx, entry.TenantID, entry.Key, entry.Keyword,
			entry.Fingerprint, entry.DeviceID, entry.ConnectionID, stoppedAt); err != nil {
			log.Printf("lite blast: STOP outbox replay record failed (kept for retry): %v", err)
			remaining = append(remaining, line)
			continue
		}
		if entry.Phone != "" && entry.LID != "" {
			_ = st.LinkBlastLID(ctx, entry.TenantID, entry.Phone, entry.LID)
		}
		if _, err := st.FinalizeBlastOptOutPending(ctx, entry.TenantID, entry.Key); err != nil {
			log.Printf("lite blast: STOP outbox replay finalize failed (pending row retained): %v", err)
			// The pending row now blocks by stop time; keep the
			// entry so a later replay re-asserts finalization.
			remaining = append(remaining, line)
			continue
		}
		applied++
	}
	if applied == 0 {
		return 0
	}
	// Rewrite with only the remaining entries (or remove the file
	// when all applied), atomically: temp file + fsync + rename +
	// dir fsync. A crash before the rename replays applied entries
	// idempotently.
	if len(remaining) == 0 {
		if err := os.Remove(path); err != nil {
			log.Printf("lite blast: remove drained STOP outbox failed: %v", err)
			return applied
		}
		_ = syncDir(filepath.Dir(path))
		return applied
	}
	tmp := path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		log.Printf("lite blast: rewrite STOP outbox failed: %v", err)
		return applied
	}
	for _, line := range remaining {
		if _, err := out.WriteString(line + "\n"); err != nil {
			_ = out.Close()
			log.Printf("lite blast: rewrite STOP outbox failed: %v", err)
			return applied
		}
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		log.Printf("lite blast: rewrite STOP outbox fsync failed: %v", err)
		return applied
	}
	if err := out.Close(); err != nil {
		log.Printf("lite blast: rewrite STOP outbox close failed: %v", err)
		return applied
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("lite blast: rewrite STOP outbox rename failed: %v", err)
		return applied
	}
	_ = syncDir(filepath.Dir(path))
	return applied
}

// replayBlastStopOutbox is the BlastService seam (engine
// start/tick, preview, create).
func (s *BlastService) replayBlastStopOutbox(ctx context.Context) {
	if s == nil || s.st == nil {
		return
	}
	replayBlastStopOutboxFile(ctx, s.st)
}
