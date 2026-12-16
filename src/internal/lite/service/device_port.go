package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
)

// DevicePort is the embedded/remote transport boundary for one
// resolved device (expert-review F-15). Before it, every service
// re-branched on target.Embedded at each operation (~130 branch
// sites across the service package at review time), so each new
// feature rewrote both transports and each transport fix had to be
// repeated per service. The rule now: a service resolves its device,
// asks for the port once, and calls operations on the port — the
// embedded/remote choice lives in the port factory, never in
// service logic.
//
// Migration is one service per PR (F-15 plan in HANDOFF.md).
// ScheduleService already had this shape (ScheduleBackend +
// resolveTarget); LifecycleService chat-state is the first service
// migrated onto the named port. Remaining branch sites, in order:
// misc, groups, inbox, send, devices.
type DevicePort interface {
	// SyncChatState attempts the archive/pin sync for one chat
	// (Lite trySyncRemoteChatState). Returns (synced, error): a
	// transient transport failure returns (false, nil) — the local
	// write still applies; any other error aborts before it.
	SyncChatState(ctx context.Context, kind, remotePath, chatJID string, value bool) (bool, error)
	// SyncChatDelete attempts the upstream v10.5 WhatsApp chat
	// deletion with the same transient/hard rules as SyncChatState.
	SyncChatDelete(ctx context.Context, chatJID string) (bool, error)
}

// chatStatePort picks the transport for a resolved device. This
// factory is the one place the embedded/remote branch may live for
// chat-state; service code above it is transport-blind.
func chatStatePort(target *ResolvedDevice, chats LiteChatStateUsecase, deviceCtx EmbeddedDeviceContext) DevicePort {
	if target.Embedded {
		return &embeddedChatStatePort{chats: chats, deviceCtx: deviceCtx, slotID: target.SlotID}
	}
	return &remoteChatStatePort{client: target.Client, gatewayID: target.GatewayID}
}

var (
	_ DevicePort = (*embeddedChatStatePort)(nil)
	_ DevicePort = (*remoteChatStatePort)(nil)
)

// embeddedChatStatePort syncs through GOWA's chat usecase; the call
// itself is the verification (PR6 R15).
type embeddedChatStatePort struct {
	chats     LiteChatStateUsecase
	deviceCtx EmbeddedDeviceContext
	slotID    string
}

func (p *embeddedChatStatePort) SyncChatDelete(ctx context.Context, chatJID string) (bool, error) {
	if p.deviceCtx == nil || p.chats == nil {
		return false, fmt.Errorf("lite service: no embedded chat usecase configured")
	}
	devCtx, err := p.deviceCtx(ctx, p.slotID)
	if err != nil {
		return false, err
	}
	return p.callDelete(devCtx, chatJID)
}

// callDelete mirrors call()'s not-connected recovery: a device with
// no live client reports not-synced and the local delete applies.
func (p *embeddedChatStatePort) callDelete(ctx context.Context, chatJID string) (synced bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if authErr, ok := r.(pkgError.DeviceStateError); ok &&
				(authErr == pkgError.ErrNotConnected || authErr == pkgError.ErrNotLoggedIn) {
				synced, err = false, nil
				return
			}
			panic(r)
		}
	}()
	if err := p.chats.DeleteChat(ctx, domainChat.DeleteChatRequest{ChatJID: chatJID}); err != nil {
		// Upstream returns ErrNotLoggedIn (not panic) when the
		// device cannot begin a send; same not-synced semantics.
		if err == pkgError.ErrNotLoggedIn || err == pkgError.ErrNotConnected {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (p *embeddedChatStatePort) SyncChatState(ctx context.Context, kind, _ string, chatJID string, value bool) (bool, error) {
	if p.deviceCtx == nil || p.chats == nil {
		return false, fmt.Errorf("lite service: no embedded chat usecase configured")
	}
	devCtx, err := p.deviceCtx(ctx, p.slotID)
	if err != nil {
		return false, err
	}
	return p.call(devCtx, kind, chatJID, value)
}

// call runs one embedded archive/pin call. The GOWA chat usecase
// panics with pkgError.ErrNotConnected / ErrNotLoggedIn
// (utils.MustLogin, pkg/utils/whatsapp.go) when the device has no
// live client; Lite's trySyncRemoteChatState treats "not logged in"
// as synced=false (the status check returns early and the local
// write still applies), so those panics are recovered here and
// reported as not-synced. Any other panic re-panics — it is a real
// bug, not a device state.
func (p *embeddedChatStatePort) call(ctx context.Context, kind, chatJID string, value bool) (synced bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			if authErr, ok := r.(pkgError.DeviceStateError); ok &&
				(authErr == pkgError.ErrNotConnected || authErr == pkgError.ErrNotLoggedIn) {
				synced, err = false, nil
				return
			}
			panic(r)
		}
	}()
	switch kind {
	case "archive":
		_, err = p.chats.ArchiveChat(ctx, domainChat.ArchiveChatRequest{ChatJID: chatJID, Archived: value})
		if err != nil {
			return false, err
		}
	case "pin":
		_, err = p.chats.PinChat(ctx, domainChat.PinChatRequest{ChatJID: chatJID, Pinned: value})
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

// remoteChatStatePort syncs through the gateway's
// /chat/:jid/archive or /pin endpoint.
type remoteChatStatePort struct {
	client    *GowaClient
	gatewayID string
}

func (p *remoteChatStatePort) SyncChatState(ctx context.Context, kind, remotePath, chatJID string, value bool) (bool, error) {
	if p.client == nil {
		return false, nil
	}
	var out any
	body := map[string]any{"chat_jid": chatJID}
	if kind == "archive" {
		body["archived"] = value
	} else {
		body["pinned"] = value
	}
	err := p.client.FetchForDevice(ctx, http.MethodPost, remotePath, nil, body, &out, p.gatewayID)
	if err != nil {
		if isTransientGatewayError(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (p *remoteChatStatePort) SyncChatDelete(ctx context.Context, chatJID string) (bool, error) {
	if p.client == nil {
		return false, nil
	}
	var out any
	err := p.client.FetchForDevice(ctx, http.MethodPost, "/chat/"+chatJID+"/delete", nil,
		map[string]any{"chat_jid": chatJID}, &out, p.gatewayID)
	if err != nil {
		if isTransientGatewayError(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// isTransientGatewayError mirrors Lite's trySyncRemoteChatState
// catch: only a GowaError with code GOWA_NOT_CONFIGURED or status
// 502 / 503 is transient — the local write still applies. Any other
// error (including a raw transport error, which Lite rethrows) is a
// hard error before the local write.
func isTransientGatewayError(err error) bool {
	var gwErr *GatewayError
	if errors.As(err, &gwErr) {
		return gwErr.Code == "GOWA_NOT_CONFIGURED" || gwErr.Status == 502 || gwErr.Status == 503
	}
	return false
}
