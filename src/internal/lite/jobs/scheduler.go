package jobs

// Scheduler adapter (PR7): the Lite durable schedule worker is GOWA's
// worker, not a copy of it. The lite layer only maps Lite schedule rows
// to GOWA scheduled sends.
//
// # GOWA schedule usecase inventory (Step 1)
//
// Source: src/usecase/schedule.go + src/domains/send/schedule.go +
// src/validations/schedule_validation.go (base main@b4b9526).
//
//   - Owner: usecase.ScheduleService, built in cmd/root.go as
//     NewScheduleService(chatStorageRepo, baseSendUsecase, dm,
//     config.PathStorages) and exposed as domainSend.IScheduleUsecase.
//     Its rows (ScheduledSend) live in GOWA's chat storage
//     (whatsapp.db), NOT in the Lite DB.
//   - Create: Create(ctx, messageType, phone, summary, options,
//     request, assets) validates with validations.ParseScheduleOptions
//     (RFC3339 scheduled_at in the future, IANA timezone required,
//     recurrence once/daily/weekly/monthly, weekly needs weekdays,
//     monthly needs day_of_month 1-31, end_at after scheduled_at) and
//     validateScheduledPayload, persists media under
//     <mediaRoot>/scheduled/<jobID>/, stores the row status=active.
//     The device comes from the ctx (whatsapp.DeviceFromContext →
//     instance.ID(), the storage identity, spec D7).
//   - Creation entry point: the decorator
//     usecase.NewScheduledSendService(base, scheduler) — every Send*
//     branches on req.IsScheduled() and calls scheduler.Create with
//     the message type + asset. This is the ONLY public path for a
//     media schedule: scheduledAssetInput is unexported, so no caller
//     outside usecase can build one.
//   - Read/control surface: domainSend.IScheduleUsecase — List, Get,
//     Pause, Resume, Cancel. There is NO update/PATCH: a reschedule
//     is recreate-then-cancel at the caller (Lite's PATCH-first
//     attempt would 404/405 against GOWA and fall back the same way).
//   - Worker: Start(ctx) (sync.Once) garbage-collects orphan asset
//     dirs, then ticks every 5s: processDue runs recoverInterrupted
//     first, then claims due jobs in a loop. processJob checks end_at,
//     then requires the device online (offline → RetryScheduledSend
//     +30s at NO attempt cost), then delivers under a detached 2-min
//     ctx. The worker dispatches through the UNDECORATED base usecase,
//     never the decorator.
//   - Leases (the exactly-once-per-occurrence discipline):
//     ClaimNextScheduledSend atomically leases the earliest due active
//     job (2-min lease); ClaimExpiredScheduledSend reclaims lapsed
//     leases; SetScheduledSendPendingAttempt pins pending_message_id
//     (+ pending_poll_secret for polls) BEFORE the first dispatch, and
//     every retry reuses it (pinOccurrenceMessageID) — a retry after a
//     lost acknowledgment never mints a fresh message identity.
//     RetryScheduledSend requeues with backoff (15s << attempts, cap
//     5m); CompleteScheduledSend records the result and the next run
//     for recurring jobs; FailScheduledSend is terminal;
//     skipOccurrence moves a recurring job to its next slot with a
//     fresh attempt budget. Status changes are CAS on the from-status
//     set, so a running job can never be paused into a duplicate send.
//   - recoverInterrupted: an occurrence whose lease lapsed (crash, or
//     a send that outlived it) returns to the queue UNDER ITS PINNED
//     ID, same slot, same occurrence count (attempts +1 when pinned);
//     legacy-unknown attempts or max attempts (10) are skipped/failed.
//     No exactly-once delivery is promised — only one identity per
//     occurrence.
//   - Resume: an overdue once-job resumes immediately; a recurring job
//     resumes at its next slot (the missed one is not sent).
//
// # Reuse plan (this adapter)
//
//   - Create (text + media) goes through the DECORATED send usecase
//     (ISendUsecase with ScheduleOptions set) — the same path the
//     GOWA REST surface uses, validation + asset persistence included.
//   - List/Get/Pause/Resume/Cancel delegate to IScheduleUsecase with
//     a device ctx built by the injected deviceCtx func.
//   - The worker itself is started by cmd/root.go at boot
//     (scheduleService.Start, before the server listens); this
//     adapter does NOT start a second worker. Start(ctx) only calls
//     the injected startWorker hook when one is provided (tests, and
//     any future owner); in production it is nil and Start is a
//     no-op. Stop is a no-op: the worker lifetime is owned by
//     root.go's scheduleStop.
//   - No worker, lease, or retry logic is duplicated here. The lite
//     service (service.ScheduleService) adds only tenancy, ownership,
//     Lite input validation, reschedule (recreate-then-cancel), and WS
//     broadcast on top of this adapter.

import (
	"context"
	"mime/multipart"

	domainSend "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/send"
)

// DeviceContext returns a context carrying the embedded GOWA device
// (whatsapp.ContextWithDevice), given the device's storage id.
// Injected from cmd/rest.go so this package stays free of the whatsapp
// infrastructure import (same seam as service.EmbeddedDeviceContext).
type DeviceContext func(ctx context.Context, deviceID string) (context.Context, error)

// MediaScheduleInput is one scheduled media send: the multipart file
// plus its metadata. Kind routes to the matching send method
// (image/video/audio/file — Lite resolveGowaMediaTarget).
type MediaScheduleInput struct {
	Kind     string
	File     *multipart.FileHeader
	Filename string
	MIMEType string
	Caption  string
}

// Scheduler is the thin Lite adapter over GOWA's schedule usecase.
// schedules serves List/Get/Pause/Resume/Cancel; sender is the
// DECORATED send usecase (NewScheduledSendService) for Create;
// startWorker, when non-nil, starts GOWA's worker (nil in production:
// cmd/root.go already started it).
type Scheduler struct {
	schedules   domainSend.IScheduleUsecase
	sender      domainSend.ISendUsecase
	deviceCtx   DeviceContext
	startWorker func(context.Context)
}

// NewScheduler builds the adapter. Any of schedules/sender/deviceCtx
// may be nil in tests that only exercise the other half; methods using
// a nil dependency fail rather than panic where a nil would deref.
func NewScheduler(schedules domainSend.IScheduleUsecase, sender domainSend.ISendUsecase, deviceCtx DeviceContext, startWorker func(context.Context)) *Scheduler {
	return &Scheduler{schedules: schedules, sender: sender, deviceCtx: deviceCtx, startWorker: startWorker}
}

// Start starts the GOWA worker through the injected hook, if any. In
// production the hook is nil (root.go owns the worker) and this is a
// no-op.
func (s *Scheduler) Start(ctx context.Context) {
	if s.startWorker != nil {
		s.startWorker(ctx)
	}
}

// Stop is a no-op: the worker lifetime is owned by cmd/root.go
// (scheduleStop). It exists so the lite lifecycle has a symmetric
// Stop to call.
func (s *Scheduler) Stop() {}

// deviceContext builds the device-scoped ctx a GOWA schedule call
// needs, or returns the bare ctx when no deviceCtx was injected.
func (s *Scheduler) deviceContext(ctx context.Context, deviceID string) (context.Context, error) {
	if s.deviceCtx == nil {
		return ctx, nil
	}
	return s.deviceCtx(ctx, deviceID)
}

// CreateText schedules a text message via the decorated send usecase
// (ScheduleOptions set → scheduler.Create). The returned
// GenericResponse carries ScheduleID/ScheduledAt/NextRunAt.
func (s *Scheduler) CreateText(ctx context.Context, deviceID, phone, message string, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error) {
	sendCtx, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return domainSend.GenericResponse{}, err
	}
	return s.sender.SendText(sendCtx, domainSend.MessageRequest{
		BaseRequest: domainSend.BaseRequest{Phone: phone, ScheduleOptions: opts},
		Message:     message,
	})
}

// CreateMedia schedules a media message via the decorated send
// usecase (ScheduleOptions set → scheduler.Create with the asset).
func (s *Scheduler) CreateMedia(ctx context.Context, deviceID, phone string, media MediaScheduleInput, opts domainSend.ScheduleOptions) (domainSend.GenericResponse, error) {
	sendCtx, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return domainSend.GenericResponse{}, err
	}
	base := domainSend.BaseRequest{Phone: phone, ScheduleOptions: opts}
	switch media.Kind {
	case "image":
		return s.sender.SendImage(sendCtx, domainSend.ImageRequest{BaseRequest: base, Caption: media.Caption, Image: media.File})
	case "video":
		return s.sender.SendVideo(sendCtx, domainSend.VideoRequest{BaseRequest: base, Caption: media.Caption, Video: media.File})
	case "audio":
		return s.sender.SendAudio(sendCtx, domainSend.AudioRequest{BaseRequest: base, Audio: media.File, MIMEType: media.MIMEType})
	default:
		return s.sender.SendFile(sendCtx, domainSend.FileRequest{BaseRequest: base, Caption: media.Caption, File: media.File, MIMEType: media.MIMEType})
	}
}

// List returns the device's schedules (GOWA List, device-scoped).
func (s *Scheduler) List(ctx context.Context, deviceID string, filter domainSend.ScheduleFilter) (domainSend.ScheduleListResponse, error) {
	sendCtx, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return domainSend.ScheduleListResponse{}, err
	}
	return s.schedules.List(sendCtx, filter)
}

// Get returns one schedule (GOWA Get, device-scoped).
func (s *Scheduler) Get(ctx context.Context, deviceID, id string) (*domainSend.Schedule, error) {
	sendCtx, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	return s.schedules.Get(sendCtx, id)
}

// Pause pauses a schedule (GOWA Pause, device-scoped).
func (s *Scheduler) Pause(ctx context.Context, deviceID, id string) error {
	sendCtx, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return err
	}
	return s.schedules.Pause(sendCtx, id)
}

// Resume resumes a schedule (GOWA Resume, device-scoped).
func (s *Scheduler) Resume(ctx context.Context, deviceID, id string) error {
	sendCtx, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return err
	}
	return s.schedules.Resume(sendCtx, id)
}

// Cancel cancels a schedule (GOWA Cancel, device-scoped).
func (s *Scheduler) Cancel(ctx context.Context, deviceID, id string) error {
	sendCtx, err := s.deviceContext(ctx, deviceID)
	if err != nil {
		return err
	}
	return s.schedules.Cancel(sendCtx, id)
}
