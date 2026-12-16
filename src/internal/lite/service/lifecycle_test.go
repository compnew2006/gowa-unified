package service_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strconv"
	"testing"
	"time"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

var errHardDelete = errors.New("hard delete failure")

// PR12 (lifecycle) service tests — RED first: LifecycleService,
// the migration-010 tables and the store methods do not exist yet.
//
// Behaviour oracle: Gowa-Lite @ 0814ff8,
// server/services/chat-lifecycle-{assign,close,access}.ts,
// server/services/chat-close-rating.ts, server/db/chat-notes.ts,
// server/db/chat-device-states.ts, server/db/analytics-repo.ts.

const (
	lifeDevA  = "1111111111@s.whatsapp.net"
	lifeDevB  = "2222222222@s.whatsapp.net"
	lifeChat1 = "3333333333@s.whatsapp.net"
	lifeChat2 = "4444444444@s.whatsapp.net"
	lifeChat3 = "5555555555@s.whatsapp.net"
)

type fakeChatUsecase struct {
	archived          map[string]bool
	pinned            map[string]bool
	deleted           map[string]bool
	deleteErr         error
	panicNotConnected bool
	deleteCalls       int
	deleteHook        func()
}

func newFakeChatUsecase() *fakeChatUsecase {
	return &fakeChatUsecase{archived: map[string]bool{}, pinned: map[string]bool{}, deleted: map[string]bool{}}
}

func (f *fakeChatUsecase) ArchiveChat(_ context.Context, req domainChat.ArchiveChatRequest) (domainChat.ArchiveChatResponse, error) {
	if f.panicNotConnected {
		// The real GOWA chat usecase panics with ErrNotConnected
		// (utils.MustLogin) when the device has no live client.
		panic(pkgError.ErrNotConnected)
	}
	f.archived[req.ChatJID] = req.Archived
	return domainChat.ArchiveChatResponse{Status: "success", ChatJID: req.ChatJID, Archived: req.Archived}, nil
}

func (f *fakeChatUsecase) PinChat(_ context.Context, req domainChat.PinChatRequest) (domainChat.PinChatResponse, error) {
	if f.panicNotConnected {
		panic(pkgError.ErrNotConnected)
	}
	f.pinned[req.ChatJID] = req.Pinned
	return domainChat.PinChatResponse{Status: "success", ChatJID: req.ChatJID, Pinned: req.Pinned}, nil
}

func (f *fakeChatUsecase) DeleteChat(_ context.Context, req domainChat.DeleteChatRequest) error {
	f.deleteCalls++
	if f.deleteHook != nil {
		f.deleteHook()
	}
	if f.panicNotConnected {
		panic(pkgError.ErrNotConnected)
	}
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted[req.ChatJID] = true
	return nil
}

type lifeEnv struct {
	st       *store.Store
	devices  *service.DeviceService
	gateways *service.GatewayService
	svc      *service.LifecycleService
	chats    *fakeChatUsecase
	ctxA     context.Context
	ctxB     context.Context
	tenantA  *store.Tenant
	tenantB  *store.Tenant
	adminA   *store.SessionUser
	agentA1  *store.SessionUser
	agentA2  *store.SessionUser
	adminB   *store.SessionUser
}

func newLifeEnv(t *testing.T) *lifeEnv {
	t.Helper()
	st := openTestStore(t)
	ctx := context.Background()
	tenants := service.NewTenantService(st)
	gateways := service.NewGatewayService(st)
	fake := newFakeDeviceUsecase()
	devices := service.NewDeviceService(st, tenants, fake, gateways)

	plan := mustPlan(t, st, 0, 0, 0)
	tenantA, adminA, err := tenants.CreateTenantWithAdmin(ctx, "Life A", plan.ID, nil, "life-admin-a", "pw123456", "Life Admin A")
	require.NoError(t, err)
	tenantB, adminB, err := tenants.CreateTenantWithAdmin(ctx, "Life B", plan.ID, nil, "life-admin-b", "pw123456", "Life Admin B")
	require.NoError(t, err)

	devA, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-a"})
	require.NoError(t, err)
	fake.setLoggedIn(devA.ID, lifeDevA, "1111111111")
	devB, err := fake.AddDevice(ctx, domainDevice.AddRequest{DeviceID: "main-b"})
	require.NoError(t, err)
	fake.setLoggedIn(devB.ID, lifeDevB, "2222222222")
	require.NoError(t, st.MapDevice(ctx, lifeDevA, tenantA.ID, "Line A"))
	require.NoError(t, st.MapDevice(ctx, lifeDevB, tenantB.ID, "Line B"))

	agentA1 := lifeAgent(t, st, tenantA.ID, "life-agent-1")
	agentA2 := lifeAgent(t, st, tenantA.ID, "life-agent-2")

	chats := newFakeChatUsecase()
	svc := service.NewLifecycleService(st, devices, chats,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)
	return &lifeEnv{
		st: st, devices: devices, gateways: gateways, svc: svc, chats: chats,
		ctxA:    service.WithTenant(ctx, tenantA.ID, false),
		ctxB:    service.WithTenant(ctx, tenantB.ID, false),
		tenantA: tenantA, tenantB: tenantB,
		adminA:  lifeSessionUser(t, st, adminA),
		agentA1: agentA1, agentA2: agentA2,
		adminB: lifeSessionUser(t, st, adminB),
	}
}

func lifeAgent(t *testing.T, st *store.Store, tenantID, username string) *store.SessionUser {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte("agentpass"), bcrypt.MinCost)
	require.NoError(t, err)
	u, err := st.CreateUser(context.Background(), &store.User{
		TenantID: &tenantID, Username: username, DisplayName: username,
		Role: "agent", PasswordHash: string(hash), IsActive: true,
	})
	require.NoError(t, err)
	return lifeSessionUser(t, st, u)
}

func lifeSessionUser(t *testing.T, st *store.Store, u *store.User) *store.SessionUser {
	t.Helper()
	su, err := st.SessionUserForUser(context.Background(), u)
	require.NoError(t, err)
	return su
}

func TestLifecycleCloseRevokesAccess(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Agent 1 claims the chat → they can see its content.
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	notes, err := svc.ListNotes(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.False(t, notes.ContentRedacted)

	// Admin closes → the assignment is closed, nobody assigned.
	closed, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{Reason: "done"})
	require.NoError(t, err)
	require.Equal(t, "closed", closed.Assignment.Status)
	require.Nil(t, closed.Assignment.AssignedUserID)
	require.NotNil(t, closed.Event)
	require.Equal(t, "closed", closed.Event.EventType)

	// The assigned agent loses access (Lite: reason 'closed'):
	// notes are redacted, not an error.
	notes, err = svc.ListNotes(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.True(t, notes.ContentRedacted)
	require.Equal(t, "closed", notes.RedactionReason)
	require.Empty(t, notes.Notes)

	// A supervisor still sees the chat.
	notes, err = svc.ListNotes(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.False(t, notes.ContentRedacted)
}

func TestLifecycleReopenRestoresAccess(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	// Reopen without claim → pending: the agent still cannot see it.
	reopened, err := svc.ReopenChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.Equal(t, "pending", reopened.Assignment.Status)
	notes, err := svc.ListNotes(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.True(t, notes.ContentRedacted)
	require.Equal(t, "pending", notes.RedactionReason)

	// Reopen with assign-to-self → open, assigned to the agent again.
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	reopened, err = svc.ReopenChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{AssignToSelf: true})
	require.NoError(t, err)
	require.Equal(t, "open", reopened.Assignment.Status)
	require.NotNil(t, reopened.Assignment.AssignedUserID)
	require.Equal(t, env.agentA1.User.ID, *reopened.Assignment.AssignedUserID)
	notes, err = svc.ListNotes(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.False(t, notes.ContentRedacted)
}

func TestLifecycleAssignReleaseAccess(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Assign to agent 2: agent 1 sees 'assigned_other', agent 2 sees it.
	target := env.agentA2.User.ID
	assigned, err := svc.AssignChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", &target, service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.Equal(t, "open", assigned.Assignment.Status)
	notes, err := svc.ListNotes(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.True(t, notes.ContentRedacted)
	require.Equal(t, "assigned_other", notes.RedactionReason)
	notes, err = svc.ListNotes(env.ctxA, env.agentA2, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.False(t, notes.ContentRedacted)

	// A non-supervisor cannot close another agent's chat.
	_, err = svc.CloseChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrForbidden)

	// Release → pending: nobody sees it (except a supervisor).
	released, err := svc.ReleaseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.Equal(t, "pending", released.Assignment.Status)
	notes, err = svc.ListNotes(env.ctxA, env.agentA2, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.True(t, notes.ContentRedacted)
	require.Equal(t, "pending", notes.RedactionReason)

	// Claiming a closed chat is a 409 (Lite: CHAT_CLOSED).
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrChatClosed)
}

func TestLifecycleGetRedactsEventNotes(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{Reason: "secret reason"})
	require.NoError(t, err)

	// The agent sees the events but their notes are blanked (Lite:
	// lifecycle GET maps note to '' when access is denied).
	state, err := svc.GetLifecycle(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.True(t, state.ContentRedacted)
	require.NotEmpty(t, state.Events)
	for _, ev := range state.Events {
		require.Equal(t, "", ev.Note)
	}
	// The supervisor sees the real notes.
	state, err = svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.False(t, state.ContentRedacted)
	require.Equal(t, "closed", state.Events[len(state.Events)-1].EventType)
	require.Equal(t, "secret reason", state.Events[len(state.Events)-1].Note)
}

func TestNotesCRUD(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Lite: an agent cannot write a note on a pending chat
	// (requireInboxChatAccess → redacted), so claim it first.
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	created, err := svc.CreateNote(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", "first note", false)
	require.NoError(t, err)
	require.NotZero(t, created.ID)
	require.Equal(t, "first note", created.Content)
	require.Equal(t, env.agentA1.User.ID, created.CreatedByID)

	list, err := svc.ListNotes(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.False(t, list.ContentRedacted)
	require.Len(t, list.Notes, 1)

	// Content edit → history row (editor + before/after).
	content := "edited note"
	updated, err := svc.UpdateNote(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", created.ID, &content, nil)
	require.NoError(t, err)
	require.Equal(t, "edited note", updated.Content)
	hist, err := svc.ListNoteHistory(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", created.ID)
	require.NoError(t, err)
	require.Len(t, hist.History, 1)
	require.Equal(t, "first note", hist.History[0].PreviousContent)
	require.Equal(t, "edited note", hist.History[0].NewContent)
	require.Equal(t, env.agentA1.User.ID, hist.History[0].EditedByID)

	// Pin-only toggle records NO history row (Lite P2-7).
	pinned := true
	_, err = svc.UpdateNote(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", created.ID, nil, &pinned)
	require.NoError(t, err)
	hist, err = svc.ListNoteHistory(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", created.ID)
	require.NoError(t, err)
	require.Len(t, hist.History, 1)

	// Another agent may not edit content they did not write (Lite:
	// only the author, unless notes:delete moderator).
	other := "hijack"
	_, err = svc.UpdateNote(env.ctxA, env.agentA2, lifeDevA, lifeChat1, "", created.ID, &other, nil)
	require.ErrorIs(t, err, service.ErrForbidden)
	// ... but may not delete it either.
	require.ErrorIs(t, svc.DeleteNote(env.ctxA, env.agentA2, lifeDevA, lifeChat1, "", created.ID), service.ErrForbidden)

	require.NoError(t, svc.DeleteNote(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", created.ID))
	list, err = svc.ListNotes(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Empty(t, list.Notes)

	// Validation: empty content is a 400.
	_, err = svc.CreateNote(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", "   ", false)
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
}

func TestRatingsRecordedOnce(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	now := time.Now()

	// PR15: a close queues a rating only when the close-rating
	// setting is enabled (Lite queueChatCloseRating) — enable it
	// first, or the closes below queue nothing.
	enableCloseRating(t, env)

	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	closed, err := svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	require.True(t, closed.RatingQueued)

	// First rating records; the second for the same close is a
	// duplicate and creates no second row (Lite idempotency).
	outcome, err := svc.RecordRating(env.ctxA, lifeDevA, lifeChat1, "", 5, "wamid.1", now)
	require.NoError(t, err)
	require.Equal(t, "recorded", outcome)
	outcome, err = svc.RecordRating(env.ctxA, lifeDevA, lifeChat1, "", 4, "wamid.2", now)
	require.NoError(t, err)
	require.Equal(t, "duplicate", outcome)

	mine, err := svc.GetMyRatings(env.ctxA, env.agentA1)
	require.NoError(t, err)
	require.Equal(t, 1, mine.Count)
	require.InDelta(t, 5.0, mine.Average, 0.001)
	require.Len(t, mine.Recent, 1)
	require.Equal(t, 5, mine.Recent[0].Score)

	// Per-user + all-users reads agree, tenant-scoped.
	one, err := svc.GetUserRatings(env.ctxA, env.agentA1.User.ID)
	require.NoError(t, err)
	require.Equal(t, 1, one.Count)
	all, err := svc.ListUsersRatings(env.ctxA)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, env.agentA1.User.ID, all[0].UserID)

	// A reopen expires the queued rating: a later record is refused.
	_, err = svc.ReopenChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	outcome, err = svc.RecordRating(env.ctxA, lifeDevA, lifeChat1, "", 3, "wamid.3", now)
	require.NoError(t, err)
	require.Equal(t, "recorded", outcome)
	// After the reopen the chat has no assignee, so Lite's rule
	// (assignedUserId ?? closedById) rates the closer — adminA, not
	// agentA1. Agent A1 still has 1; adminA now has 1 too.
	mine, err = svc.GetMyRatings(env.ctxA, env.agentA1)
	require.NoError(t, err)
	require.Equal(t, 1, mine.Count)
	adminMine, err := svc.GetMyRatings(env.ctxA, env.adminA)
	require.NoError(t, err)
	require.Equal(t, 1, adminMine.Count)
	require.InDelta(t, 3.0, adminMine.Average, 0.001)
	all2, err := svc.ListUsersRatings(env.ctxA)
	require.NoError(t, err)
	require.Len(t, all2, 2)
}

func TestLifecycleCrossTenant404(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Tenant A claims the chat, then creates a note on its own device.
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.CreateNote(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", "tenant A secret", false)
	require.NoError(t, err)

	// Tenant B's admin cannot reach tenant A's device at all (404).
	_, err = svc.ListNotes(env.ctxB, env.adminB, lifeDevA, lifeChat1, "")
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = svc.CreateNote(env.ctxB, env.adminB, lifeDevA, lifeChat1, "", "leak", false)
	require.ErrorIs(t, err, store.ErrNotFound)

	// Tenant A's rating is invisible to tenant B (404, never a leak).
	// (The chat is already claimed by agent A1 above.)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.RecordRating(env.ctxA, lifeDevA, lifeChat1, "", 5, "wamid.9", time.Now())
	require.NoError(t, err)
	_, err = svc.GetUserRatings(env.ctxB, env.agentA1.User.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	allB, err := svc.ListUsersRatings(env.ctxB)
	require.NoError(t, err)
	require.Empty(t, allB)
}

func TestChatDeletedTombstone(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.CreateNote(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", "will be deleted", false)
	require.NoError(t, err)

	delRes, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "")
	require.NoError(t, err)
	require.NotZero(t, delRes.DeletedAtMs)
	require.Equal(t, "deleted", delRes.LocalState)
	// Upstream v10.5: the delete also synced to WhatsApp.
	require.True(t, env.chats.deleted[lifeChat1])

	// The chat's rows are gone: notes, assignment, events.
	state, err := svc.GetLifecycle(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.Equal(t, "pending", state.Assignment.Status)
	require.Empty(t, state.Events)

	// New writes on the deleted chat 404 CHAT_DELETED (Lite: the
	// tombstone guard, before any write, so nothing resurrects).
	_, err = svc.CreateNote(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", "resurrect?", false)
	require.ErrorIs(t, err, service.ErrChatDeleted)
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrChatDeleted)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrChatDeleted)

	// A second delete re-stamps the tombstone (Lite: re-stamp).
	delRes2, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "")
	require.NoError(t, err)
	require.GreaterOrEqual(t, delRes2.DeletedAtMs, delRes.DeletedAtMs)
}

func TestChatStateArchivePinBlockClear(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	archived, err := svc.SetArchive(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", true)
	require.NoError(t, err)
	require.True(t, archived.Archived)
	require.NotNil(t, archived.ArchivedOverride)
	require.True(t, *archived.ArchivedOverride)
	require.True(t, env.chats.archived[lifeChat1])
	require.True(t, archived.SyncedRemote)

	pinned, err := svc.SetPin(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", true)
	require.NoError(t, err)
	require.True(t, pinned.IsPinned)
	require.NotZero(t, pinned.PinnedAtMs)
	require.True(t, env.chats.pinned[lifeChat1])

	blocked, err := svc.SetBlock(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", true)
	require.NoError(t, err)
	require.True(t, blocked.IsBlocked)
	require.NotZero(t, blocked.BlockedAtMs)
	// Block is local-only (Lite: no remote sync on block).
	require.False(t, env.chats.archived[lifeChat1+"-block"])

	clearedMs, deleted, err := svc.ClearChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "")
	require.NoError(t, err)
	require.NotZero(t, clearedMs)
	require.Zero(t, deleted)
}

// A device with no live client must not fail the archive: Lite's
// trySyncRemoteChatState treats "not logged in" as synced=false and
// the local write still applies. The real GOWA chat usecase panics
// with ErrNotConnected (utils.MustLogin) in that state; the service
// recovers that panic into synced_remote=false instead of letting
// Fiber's Recovery middleware turn it into a 401.
func TestChatStateArchiveNotConnectedAppliesLocally(t *testing.T) {
	env := newLifeEnv(t)
	offline := newFakeChatUsecase()
	offline.panicNotConnected = true
	svc := service.NewLifecycleService(env.st, env.devices, offline,
		func(ctx context.Context, _ string) (context.Context, error) { return ctx, nil }, nil)

	archived, err := svc.SetArchive(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", true)
	require.NoError(t, err)
	require.True(t, archived.Archived)
	require.False(t, archived.SyncedRemote)
	require.NotContains(t, offline.archived, lifeChat1)

	pinned, err := svc.SetPin(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", true)
	require.NoError(t, err)
	require.True(t, pinned.IsPinned)
	require.False(t, pinned.SyncedRemote)
}

func TestBulkLifecycle(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	res, err := svc.BulkLifecycle(env.ctxA, env.adminA, []service.BulkLifecycleItem{
		{DeviceID: lifeDevA, ChatJID: lifeChat1},
		{DeviceID: lifeDevA, ChatJID: lifeChat2},
		{DeviceID: lifeDevA, ChatJID: "120363000000000000@g.us"},
	}, "close", nil, "", "bulk done")
	require.NoError(t, err)
	require.Len(t, res.Succeeded, 2)
	require.Len(t, res.Failed, 1)
	require.Equal(t, "UNSUPPORTED_CHAT_TYPE", res.Failed[0].Code)

	// Unknown action is a 400.
	_, err = svc.BulkLifecycle(env.ctxA, env.adminA, []service.BulkLifecycleItem{{DeviceID: lifeDevA, ChatJID: lifeChat1}}, "explode", nil, "", "")
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
}

// L-07 review blocker: a bulk item failing with a raw internal error
// (INTERNAL_ERROR) must report the generic message, with the detail
// logged server-side — the per-item Message used to be err.Error()
// verbatim. Mapped failures keep their intentional message.
func TestBulkLifecycleInternalFailureIsGenericAndLogged(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(prev)

	// Mapped failure: code + message unchanged, nothing logged.
	res, err := svc.BulkLifecycle(env.ctxA, env.adminA, []service.BulkLifecycleItem{
		{DeviceID: lifeDevA, ChatJID: "120363000000000000@g.us"},
	}, "close", nil, "", "")
	require.NoError(t, err)
	require.Len(t, res.Failed, 1)
	require.Equal(t, "UNSUPPORTED_CHAT_TYPE", res.Failed[0].Code)
	require.Equal(t, service.ErrUnsupportedChatType.Error(), res.Failed[0].Message)
	require.Empty(t, logBuf.String())

	// Raw internal failure: closing the store makes the per-item
	// device resolution fail with a raw driver error.
	require.NoError(t, env.st.Close())
	res, err = svc.BulkLifecycle(env.ctxA, env.adminA, []service.BulkLifecycleItem{
		{DeviceID: lifeDevA, ChatJID: lifeChat1},
	}, "close", nil, "", "")
	require.NoError(t, err)
	require.Len(t, res.Failed, 1)
	require.Equal(t, "INTERNAL_ERROR", res.Failed[0].Code)
	require.Equal(t, "حدث خطأ داخلي في الخادم", res.Failed[0].Message)
	require.NotContains(t, res.Failed[0].Message, "database is closed")

	// The raw detail is preserved in the server log.
	require.Contains(t, logBuf.String(), "database is closed")
}

func TestAssignableAgents(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Lite listAssignableAgents includes admins (they hold
	// chats:read) — 3 rows here, not 2.
	agents, err := svc.ListAssignableAgents(env.ctxA, env.adminA, lifeDevA, "")
	require.NoError(t, err)
	require.Len(t, agents, 3)
	// Fewest open chats first; all start at 0, so display-name order.
	require.Equal(t, env.adminA.User.ID, agents[0].ID)
	require.Equal(t, env.agentA1.User.ID, agents[1].ID)

	// After agent 1 claims a chat, they sort last with count 1.
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	agents, err = svc.ListAssignableAgents(env.ctxA, env.adminA, lifeDevA, "")
	require.NoError(t, err)
	require.Equal(t, env.agentA1.User.ID, agents[2].ID)
	require.Equal(t, 1, agents[2].OpenChatCount)
}

func TestLifecycleValidation(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	// Groups / channels / status are not lifecycle chats (Lite:
	// UNSUPPORTED_CHAT_TYPE, 400).
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, "120363000000000000@g.us", "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrUnsupportedChatType)
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, "status@broadcast", "", service.LifecycleActionOptions{})
	require.ErrorIs(t, err, service.ErrUnsupportedChatType)
	// Empty device / chat is a 400.
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, "", lifeChat1, "", service.LifecycleActionOptions{})
	var valErr *service.ValidationError
	require.ErrorAs(t, err, &valErr)
}

func TestAnalyticsDG1Wiring(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	analytics := service.NewAnalyticsService(env.st)
	now := time.Now()

	// One open chat (agent 1), one waiting (pending, claimed then
	// released), one closed today.
	_, err := svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.ReleaseChat(env.ctxA, env.agentA1, lifeDevA, lifeChat2, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
	_, err = svc.CloseChat(env.ctxA, env.adminA, lifeDevA, lifeChat3, "", service.LifecycleActionOptions{})
	require.NoError(t, err)

	ov, err := analytics.Overview(env.ctxA, env.adminA, now)
	require.NoError(t, err)
	require.Equal(t, 1, ov.OpenChats)
	require.Equal(t, 1, ov.WaitingChats)
	require.Equal(t, 1, ov.ClosedToday)

	rows, err := analytics.Agents(env.ctxA, env.adminA, now)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	byID := map[int64]service.AgentAnalyticsRow{}
	for _, r := range rows {
		byID[r.UserID] = r
	}
	require.Equal(t, 1, byID[env.agentA1.User.ID].AssignedNow)
	require.Equal(t, 0, byID[env.agentA1.User.ID].ClosedToday)
	require.Equal(t, 0, byID[env.agentA2.User.ID].AssignedNow)
}

// Upstream v10.5 chat-delete sync: not-connected device still
// applies the local delete (archive/pin transient rule); a hard
// gateway error aborts before the tombstone.
func TestChatDeleteSyncTransientAndHardError(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc

	env.chats.panicNotConnected = true
	delRes, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", "op-u1")
	require.NoError(t, err)
	require.NotZero(t, delRes.DeletedAtMs)
	require.Equal(t, "deleted", delRes.LocalState)
	// Declared per-side state: local deleted, WhatsApp unconfirmed.
	require.Equal(t, "unconfirmed", delRes.WhatsAppState)
	env.chats.panicNotConnected = false
	require.False(t, env.chats.deleted[lifeChat2])

	env.chats.deleteErr = pkgError.ErrNotLoggedIn
	_, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat3, "", "op-test")
	require.NoError(t, err) // not-logged-in = not-synced, local applies

	env.chats.deleteErr = errHardDelete
	hardRes, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "")
	require.ErrorIs(t, err, errHardDelete)
	require.Equal(t, "not_deleted", hardRes.LocalState)
	require.Equal(t, "failed", hardRes.WhatsAppState)

	// Marker from an earlier WhatsApp-confirmed attempt: retry is
	// local-only, no blind WhatsApp re-delete (hard error armed).
	require.NoError(t, env.st.SetSetting(context.Background(), env.tenantA.ID,
		"chat_delete_wa_confirmed::"+lifeDevA+":"+lifeChat3,
		"confirmed:op-test:"+strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)))
	retryRes, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat3, "", "op-test")
	require.NoError(t, err)
	require.Equal(t, "confirmed", retryRes.WhatsAppState)
	require.Equal(t, "deleted", retryRes.LocalState)
	// Unconfirmed marker (lifeChat2): immediate retry re-declares
	// unconfirmed without resending to WhatsApp (hard error armed).
	unconfRes, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", "op-u1")
	require.NoError(t, err)
	require.Equal(t, "unconfirmed", unconfRes.WhatsAppState)
	require.Equal(t, "deleted", unconfRes.LocalState)

	// Stale expired confirmation never counts for a new delete:
	// fresh sync is attempted (hard error surfaces), not confirmed.
	require.NoError(t, env.st.SetSetting(context.Background(), env.tenantA.ID,
		"chat_delete_wa_confirmed::"+lifeDevA+":"+lifeChat1,
		"confirmed:op-old:"+strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)))
	staleRes, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "")
	require.ErrorIs(t, err, errHardDelete)
	require.Equal(t, "failed", staleRes.WhatsAppState)
	env.chats.deleteErr = nil
	// No tombstone was written: writes still work.
	_, err = svc.ClaimChat(env.ctxA, env.agentA1, lifeDevA, lifeChat1, "", service.LifecycleActionOptions{})
	require.NoError(t, err)
}

// Instinct #233: opID compared on retry, atomic claim, marker-save
// failure fails closed.
func TestChatDeleteClaimOpBinding(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	ctx := context.Background()
	key2 := "chat_delete_wa_confirmed::" + lifeDevA + ":" + lifeChat2

	// New operation inside the window does NOT inherit the old
	// unconfirmed state: it syncs fresh (gateway called).
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID, key2,
		"unconfirmed:op-old:"+strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)))
	env.chats.deleteCalls = 0
	res, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", "op-new")
	require.NoError(t, err)
	require.Equal(t, "confirmed", res.WhatsAppState)
	require.Equal(t, 1, env.chats.deleteCalls)

	// Concurrent operation holding the claim: second request
	// deletes nothing, declares unconfirmed/not_deleted.
	key3 := "chat_delete_wa_confirmed::" + lifeDevA + ":" + lifeChat3
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID, key3,
		"inflight:op-holder:"+strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)))
	env.chats.deleteCalls = 0
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat3, "", "op-second")
	require.ErrorIs(t, err, service.ErrChatDeleteInProgress)
	require.Equal(t, "unconfirmed", res.WhatsAppState)
	require.Equal(t, "not_deleted", res.LocalState)
	require.Equal(t, 0, env.chats.deleteCalls)

	// Marker-save failure (marker replaced during WhatsApp sync):
	// fail closed — declared WhatsApp state, local NOT deleted.
	env.chats.deleteHook = func() {
		_ = env.st.SetSetting(ctx, env.tenantA.ID,
			"chat_delete_wa_confirmed::"+lifeDevA+":"+lifeChat1,
			"inflight:op-other:"+strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10))
	}
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-savefail")
	require.Error(t, err)
	require.Equal(t, "confirmed", res.WhatsAppState)
	require.Equal(t, "not_deleted", res.LocalState)
	env.chats.deleteHook = nil
	_, err = env.st.GetDeletedChat(ctx, env.tenantA.ID, "", lifeDevA, lifeChat1)
	require.Error(t, err) // no tombstone written
}

// Instinct #236: lost response retry (same opID) re-declares
// without re-deleting; expired marker reconciles via tombstone.
func TestChatDeleteLostResponseAndExpiryReconcile(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	ctx := context.Background()

	res, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-lost")
	require.NoError(t, err)
	require.Equal(t, "confirmed", res.WhatsAppState)
	require.Equal(t, 1, env.chats.deleteCalls)
	// Response lost; UI retries with the same Idempotency-Key.
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-lost")
	require.NoError(t, err)
	require.Equal(t, "confirmed", res.WhatsAppState)
	require.Equal(t, "deleted", res.LocalState)
	require.Equal(t, 1, env.chats.deleteCalls) // no blind re-delete
	// Marker lifecycle: retained after local delete (not cleared
	// before the reply), still bound to this operation.
	marker, ok, err := env.st.GetSetting(ctx, env.tenantA.ID,
		"chat_delete_wa_confirmed::"+lifeDevA+":"+lifeChat1)
	require.NoError(t, err)
	require.True(t, ok, "marker must survive local delete")
	require.Contains(t, marker, "confirmed:op-lost:")

	// Expired marker + tombstone + no new inbound: reconcile,
	// declare unconfirmed/deleted, zero gateway calls.
	key1 := "chat_delete_wa_confirmed::" + lifeDevA + ":" + lifeChat1
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID, key1,
		"confirmed:op-lost:"+strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)))
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-after-expiry")
	require.NoError(t, err)
	require.Equal(t, "unconfirmed", res.WhatsAppState)
	require.Equal(t, "deleted", res.LocalState)
	require.Equal(t, 1, env.chats.deleteCalls)

	// New inbound after tombstone + expired marker: chat active
	// again, fresh WhatsApp sync is legitimate.
	_, err = env.st.UpsertCachedMessages(ctx, env.tenantA.ID,
		[]store.CachedMessage{{
			DeviceID: lifeDevA, ChatJID: lifeChat1, ID: "inbound-after-delete",
			SenderJID: lifeChat1, Content: "رجعت",
			Timestamp:   time.Now().UTC().Format(time.RFC3339),
			TimestampMs: time.Now().Add(time.Hour).UnixMilli(),
		}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID, key1,
		"unconfirmed:op-after-expiry:"+strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)))
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-fresh")
	require.NoError(t, err)
	require.Equal(t, "confirmed", res.WhatsAppState)
	require.Equal(t, 2, env.chats.deleteCalls)
}

// Instinct #240: local-delete replay + crash-before-save.
func TestChatDeleteLocalReplayAndCrashBeforeSave(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	ctx := context.Background()

	res, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-replay")
	require.NoError(t, err)
	firstDeleted := res.DeletedAtMs
	require.Equal(t, 1, env.chats.deleteCalls)
	// Replay: same tombstone time, no local re-delete, no gateway.
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-replay")
	require.NoError(t, err)
	require.Equal(t, firstDeleted, res.DeletedAtMs)
	require.Equal(t, 1, env.chats.deleteCalls)

	// Crash-before-save: expired inflight marker (WhatsApp may
	// have deleted, marker never finalized) -> unconfirmed,
	// local finished, ZERO gateway re-delete.
	key2 := "chat_delete_wa_confirmed::" + lifeDevA + ":" + lifeChat2
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID, key2,
		"inflight:op-crash:"+strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)))
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", "op-crash")
	require.NoError(t, err)
	require.Equal(t, "unconfirmed", res.WhatsAppState)
	require.Equal(t, "deleted", res.LocalState)
	require.Equal(t, 1, env.chats.deleteCalls)
	marker, ok, err := env.st.GetSetting(ctx, env.tenantA.ID, key2)
	require.NoError(t, err)
	require.True(t, ok)
	require.Contains(t, marker, "unconfirmed:op-crash:")
}

// Instinct 71016: same-key replay AFTER a new message arrived must
// return the stored result — no local re-delete, tombstone not
// restamped, new message survives, no WhatsApp re-delete. But a
// same-op retry whose local delete never landed (tombstone older
// than the operation) must still finish locally.
func TestChatDeleteReplayAfterNewMessage(t *testing.T) {
	env := newLifeEnv(t)
	svc := env.svc
	ctx := context.Background()

	res, err := svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-replay-new")
	require.NoError(t, err)
	firstDeleted := res.DeletedAtMs
	require.Equal(t, 1, env.chats.deleteCalls)

	// New inbound arrives after the delete; response to the
	// original request was lost, UI retries with the same key.
	_, err = env.st.UpsertCachedMessages(ctx, env.tenantA.ID,
		[]store.CachedMessage{{
			DeviceID: lifeDevA, ChatJID: lifeChat1, ID: "inbound-after-delete-replay",
			SenderJID: lifeChat1, Content: "جديدة",
			Timestamp:   time.Now().UTC().Format(time.RFC3339),
			TimestampMs: time.Now().Add(time.Hour).UnixMilli(),
		}}, store.UpsertCachedOptions{})
	require.NoError(t, err)

	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat1, "", "op-replay-new")
	require.NoError(t, err)
	require.Equal(t, "confirmed", res.WhatsAppState)
	require.Equal(t, "deleted", res.LocalState)
	require.Equal(t, firstDeleted, res.DeletedAtMs) // not restamped
	require.Equal(t, 1, env.chats.deleteCalls)      // no WA re-delete
	msgs, err := env.st.ListCachedMessagesByIDs(ctx, env.tenantA.ID, "", lifeDevA, lifeChat1,
		[]string{"inbound-after-delete-replay"})
	require.NoError(t, err)
	require.Len(t, msgs, 1) // new message survives the replay

	// Local delete never landed for this operation (marker
	// finalized now, tombstone is from an older delete): retry
	// finishes locally, still without a WhatsApp call.
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", "op-old")
	require.NoError(t, err)
	require.Equal(t, 2, env.chats.deleteCalls)
	_, err = env.st.UpsertCachedMessages(ctx, env.tenantA.ID,
		[]store.CachedMessage{{
			DeviceID: lifeDevA, ChatJID: lifeChat2, ID: "inbound-before-retry",
			SenderJID: lifeChat2, Content: "قبل الإعادة",
			Timestamp:   time.Now().UTC().Format(time.RFC3339),
			TimestampMs: time.Now().Add(time.Hour).UnixMilli(),
		}}, store.UpsertCachedOptions{})
	require.NoError(t, err)
	// Simulate op-retry: WhatsApp confirmed + marker saved, then
	// local delete failed — marker finalize is after the tombstone.
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID,
		"chat_delete_wa_confirmed::"+lifeDevA+":"+lifeChat2,
		"confirmed:op-retry:"+strconv.FormatInt(time.Now().Add(24*time.Hour+5*time.Second).UnixMilli(), 10)))
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat2, "", "op-retry")
	require.NoError(t, err)
	require.Equal(t, "deleted", res.LocalState)
	require.Equal(t, 2, env.chats.deleteCalls)
	msgs, err = env.st.ListCachedMessagesByIDs(ctx, env.tenantA.ID, "", lifeDevA, lifeChat2,
		[]string{"inbound-before-retry"})
	require.NoError(t, err)
	require.Empty(t, msgs) // finishing the operation wiped it

	// Concurrent same-key request while claim is inflight: nothing
	// deleted, no gateway call.
	require.NoError(t, env.st.SetSetting(ctx, env.tenantA.ID,
		"chat_delete_wa_confirmed::"+lifeDevA+":"+lifeChat3,
		"inflight:op-concurrent:"+strconv.FormatInt(time.Now().Add(time.Hour).UnixMilli(), 10)))
	res, err = svc.DeleteChat(env.ctxA, env.adminA, lifeDevA, lifeChat3, "", "op-concurrent")
	require.ErrorIs(t, err, service.ErrChatDeleteInProgress)
	require.Equal(t, "not_deleted", res.LocalState)
	require.Equal(t, 2, env.chats.deleteCalls)
}
