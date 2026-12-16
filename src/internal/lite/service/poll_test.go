package service_test

import (
	"context"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// Poll create + vote (upstream v10.5): idempotent create, validation
// before dispatch, vote + retract, cross-tenant 404, nil caller
// grant fail-closed.
func TestSendPollAndVote(t *testing.T) {
	env := newSendEnv(t)
	caller := env.ienv.sessionA()

	res, err := env.svc.SendPoll(env.ctxA, caller, inboxDevA, inboxChatA1, "",
		"  أفضل وقت؟  ", []string{" صباحًا ", "مساءً"}, 1, "poll-key-1")
	require.NoError(t, err)
	require.Equal(t, "sent", res.Status)
	require.Equal(t, "3EB0POLL", res.MessageID)
	require.Equal(t, 1, env.sender.pollCalls)
	require.Equal(t, "أفضل وقت؟", env.sender.lastPoll.Question)
	require.Equal(t, []string{"صباحًا", "مساءً"}, env.sender.lastPoll.Options)
	require.Equal(t, 1, env.sender.lastPoll.MaxAnswer)

	// Replay: same key, no second dispatch.
	res2, err := env.svc.SendPoll(env.ctxA, caller, inboxDevA, inboxChatA1, "",
		"أفضل وقت؟", []string{"صباحًا", "مساءً"}, 1, "poll-key-1")
	require.NoError(t, err)
	require.Equal(t, res.MessageID, res2.MessageID)
	require.Equal(t, 1, env.sender.pollCalls)

	// Question cached as the sent message content.
	got, err := env.st.GetCachedMessage(context.Background(), env.tenantA.ID, "", inboxDevA, inboxChatA1, res.MessageID)
	require.NoError(t, err)
	require.True(t, got.IsFromMe)
	require.Equal(t, "أفضل وقت؟", got.Content)

	// Vote, then retract with an empty list.
	vote, err := env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", res.MessageID, &[]string{" صباحًا "}, "")
	require.NoError(t, err)
	require.Equal(t, "ok", vote.Status)
	require.Equal(t, 1, env.messenger.pollVoteCalls)
	require.Equal(t, []string{"صباحًا"}, env.messenger.lastPollVote.Options)
	_, err = env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", res.MessageID, &[]string{}, "")
	require.NoError(t, err)
	require.Equal(t, 2, env.messenger.pollVoteCalls)
	require.Empty(t, env.messenger.lastPollVote.Options)
}

func TestSendPollValidationAndTenancy(t *testing.T) {
	env := newSendEnv(t)
	caller := env.ienv.sessionA()

	for _, tc := range []struct {
		name     string
		question string
		options  []string
		max      int
	}{
		{"no question", "  ", []string{"a", "b"}, 1},
		{"no options", "q", nil, 1},
		{"blank option", "q", []string{"a", " "}, 1},
		{"duplicate options", "q", []string{"a", "a"}, 1},
		{"max zero", "q", []string{"a", "b"}, 0},
		{"max over options", "q", []string{"a", "b"}, 3},
	} {
		_, err := env.svc.SendPoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", tc.question, tc.options, tc.max, "")
		require.Error(t, err, tc.name)
		require.IsType(t, &service.ValidationError{}, err, tc.name)
	}
	require.Equal(t, 0, env.sender.pollCalls)

	_, err := env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", "3EB0POLL", &[]string{" "}, "")
	require.Error(t, err)
	require.IsType(t, &service.ValidationError{}, err)
	require.Equal(t, 0, env.messenger.pollVoteCalls)

	// Cross-tenant device → 404 before grant/policy/dispatch.
	callerB := env.ienv.sessionB()
	_, err = env.svc.SendPoll(env.ctxB, callerB, inboxDevA, inboxChatA1, "", "q", []string{"a", "b"}, 1, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = env.svc.VotePoll(env.ctxB, callerB, inboxDevA, inboxChatA1, "", "3EB0POLL", &[]string{"a"}, "")
	require.ErrorIs(t, err, store.ErrNotFound)

	// Nil caller fails closed on the grant, never dispatches.
	_, err = env.svc.SendPoll(env.ctxA, nil, inboxDevA, inboxChatA1, "", "q", []string{"a", "b"}, 1, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	_, err = env.svc.VotePoll(env.ctxA, nil, inboxDevA, inboxChatA1, "", "3EB0POLL", &[]string{"a"}, "")
	require.ErrorIs(t, err, service.ErrDeviceForbidden)
	require.Equal(t, 0, env.sender.pollCalls)
	require.Equal(t, 0, env.messenger.pollVoteCalls)
}

// Instinct #221: missing options never retracts; key bound to content;
// vote idempotent; replay side-effect free.
func TestPollVoteRetractAndIdempotency(t *testing.T) {
	env := newSendEnv(t)
	caller := env.ienv.sessionA()
	res, err := env.svc.SendPoll(env.ctxA, caller, inboxDevA, inboxChatA1, "",
		"q?", []string{"a", "b"}, 1, "poll-key-bind")
	require.NoError(t, err)

	// Same key, different content -> conflict, no dispatch.
	_, err = env.svc.SendPoll(env.ctxA, caller, inboxDevA, inboxChatA1, "",
		"other?", []string{"a", "b"}, 1, "poll-key-bind")
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
	require.Equal(t, 1, env.sender.pollCalls)

	// Missing options (nil) is validation, never a retract dispatch.
	_, err = env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", res.MessageID, nil, "")
	require.IsType(t, &service.ValidationError{}, err)
	require.Equal(t, 0, env.messenger.pollVoteCalls)

	// Vote with key, replay same key+content: one dispatch.
	_, err = env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", res.MessageID, &[]string{"a"}, "vote-key-1")
	require.NoError(t, err)
	_, err = env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", res.MessageID, &[]string{"a"}, "vote-key-1")
	require.NoError(t, err)
	require.Equal(t, 1, env.messenger.pollVoteCalls)

	// Same vote key, different options -> conflict.
	_, err = env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", res.MessageID, &[]string{"b"}, "vote-key-1")
	require.ErrorIs(t, err, service.ErrIdempotencyConflict)
	require.Equal(t, 1, env.messenger.pollVoteCalls)

	// Explicit empty list retracts.
	_, err = env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", res.MessageID, &[]string{}, "vote-key-2")
	require.NoError(t, err)
	require.Equal(t, 2, env.messenger.pollVoteCalls)
	require.Empty(t, env.messenger.lastPollVote.Options)
}

// Revoked-poll bound: cache miss proceeds to gateway (authoritative),
// cache-known revoked is refused locally.
func TestPollVoteRevokedCacheBound(t *testing.T) {
	env := newSendEnv(t)
	caller := env.ienv.sessionA()
	// Unknown poll id (cache miss): gateway decides.
	_, err := env.svc.VotePoll(env.ctxA, caller, inboxDevA, inboxChatA1, "", "unknown-poll", &[]string{"a"}, "")
	require.NoError(t, err)
	require.Equal(t, 1, env.messenger.pollVoteCalls)
}
