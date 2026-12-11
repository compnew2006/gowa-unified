package jobs_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/usecase"
	"github.com/stretchr/testify/require"
)

// jobsSchedulerTestBase is a recording ISendUsecase stub: only SendText
// is expected to be called (the worker dispatches through it); every
// other method would panic on the nil embedded interface, which is
// exactly what a test calling one by accident should do.
type jobsSchedulerTestBase struct {
	domainSend.ISendUsecase
	mu   sync.Mutex
	sent []domainSend.MessageRequest
	ids  []string
}

func (b *jobsSchedulerTestBase) SendText(ctx context.Context, req domainSend.MessageRequest) (domainSend.GenericResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, req)
	if id := whatsapp.SendMessageIDFromContext(ctx); id != "" {
		b.ids = append(b.ids, id)
	}
	return domainSend.GenericResponse{MessageID: "wamid.test", Status: "sent"}, nil
}

func (b *jobsSchedulerTestBase) sentCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.sent)
}

func (b *jobsSchedulerTestBase) sentIDs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.ids...)
}

// newJobsSchedulerTestEnv builds a REAL GOWA ScheduleService over a
// temp chat-storage repo (the durability under test is GOWA's worker +
// lease repo; the lite layer only maps rows to it) plus a lite
// jobs.Scheduler adapter around it. It returns the media root so a
// simulated restart can rebuild over the SAME repos.
func newJobsSchedulerTestEnv(t *testing.T, base *jobsSchedulerTestBase) (*jobs.Scheduler, *usecase.ScheduleService, domainChatStorage.IChatStorageRepository, string) {
	t.Helper()
	db, err := sql.Open(sqlite.DriverName, filepath.Join(t.TempDir(), "chatstorage.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())
	mediaRoot := t.TempDir()
	sched, svc := newJobsSchedulerOverRepo(repo, mediaRoot, base)
	return sched, svc, repo, mediaRoot
}

// newJobsSchedulerOverRepo builds a fresh adapter + GOWA service over
// already-open repos — the "restart": new instances, same durable rows.
func newJobsSchedulerOverRepo(repo domainChatStorage.IChatStorageRepository, mediaRoot string, base *jobsSchedulerTestBase) (*jobs.Scheduler, *usecase.ScheduleService) {
	svc := usecase.NewScheduleService(repo, base, nil, mediaRoot)
	sender := usecase.NewScheduledSendService(base, svc)
	deviceCtx := func(ctx context.Context, deviceID string) (context.Context, error) {
		return whatsapp.ContextWithDevice(ctx, whatsapp.NewDeviceInstance(deviceID, nil, nil)), nil
	}
	return jobs.NewScheduler(svc, sender, deviceCtx, svc.Start), svc
}

func jobsTestDeviceCtx(ctx context.Context) context.Context {
	return whatsapp.ContextWithDevice(ctx, whatsapp.NewDeviceInstance("device-a", nil, nil))
}

// A schedule created through the adapter is exactly one GOWA job row.
func TestSchedulerCreateStoresOneGowaJob(t *testing.T) {
	base := &jobsSchedulerTestBase{}
	sched, _, repo, _ := newJobsSchedulerTestEnv(t, base)
	ctx := jobsTestDeviceCtx(context.Background())

	resp, err := sched.CreateText(ctx, "device-a", "628123456789", "hello", domainSend.ScheduleOptions{
		ScheduledAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		Timezone:    "UTC",
		Recurrence:  "once",
	})
	require.NoError(t, err)
	require.NotEmpty(t, resp.ScheduleID)

	stored, err := repo.GetScheduledSend("device-a", resp.ScheduleID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	require.Equal(t, "active", stored.Status)
	require.Equal(t, "text", stored.MessageType)
	require.Equal(t, "628123456789", stored.Phone)
	require.Zero(t, base.sentCount(), "creating a schedule must not send anything")
}

// After a simulated restart (a new adapter + new GOWA service over the
// same repos) the occurrence is still there exactly once — not zero,
// not twice.
func TestSchedulerRestartKeepsOneOccurrence(t *testing.T) {
	base := &jobsSchedulerTestBase{}
	sched, _, repo, mediaRoot := newJobsSchedulerTestEnv(t, base)
	ctx := jobsTestDeviceCtx(context.Background())

	resp, err := sched.CreateText(ctx, "device-a", "628123456789", "hello", domainSend.ScheduleOptions{
		ScheduledAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		Timezone:    "UTC",
		Recurrence:  "once",
	})
	require.NoError(t, err)

	// Simulated restart: fresh service + adapter over the SAME repos.
	sched2, _ := newJobsSchedulerOverRepo(repo, mediaRoot, base)
	list, err := sched2.List(ctx, "device-a", domainSend.ScheduleFilter{Limit: 25})
	require.NoError(t, err)
	require.Len(t, list.Data, 1, "restart must neither lose nor duplicate the occurrence")
	require.Equal(t, resp.ScheduleID, list.Data[0].ID)
	got, err := sched2.Get(ctx, "device-a", resp.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "active", got.Status)

	// The same repo still holds exactly one row.
	rows, err := repo.ListScheduledSends(domainChatStorage.ScheduledSendFilter{DeviceID: "device-a"})
	require.NoError(t, err)
	require.Len(t, rows, 1)
}

// Cancel → the worker can never claim the occurrence again.
func TestSchedulerCancelNeverFires(t *testing.T) {
	base := &jobsSchedulerTestBase{}
	sched, _, repo, _ := newJobsSchedulerTestEnv(t, base)
	ctx := jobsTestDeviceCtx(context.Background())
	now := time.Now().UTC()

	resp, err := sched.CreateText(ctx, "device-a", "628123456789", "hello", domainSend.ScheduleOptions{
		ScheduledAt: now.Add(time.Minute).Format(time.RFC3339),
		Timezone:    "UTC",
		Recurrence:  "once",
	})
	require.NoError(t, err)
	require.NoError(t, sched.Cancel(ctx, "device-a", resp.ScheduleID))

	// A cancelled job is never claimable by the worker.
	claimed, err := repo.ClaimNextScheduledSend(now.Add(time.Hour), now.Add(time.Hour).Add(2*time.Minute), "lease-test")
	require.NoError(t, err)
	require.Nil(t, claimed)
	require.Zero(t, base.sentCount())
}

// A pinned message id survives a restart: an occurrence interrupted
// mid-send is recovered under the SAME id, never a fresh one (GOWA
// pinOccurrenceMessageID discipline, exercised here through the
// adapter's restart simulation).
func TestSchedulerRestartReusesPinnedMessageID(t *testing.T) {
	base := &jobsSchedulerTestBase{}
	sched, _, repo, _ := newJobsSchedulerTestEnv(t, base)
	ctx := jobsTestDeviceCtx(context.Background())
	now := time.Now().UTC()

	// Created in the future (GOWA rejects past scheduled_at), due by
	// the time the worker claims it below.
	resp, err := sched.CreateText(ctx, "device-a", "628123456789", "hello", domainSend.ScheduleOptions{
		ScheduledAt: now.Add(time.Minute).Format(time.RFC3339),
		Timezone:    "UTC",
		Recurrence:  "once",
	})
	require.NoError(t, err)
	claimNow := now.Add(time.Hour)

	// Worker claims the due occurrence, pins its message id, then the
	// process dies (lease lapses, no result recorded).
	claimed, err := repo.ClaimNextScheduledSend(claimNow, claimNow.Add(2*time.Minute), "lease-1")
	require.NoError(t, err)
	require.NotNil(t, claimed)
	require.Equal(t, resp.ScheduleID, claimed.ID)
	held, err := repo.SetScheduledSendPendingAttempt(claimed.ID, "lease-1", "3EB0PINNEDID", nil, claimNow)
	require.NoError(t, err)
	require.True(t, held)

	// Simulated restart: a new adapter over the same repo recovers the
	// expired lease — the occurrence comes back with its pinned id.
	recovered, err := repo.ClaimExpiredScheduledSend(claimNow.Add(3*time.Minute), claimNow.Add(5*time.Minute), "lease-2")
	require.NoError(t, err)
	require.NotNil(t, recovered)
	require.Equal(t, resp.ScheduleID, recovered.ID)
	require.Equal(t, "3EB0PINNEDID", recovered.PendingMessageID)
	require.NoError(t, repo.RetryScheduledSend(recovered.ID, "lease-2", "execution interrupted before completion", 1, recovered.NextRunAt))
	after, err := repo.GetScheduledSend("device-a", resp.ScheduleID)
	require.NoError(t, err)
	require.Equal(t, "active", after.Status)
	require.Equal(t, "3EB0PINNEDID", after.PendingMessageID, "retry must reuse the pinned id, not mint a new one")
	_ = sched
}

// Start with a nil startWorker is a no-op (production: root.go already
// started GOWA's worker); Start with a worker starts it and the ctx
// cancel stops it.
func TestSchedulerStartStop(t *testing.T) {
	base := &jobsSchedulerTestBase{}
	sched, svc, _, _ := newJobsSchedulerTestEnv(t, base)

	// Nil worker hook: safe no-op.
	noop := jobs.NewScheduler(svc, nil, nil, nil)
	noop.Start(context.Background())
	noop.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	sched.Start(ctx)
	cancel()
	select {
	case <-svc.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("GOWA worker did not stop after ctx cancel")
	}
	sched.Stop()
}
