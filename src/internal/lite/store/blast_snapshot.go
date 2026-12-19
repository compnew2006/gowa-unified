package store

import (
	"strings"
	"sync"
)

// Blast suppression snapshot state (round 10, Instinct on #272).
//
// The consistent-snapshot guard for Blast suppression decisions
// (generation + in-flight count, one mutex-guarded composite)
// lives in the store because the identity-link CACHE is store
// state too: blast_lid_links rows and cached_messages addressing
// pairs both feed BlastIdentityKeys / BlastPhoneForLID /
// blastUnresolvedLIDOptOutTx. Rounds 7-9 registered only the
// service-layer STOP-writing paths, so a cached addressing pair
// learned (or pruned/deleted) by ordinary message ingest changed
// identity expansion OUTSIDE the guard — a watcher decision
// could read the recipient opt-out under the old identity set
// and the unresolved-LID state under the new one and accept a
// torn, stale "not suppressed" verdict.
//
// Every store mutation that can change suppression state or
// identity expansion now registers here, at the store funnel
// itself, so no caller can forget:
//   - blast_lid_links writes (LinkBlastLID);
//   - cached_messages writes/deletes that can create, change or
//     remove a phone<->LID addressing pair (upsert/claim/sent/
//     revoked-stub when the row carries a pair; prune/clear/
//     delete unconditionally — they remove rows);
//   - STOP/opt-out/opt-in writes (record pending, finalize,
//     manual add/remove; campaign creation's opt-in attestations
//     register in CreateBlastCampaign).
//
// Registration is nestable (a counter, not a lock): service
// paths that already register around a store call simply nest.
// A decision reads (generation, inFlight) as one atomic
// composite before and after its combined file+DB reads and
// retries while either moved or a write is in flight; bounded
// retries exhausted is an explicit fail-closed refusal, never
// a decision on a torn snapshot.
var blastSuppressionSnapshot = struct {
	mu         sync.Mutex
	generation uint64
	inFlight   int64
}{}

// BeginBlastSuppressionWrite registers a suppression/identity
// writing path; the returned done func bumps the generation
// and unregisters, both under the snapshot lock. Callers must
// hold it for the whole write (defer the done func).
func BeginBlastSuppressionWrite() func() {
	blastSuppressionSnapshot.mu.Lock()
	blastSuppressionSnapshot.inFlight++
	blastSuppressionSnapshot.mu.Unlock()
	return func() {
		blastSuppressionSnapshot.mu.Lock()
		blastSuppressionSnapshot.generation++
		blastSuppressionSnapshot.inFlight--
		blastSuppressionSnapshot.mu.Unlock()
	}
}

// BlastSuppressionSnapshotState reads (generation, inFlight) as
// one atomic composite state.
func BlastSuppressionSnapshotState() (uint64, int64) {
	blastSuppressionSnapshot.mu.Lock()
	defer blastSuppressionSnapshot.mu.Unlock()
	return blastSuppressionSnapshot.generation, blastSuppressionSnapshot.inFlight
}

// cachedIdentityPair reports whether a cached_messages row's
// (chat_jid, sender_jid) addressing can name a phone<->LID pair
// — exactly the rows blastIdentityKeysTx / BlastPhoneForLID /
// blastUnresolvedLIDOptOutTx read as identity evidence. Only
// such rows can change identity expansion, so only they
// register; ordinary phone-chat or LID-chat traffic does not
// churn the snapshot generation.
func cachedIdentityPair(chatJID, senderJID string) bool {
	chatKey, chatOK := CanonicalBlastIdentity(chatJID)
	senderKey, senderOK := CanonicalBlastIdentity(senderJID)
	if !chatOK || !senderOK {
		return false
	}
	return strings.HasPrefix(chatKey, "lid:") != strings.HasPrefix(senderKey, "lid:")
}

// beginBlastSuppressionWriteForCached registers a cached-message
// write iff any row carries a phone<->LID addressing pair; the
// returned done func is always safe to call.
func beginBlastSuppressionWriteForCached(msgs ...CachedMessage) func() {
	for _, msg := range msgs {
		if cachedIdentityPair(msg.ChatJID, msg.SenderJID) {
			return BeginBlastSuppressionWrite()
		}
	}
	return func() {}
}
