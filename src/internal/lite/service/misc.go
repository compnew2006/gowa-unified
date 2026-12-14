package service

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	domainChat "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chat"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainNewsletter "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/newsletter"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/domains/pagination"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
)

// Misc service (S8): the Lite misc surface that was never implemented
// in Go — statuses, newsletter (channel) list/directory, call reject
// and the calls list (Gowa-Lite server/routes/misc.ts +
// server/services/misc-*-handlers.ts). Before S8 these paths fell into
// the admin group and answered 403 "super-admin only" to tenant users,
// masking the gap (D33 made the UI hide the tabs instead).
//
// Every operation is delegated, never reimplemented: embedded devices
// go through GOWA's usecases (newsletter directory, call reject/list,
// user newsletter list) or the chat-storage repo (statuses live in the
// status@broadcast chat), remote devices through the gateway's REST
// endpoints — the same paths Lite's gowaFetch calls. A capability that
// is not wired (nil usecase) answers ErrUnavailable (501
// NOT_AVAILABLE, «غير متاح في الإصدار ده») instead of a misleading 403.
//
// Scope: only the routes S8 names. The remaining newsletter subroutes
// (follow/unfollow/info/messages/message-updates/live-updates/media
// download) stay unregistered and now answer an honest 404.

// ErrUnavailable is returned when a misc capability has no backend
// wired in this build (handler maps it to 501 NOT_AVAILABLE).
var ErrUnavailable = errors.New("lite service: not available in this build")

// ErrDeviceNotReady is returned when the device exists for the
// tenant but has no live WhatsApp session yet — an unlinked or
// uninitialized slot (handler maps it to 409 DEVICE_NOT_READY, the
// same code/status GOWA's own DeviceStateError carries, with a
// localized message). It is a normal device state, never a 500.
var ErrDeviceNotReady = errors.New("lite service: device not ready")

// LiteNewsletterUsecase is the GOWA newsletter usecase surface this
// service needs (domainNewsletter.INewsletterUsecase subset).
type LiteNewsletterUsecase interface {
	Directory(ctx context.Context, req domainNewsletter.DirectoryRequest) (domainNewsletter.DirectoryResponse, error)
}

// LiteCallUsecase is the GOWA call usecase surface this service needs
// (domainCall.ICallUsecase).
type LiteCallUsecase interface {
	RejectCall(ctx context.Context, callerJID, callID string) error
	ListCallLogs(ctx context.Context, req domainCall.ListCallLogsRequest) (domainCall.ListCallLogsResponse, error)
}

// LiteUserUsecase is the GOWA user usecase surface this service
// needs: the followed-channel list and the account privacy settings
// (domainUser subset; svc.User in cmd/rest.go satisfies both, so no
// wiring change is needed for the privacy route).
type LiteUserUsecase interface {
	MyListNewsletter(ctx context.Context, req pagination.Request) (domainUser.MyListNewsletterResponse, error)
	MyPrivacySetting(ctx context.Context) (domainUser.MyPrivacySettingResponse, error)
}

// MiscService serves Lite misc (statuses/channels/calls) for one
// tenant's devices.
type MiscService struct {
	st          *store.Store
	devices     *DeviceService
	newsletters LiteNewsletterUsecase
	calls       LiteCallUsecase
	lister      LiteUserUsecase
	chatRepo    domainChatStorage.IChatStorageRepository
	deviceCtx   EmbeddedDeviceContext
}

// NewMiscService builds the service. newsletters/calls/lister are
// GOWA's usecases (embedded path); chatRepo reads embedded statuses;
// deviceCtx is injected from cmd/rest.go so this package stays free of
// the whatsapp infrastructure import. Any nil capability answers
// ErrUnavailable on the embedded path (the remote path needs only the
// gateway client).
func NewMiscService(st *store.Store, devices *DeviceService, newsletters LiteNewsletterUsecase, calls LiteCallUsecase, lister LiteUserUsecase, chatRepo domainChatStorage.IChatStorageRepository, deviceCtx EmbeddedDeviceContext) *MiscService {
	return &MiscService{
		st: st, devices: devices, newsletters: newsletters, calls: calls,
		lister: lister, chatRepo: chatRepo, deviceCtx: deviceCtx,
	}
}

func (s *MiscService) embeddedCtx(ctx context.Context, target *ResolvedDevice) (context.Context, error) {
	if s.deviceCtx == nil {
		return nil, ErrUnavailable
	}
	return s.deviceCtx(ctx, target.SlotID)
}

// --- newsletters ---

// ListNewsletters lists the channels one device follows (Lite
// listNewsletters → GOWA GET /user/my/newsletters, results = data[]).
func (s *MiscService) ListNewsletters(ctx context.Context, deviceID, connectionID string) ([]domainNewsletter.Metadata, error) {
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err := s.lister.MyListNewsletter(devCtx, pagination.Request{})
		if err != nil {
			return nil, err
		}
		return nonNilMetadata(resp.Data), nil
	}
	var resp domainUser.MyListNewsletterResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/my/newsletters", nil, nil, &resp, target.GatewayID); err != nil {
		return nil, err
	}
	return nonNilMetadata(resp.Data), nil
}

// AccountPrivacy returns one device's WhatsApp privacy settings
// (Lite getAccountPrivacy → GOWA GET /user/my/privacy; the response
// fields group_add/last_seen/status/profile/read_receipts are the
// UI's PrivacyResponse). This route was never implemented in Go, so
// it fell through to the admin group and the privacy card rendered
// its raw 404 {"message":"not found"}.
//
// A device with no live session (unlinked/uninitialized slot) is
// ErrDeviceNotReady (409 DEVICE_NOT_READY), not a 500: embedded,
// GOWA's MyPrivacySetting returns ErrWaCLI when the slot has no
// client and panics ErrNotConnected/ErrNotLoggedIn via
// utils.MustLogin when it has one that is not logged in; remote,
// the gateway answers the same state as 409 DEVICE_NOT_READY.
// Genuine failures keep their error (handler 500 generic).
func (s *MiscService) AccountPrivacy(ctx context.Context, actor *store.SessionUser, deviceID, connectionID string) (*domainUser.MyPrivacySettingResponse, error) {
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	// Lite account.ts asserts device access on the privacy route too
	// (assertDeviceAccess before resolveOwnedDeviceConnection):
	// tenancy first (404 above), then the actor's allow-list (403
	// DEVICE_FORBIDDEN outside the grant) — see assertDeviceGrant.
	if err := assertDeviceGrant(actor, target.ConnectionID, target.StorageID); err != nil {
		return nil, err
	}
	if target.Embedded {
		if s.lister == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, deviceNotReadyOr(err)
		}
		resp, err := s.callEmbeddedPrivacy(devCtx)
		if err != nil {
			return nil, err
		}
		return &resp, nil
	}
	var resp domainUser.MyPrivacySettingResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/user/my/privacy", nil, nil, &resp, target.GatewayID); err != nil {
		var gwErr *GatewayError
		if errors.As(err, &gwErr) && gwErr.Code == "DEVICE_NOT_READY" {
			return nil, ErrDeviceNotReady
		}
		return nil, err
	}
	return &resp, nil
}

// callEmbeddedPrivacy runs the embedded privacy usecase, recovering
// the DeviceStateError panics utils.MustLogin raises for a slot
// with no live session (same pattern as inbox Avatar / lifecycle
// callEmbeddedChatState). Any other panic re-panics — a real bug,
// not a device state.
func (s *MiscService) callEmbeddedPrivacy(ctx context.Context) (resp domainUser.MyPrivacySettingResponse, err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(pkgError.DeviceStateError); ok {
				resp, err = domainUser.MyPrivacySettingResponse{}, ErrDeviceNotReady
				return
			}
			panic(r)
		}
	}()
	resp, err = s.lister.MyPrivacySetting(ctx)
	if err != nil {
		return domainUser.MyPrivacySettingResponse{}, deviceNotReadyOr(err)
	}
	return resp, nil
}

// deviceNotReadyOr maps a GOWA DeviceStateError (ErrWaCLI /
// ErrNotConnected / ErrNotLoggedIn / ErrReconnect) to
// ErrDeviceNotReady and passes every other error through.
func deviceNotReadyOr(err error) error {
	var stateErr pkgError.DeviceStateError
	if errors.As(err, &stateErr) {
		return ErrDeviceNotReady
	}
	return err
}

func nonNilMetadata(in []domainNewsletter.Metadata) []domainNewsletter.Metadata {
	if in == nil {
		return []domainNewsletter.Metadata{}
	}
	return in
}

// NewsletterDirectoryQuery is the directory search (Lite
// listNewsletterDirectory query params).
type NewsletterDirectoryQuery struct {
	View         string
	SearchText   string
	CountryCodes string // comma-separated ISO codes, as the UI sends them
	Categories   string // comma-separated, as the UI sends them
	Cursor       string
	Limit        int
}

// NewsletterDirectoryResult is the UI DirectoryResponse shape
// ({data, page_info:{has_next_page, end_cursor}}); GOWA's domain
// shape ({data, next_cursor, has_more}) is mapped onto it so embedded
// and remote answers are identical.
type NewsletterDirectoryResult struct {
	Data     []domainNewsletter.Metadata `json:"data"`
	PageInfo *struct {
		HasNextPage bool   `json:"has_next_page"`
		EndCursor   string `json:"end_cursor"`
	} `json:"page_info,omitempty"`
}

// NewsletterDirectory searches the public channel directory for one
// device (Lite listNewsletterDirectory → GOWA GET /newsletter/directory).
func (s *MiscService) NewsletterDirectory(ctx context.Context, deviceID, connectionID string, q NewsletterDirectoryQuery) (*NewsletterDirectoryResult, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	var resp domainNewsletter.DirectoryResponse
	if target.Embedded {
		if s.newsletters == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err = s.newsletters.Directory(devCtx, domainNewsletter.DirectoryRequest{
			View:         strings.TrimSpace(q.View),
			SearchText:   strings.TrimSpace(q.SearchText),
			CountryCodes: splitComma(q.CountryCodes),
			Categories:   splitComma(q.Categories),
			Limit:        limit,
			Cursor:       strings.TrimSpace(q.Cursor),
		})
		if err != nil {
			return nil, err
		}
	} else {
		query := map[string]string{
			"view":          strings.TrimSpace(q.View),
			"search_text":   strings.TrimSpace(q.SearchText),
			"country_codes": strings.TrimSpace(q.CountryCodes),
			"categories":    strings.TrimSpace(q.Categories),
			"cursor":        strings.TrimSpace(q.Cursor),
			"limit":         strconv.Itoa(limit),
		}
		if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/newsletter/directory", query, nil, &resp, target.GatewayID); err != nil {
			return nil, err
		}
	}
	out := &NewsletterDirectoryResult{Data: nonNilMetadata(resp.Data)}
	if resp.HasMore || resp.NextCursor != "" {
		out.PageInfo = &struct {
			HasNextPage bool   `json:"has_next_page"`
			EndCursor   string `json:"end_cursor"`
		}{HasNextPage: resp.HasMore, EndCursor: resp.NextCursor}
	}
	return out, nil
}

func splitComma(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// --- calls ---

// RejectCall rejects one incoming call on a device (Lite rejectCall →
// GOWA POST /call/reject). Both ids are required (Lite 400s otherwise).
func (s *MiscService) RejectCall(ctx context.Context, deviceID, connectionID, callerJID, callID string) error {
	callerJID = strings.TrimSpace(callerJID)
	callID = strings.TrimSpace(callID)
	if callerJID == "" || callID == "" {
		return &ValidationError{Msg: "caller_jid and call_id are required"}
	}
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return err
	}
	if target.Embedded {
		if s.calls == nil {
			return ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return err
		}
		return s.calls.RejectCall(devCtx, callerJID, callID)
	}
	var out map[string]any
	return target.Client.FetchForDevice(ctx, http.MethodPost, "/call/reject", nil,
		map[string]any{"caller_jid": callerJID, "call_id": callID}, &out, target.GatewayID)
}

// ListCalls lists a device's call logs, newest first (GOWA
// ListCallLogs / GET /call/logs — the synthetic call records). There
// is no Lite UI contract for this list; the GOWA shape is served as-is.
func (s *MiscService) ListCalls(ctx context.Context, deviceID, connectionID string, limit, offset int, chatJID string) (*domainCall.ListCallLogsResponse, error) {
	target, err := s.devices.ResolveDevice(ctx, deviceID, connectionID)
	if err != nil {
		return nil, err
	}
	if target.Embedded {
		if s.calls == nil {
			return nil, ErrUnavailable
		}
		devCtx, err := s.embeddedCtx(ctx, target)
		if err != nil {
			return nil, err
		}
		resp, err := s.calls.ListCallLogs(devCtx, domainCall.ListCallLogsRequest{
			Limit: limit, Offset: offset, ChatJID: strings.TrimSpace(chatJID),
		})
		if err != nil {
			return nil, err
		}
		if resp.Data == nil {
			resp.Data = []domainCall.CallLogInfo{}
		}
		return &resp, nil
	}
	query := map[string]string{"chat_jid": strings.TrimSpace(chatJID)}
	if limit > 0 {
		query["limit"] = strconv.Itoa(limit)
	}
	if offset > 0 {
		query["offset"] = strconv.Itoa(offset)
	}
	var resp domainCall.ListCallLogsResponse
	if err := target.Client.FetchForDevice(ctx, http.MethodGet, "/call/logs", query, nil, &resp, target.GatewayID); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		resp.Data = []domainCall.CallLogInfo{}
	}
	return &resp, nil
}

// --- statuses ---

// StatusItem is one status (Lite UnifiedStatusItem).
type StatusItem struct {
	ID                string `json:"id"`
	ChatJID           string `json:"chat_jid"`
	SenderJID         string `json:"sender_jid"`
	SenderDisplayName string `json:"sender_display_name"`
	Content           string `json:"content"`
	Timestamp         string `json:"timestamp"`
	IsFromMe          bool   `json:"is_from_me"`
	MediaType         string `json:"media_type"`
	Filename          string `json:"filename"`
	URL               string `json:"url"`
	FileLength        uint64 `json:"file_length"`
	DeviceID          string `json:"device_id"`
	DeviceDisplayName string `json:"device_display_name"`
	DeviceState       string `json:"device_state"`
	ConnectionID      string `json:"connection_id"`
}

// StatusAccount is one account summary (Lite
// UnifiedStatusAccountSummary).
type StatusAccount struct {
	ID             string  `json:"id"`
	DisplayName    string  `json:"display_name"`
	PhoneNumber    *string `json:"phone_number,omitempty"`
	State          string  `json:"state"`
	StatusCount    int     `json:"status_count"`
	ConnectionID   string  `json:"connection_id"`
	ConnectionName string  `json:"connection_name,omitempty"`
}

// StatusesResult is GET /api/misc/statuses (Lite
// UnifiedStatusesResponse).
type StatusesResult struct {
	Data         []StatusItem         `json:"data"`
	Accounts     []StatusAccount      `json:"accounts"`
	DeviceErrors []UnifiedDeviceError `json:"device_errors"`
}

// ListStatuses merges the status@broadcast messages of the caller's
// devices (Lite getMiscStatuses): allowed-pair filtering and the
// ?deviceIds= selection follow the unified-groups rules, devices that
// are not logged in/connected are skipped, a failing device lands in
// device_errors and never fails the list, revoked statuses are
// dropped, newest first. Sender names come from the message when the
// backend carries one, else the sender's number (Lite additionally
// resolved contact names; the embedded repo carries none).
func (s *MiscService) ListStatuses(ctx context.Context, user *store.SessionUser, deviceIDs []string) (*StatusesResult, error) {
	if _, _, err := TenantFromSession(ctx); err != nil {
		return nil, err
	}
	pairs := userDevicePairs(user)
	restricted := len(pairs) > 0
	selected := map[string]bool{}
	for _, raw := range deviceIDs {
		if raw = strings.TrimSpace(raw); raw != "" {
			selected[raw] = true
		}
	}
	if restricted {
		for raw := range selected {
			if !pairMatchesFilter(store.ParseDeviceAccessEntry(raw), pairs) {
				return nil, ErrForbidden
			}
		}
	}
	scoped, connErrs, err := s.devices.ListScopedDevices(ctx)
	if err != nil {
		return nil, err
	}
	accounts, err := s.devices.ListUnifiedAccounts(ctx)
	if err != nil {
		return nil, err
	}

	counts := map[string]int{}
	countKey := func(connID, deviceID string) string { return connID + "\x00" + deviceID }
	items := []StatusItem{}
	deviceErrors := make([]UnifiedDeviceError, 0, len(connErrs))
	for _, ce := range connErrs {
		deviceErrors = append(deviceErrors, UnifiedDeviceError{
			DeviceID: "", DisplayName: ce.ConnectionName, Message: ce.Message,
		})
	}
	for _, dev := range scoped {
		if restricted && !pairAllowed(pairs, dev.ConnectionID, dev.StorageID) {
			continue
		}
		if len(selected) > 0 && !matchesSelectedDevice(dev, selected, scoped) {
			continue
		}
		if dev.State != "logged_in" && dev.State != "connected" {
			continue
		}
		devItems, err := s.statusesForDevice(ctx, dev)
		if err != nil {
			deviceErrors = append(deviceErrors, UnifiedDeviceError{
				DeviceID:    dev.StorageID,
				DisplayName: firstNonEmpty(dev.DisplayName, dev.StorageID),
				Message:     err.Error(),
			})
			continue
		}
		counts[countKey(dev.ConnectionID, dev.StorageID)] = len(devItems)
		items = append(items, devItems...)
	}
	sort.SliceStable(items, func(i, j int) bool {
		return statusTime(items[i].Timestamp).After(statusTime(items[j].Timestamp))
	})

	outAccounts := []StatusAccount{}
	for _, a := range accounts {
		if restricted && !pairAllowed(pairs, a.ConnectionID, a.ID) {
			continue
		}
		if len(selected) > 0 {
			ok := false
			for raw := range selected {
				p := store.ParseDeviceAccessEntry(raw)
				if (p.ConnectionID == "" || p.ConnectionID == a.ConnectionID) && p.DeviceID == a.ID {
					ok = true
					break
				}
			}
			if !ok {
				continue
			}
		}
		outAccounts = append(outAccounts, StatusAccount{
			ID: a.ID, DisplayName: a.DisplayName, PhoneNumber: a.PhoneNumber,
			State: a.State, StatusCount: counts[countKey(a.ConnectionID, a.ID)],
			ConnectionID: a.ConnectionID, ConnectionName: a.ConnectionName,
		})
	}
	return &StatusesResult{Data: items, Accounts: outAccounts, DeviceErrors: deviceErrors}, nil
}

func statusTime(raw string) time.Time {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	return time.Time{}
}

// statusesForDevice reads one device's status@broadcast messages
// (Lite: GET /chat/status@broadcast/messages?limit=50; a gateway 404
// means the device has no status chat yet — empty, not an error).
func (s *MiscService) statusesForDevice(ctx context.Context, dev ScopedDevice) ([]StatusItem, error) {
	displayName := firstNonEmpty(dev.DisplayName, dev.StorageID)
	mk := func(id, senderJID, senderName, content, timestamp string, isFromMe bool, mediaType, filename, url string, fileLength uint64) StatusItem {
		name := strings.TrimSpace(senderName)
		if name == "" {
			name = strings.Split(strings.Split(senderJID, "@")[0], ":")[0]
		}
		if name == "" {
			name = displayName
		}
		return StatusItem{
			ID: id, ChatJID: "status@broadcast", SenderJID: senderJID,
			SenderDisplayName: name, Content: content, Timestamp: timestamp,
			IsFromMe: isFromMe, MediaType: mediaType, Filename: filename,
			URL: url, FileLength: fileLength,
			DeviceID: dev.StorageID, DeviceDisplayName: displayName,
			DeviceState: dev.State, ConnectionID: dev.ConnectionID,
		}
	}
	if dev.Embedded {
		if s.chatRepo == nil {
			return nil, ErrUnavailable
		}
		rows, err := s.chatRepo.GetMessages(&domainChatStorage.MessageFilter{
			DeviceID: dev.StorageID, ChatJID: "status@broadcast", Limit: 50,
		})
		if err != nil {
			return nil, err
		}
		items := []StatusItem{}
		for _, m := range rows {
			if m.ID == "" || m.MediaType == "revoked" {
				continue
			}
			items = append(items, mk(m.ID, m.Sender, "", m.Content,
				m.Timestamp.UTC().Format(time.RFC3339), m.IsFromMe,
				m.MediaType, m.Filename, m.URL, m.FileLength))
		}
		return items, nil
	}
	if dev.Client == nil {
		return nil, ErrUnavailable
	}
	var resp domainChat.GetChatMessagesResponse
	err := dev.Client.FetchForDevice(ctx, http.MethodGet,
		"/chat/status@broadcast/messages",
		map[string]string{"limit": "50", "offset": "0"}, nil, &resp, dev.GatewayID)
	if err != nil {
		var gwErr *GatewayError
		if errors.As(err, &gwErr) && gwErr.Status == http.StatusNotFound {
			return []StatusItem{}, nil
		}
		return nil, err
	}
	items := []StatusItem{}
	for _, m := range resp.Data {
		if m.ID == "" || m.MediaType == "revoked" {
			continue
		}
		items = append(items, mk(m.ID, m.SenderJID, m.SenderDisplayName, m.Content,
			m.Timestamp, m.IsFromMe, m.MediaType, m.Filename, m.URL, m.FileLength))
	}
	return items, nil
}
