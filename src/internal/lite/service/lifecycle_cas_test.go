package service_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// F-4 (expert review 2026-12-14): the lifecycle check ran in memory
// and the upsert was unconditional, so two agents claiming the same
// chat both succeeded and the last write silently won. Acceptance:
// 50 goroutines claim one chat, exactly one wins, under -race.
func TestClaimChatConcurrentExactlyOneWinner(t *testing.T) {
	env := newLifeEnv(t)

	const agents = 50
	users := make([]*store.SessionUser, agents)
	for i := range users {
		u, err := env.st.CreateUser(env.ctxA, &store.User{
			TenantID: &env.tenantA.ID, Username: fmt.Sprintf("cas-agent-%d", i),
			DisplayName: fmt.Sprintf("CAS Agent %d", i), Role: "agent",
			PasswordHash: "unused", IsActive: true,
		})
		require.NoError(t, err)
		users[i] = &store.SessionUser{User: u}
	}

	start := make(chan struct{})
	errs := make([]error, agents)
	var wg sync.WaitGroup
	for i, user := range users {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = env.svc.ClaimChat(env.ctxA, user, lifeDevA, lifeChat1, "",
				service.LifecycleActionOptions{})
		}()
	}
	close(start)
	wg.Wait()

	winners := 0
	var winnerID int64
	for i, err := range errs {
		if err == nil {
			winners++
			winnerID = users[i].User.ID
			continue
		}
		require.ErrorIs(t, err, service.ErrAlreadyClaimed, "agent %d", i)
	}
	require.Equal(t, 1, winners, "exactly one of %d concurrent claims may succeed", agents)

	state, err := env.svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Equal(t, "open", state.Assignment.Status)
	require.NotNil(t, state.Assignment.AssignedUserID)
	require.Equal(t, winnerID, *state.Assignment.AssignedUserID)

	claimed := 0
	for _, ev := range state.Events {
		if ev.EventType == "claimed" {
			claimed++
		}
	}
	require.Equal(t, 1, claimed, "exactly one claimed event may be recorded")
}

// Concurrent closes of one open chat: the transition happens once
// (one closed event); the losers observe the closed state and answer
// the same idempotent no-op a sequential second close gets — never a
// second event, never an error.
func TestCloseChatConcurrentExactlyOneTransition(t *testing.T) {
	env := newLifeEnv(t)
	_, err := env.svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "",
		service.LifecycleActionOptions{})
	require.NoError(t, err)

	const closers = 20
	start := make(chan struct{})
	results := make([]*service.CloseResult, closers)
	errs := make([]error, closers)
	var wg sync.WaitGroup
	for i := range closers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results[i], errs[i] = env.svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "",
				service.LifecycleActionOptions{Reason: "done"})
		}()
	}
	close(start)
	wg.Wait()

	transitions := 0
	for i := range closers {
		require.NoError(t, errs[i], "closer %d", i)
		require.Equal(t, "closed", results[i].Assignment.Status)
		if results[i].Event != nil {
			transitions++
		}
	}
	require.Equal(t, 1, transitions, "exactly one concurrent close may transition")

	state, err := env.svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	closed := 0
	for _, ev := range state.Events {
		if ev.EventType == "closed" {
			closed++
		}
	}
	require.Equal(t, 1, closed)
}
