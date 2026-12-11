package service

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	domainDevice "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/device"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
)

// Device service (PR4, spec D7/D8/D14–D17): the Lite device/account
// surface over GOWA's device usecase, tenant-scoped through the PR2
// device→tenant mapping (tenant_devices).
//
// Device identity (spec D7): the storage identity is
// Store.ID.ToNonAD().String() — exposed by GOWA as Device.JID (the
// instance refreshes it from the client store on every state update).
// The API id of a device is that storage identity once it has logged
// in; a never-logged-in slot has no storage identity yet, so its slot
// alias is the only handle and the API id is the alias until pairing.
// The tenant mapping is keyed by the same id the API exposes: at
// creation the slot alias, migrated forward to the storage id the
// first time the tenant lists (or touches) the logged-in device —
// MapDevice refuses moving a device to another tenant, so the
// migration can only ever happen for the owning tenant.
//
// The embedded device manager is the DEFAULT connection (spec D8):
// connection_id "" in every response, display name "Embedded". Remote
// connections (a non-empty connection_id) are served through the
// GatewayService's remote client; the caller passes the connection
// explicitly, exactly like Lite's ?connection_id= routing.

// EmbeddedConnectionID is the API id of the embedded device manager —
// Lite's TRANSITIONAL_CONNECTION_ID ("").
const EmbeddedConnectionID = ""

// EmbeddedConnectionName is the display name of the embedded connection.
const EmbeddedConnectionName = "Embedded"

// DeviceInfo is one device row (Lite's RegistryDevice contract).
type DeviceInfo struct {
	ID               string    `json:"id"`
	PhoneNumber      string    `json:"phone_number,omitempty"`
	DisplayName      string    `json:"display_name,omitempty"`
	Alias            string    `json:"alias,omitempty"`
	ResolvedName     string    `json:"resolved_name,omitempty"`
	State            string    `json:"state"`
	JID              string    `json:"jid,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	ConnectionID     string    `json:"connection_id"`
	ConnectionName   string    `json:"connection_name"`
	Source           string    `json:"source"`
	ConnectionStatus string    `json:"connection_status"`
}

// AccountSummary is one account row (Lite's AccountSummary contract).
type AccountSummary struct {
	ID               string  `json:"id"`
	DisplayName      string  `json:"display_name"`
	PhoneNumber      *string `json:"phone_number"`
	State            string  `json:"state"`
	JID              *string `json:"jid"`
	ConnectionID     string  `json:"connection_id"`
	ConnectionName   string  `json:"connection_name"`
	Source           string  `json:"source"`
	ConnectionStatus string  `json:"connection_status"`
}

// ConnectionError is one per-connection failure entry (Lite's
// connection-device-list ConnectionErrorEntry).
type ConnectionError struct {
	ConnectionID   string `json:"connection_id"`
	ConnectionName string `json:"connection_name"`
	Message        string `json:"message"`
}

// AssignableAccounts is the /api/users/assignable-accounts catalog
// (Lite's AssignableAccountsCatalog).
type AssignableAccounts struct {
	GowaReachable    bool              `json:"gowa_reachable"`
	ErrorMessage     string            `json:"error_message,omitempty"`
	ConnectionErrors []ConnectionError `json:"connection_errors"`
	Accounts         []AccountSummary  `json:"accounts"`
}

// LoginQR is the /api/devices/:id/login result (Lite's LoginQr).
type LoginQR struct {
	DeviceID   string `json:"device_id"`
	QRLink     string `json:"qr_link"`
	QRDuration int64  `json:"qr_duration"`
}

// PairCode is the /api/devices/:id/login/code result (Lite's PairCode).
type PairCode struct {
	DeviceID string `json:"device_id"`
	PairCode string `json:"pair_code"`
}

// DeviceStatus is the /api/devices/:id/status result (Lite's DeviceStatus).
type DeviceStatus struct {
	DeviceID    string `json:"device_id"`
	IsConnected bool   `json:"is_connected"`
	IsLoggedIn  bool   `json:"is_logged_in"`
}

// qrTarget is where a QR image lives until it expires: the local file
// the embedded login wrote (statics/qrcode/scan-qr-*.png, deleted by
// GOWA after qr_duration), or the remote gateway URL for a remote login.
type qrTarget struct {
	localPath  string
	remoteURL  string
	connection string
}

// DeviceService serves devices/accounts. It delegates every lifecycle
// operation to GOWA's device usecase (which delegates to the
// DeviceManager) and never touches the manager or whatsmeow directly.
type DeviceService struct {
	store    *store.Store
	tenants  *TenantService
	devices  domainDevice.IDeviceUsecase
	gateways *GatewayService

	mu        sync.Mutex
	qrTargets map[string]qrTarget
}

// NewDeviceService builds the service. devices is GOWA's device usecase
// (cmd wires the real one; tests pass a fake).
func NewDeviceService(st *store.Store, tenants *TenantService, devices domainDevice.IDeviceUsecase, gateways *GatewayService) *DeviceService {
	return &DeviceService{
		store: st, tenants: tenants, devices: devices, gateways: gateways,
		qrTargets: map[string]qrTarget{},
	}
}

// remoteCanonical is the API id of a remote device: its storage
// identity (JID) when the gateway reports one, else its gateway id.
func remoteCanonical(d GowaDevice) string {
	if d.JID != "" {
		return d.JID
	}
	return d.ID
}

// canonicalID is the API id of a device: its storage identity
// (Store.ID.ToNonAD().String(), carried as JID) once logged in, else
// its slot alias.
func canonicalID(d domainDevice.Device) string {
	if d.JID != "" {
		return d.JID
	}
	return d.ID
}

func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *DeviceService) toDeviceInfo(d domainDevice.Device, alias string) DeviceInfo {
	id := canonicalID(d)
	resolved := alias
	if resolved == "" {
		resolved = d.DisplayName
	}
	if resolved == "" {
		resolved = id
	}
	return DeviceInfo{
		ID: id, PhoneNumber: d.PhoneNumber, DisplayName: d.DisplayName,
		Alias: alias, ResolvedName: resolved, State: string(d.State),
		JID: d.JID, CreatedAt: d.CreatedAt,
		ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
		Source: "live", ConnectionStatus: "connected",
	}
}

func (s *DeviceService) toAccountSummary(d domainDevice.Device, alias, connectionID, connectionName, source, connectionStatus string) AccountSummary {
	display := alias
	if display == "" {
		display = d.DisplayName
	}
	if display == "" {
		display = canonicalID(d)
	}
	return AccountSummary{
		ID: canonicalID(d), DisplayName: display,
		PhoneNumber: strPtrOrNil(d.PhoneNumber), State: string(d.State),
		JID:          strPtrOrNil(d.JID),
		ConnectionID: connectionID, ConnectionName: connectionName,
		Source: source, ConnectionStatus: connectionStatus,
	}
}

// tenantForWrite resolves the caller's tenant for a device mutation.
// The super-admin owns no tenant (tenant_devices.tenant_id NOT NULL,
// spec D15), so it cannot create/own devices — it reads platform-wide
// and tenant admins manage their own devices.
func (s *DeviceService) tenantForWrite(ctx context.Context) (string, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return "", err
	}
	if isSuper {
		return "", &ValidationError{Msg: "the platform super-admin owns no devices; manage devices as a tenant admin"}
	}
	return tenantID, nil
}

// deviceTenant resolves which tenant owns a device id (by storage id or
// slot alias), or ErrNotFound when it is unmapped — the same answer as
// "no such device" (spec R-T4).
func (s *DeviceService) deviceTenant(ctx context.Context, ids ...string) (string, error) {
	for _, id := range ids {
		if id == "" {
			continue
		}
		if tenantID, err := s.store.GetDeviceTenant(ctx, id); err == nil {
			return tenantID, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
	}
	return "", store.ErrNotFound
}

// resolveEmbedded finds a manager device by API id (storage id or slot
// alias) and checks the caller may touch it: the super-admin may touch
// any device; a tenant user only its own tenant's (cross-tenant → 404).
// It returns the device DTO and its slot alias (what the usecase takes).
func (s *DeviceService) resolveEmbedded(ctx context.Context, id string) (domainDevice.Device, string, error) {
	devices, err := s.devices.ListDevices(ctx)
	if err != nil {
		return domainDevice.Device{}, "", err
	}
	var found *domainDevice.Device
	for i := range devices {
		if devices[i].ID == id || devices[i].JID == id {
			found = &devices[i]
			break
		}
	}
	if found == nil {
		return domainDevice.Device{}, "", store.ErrNotFound
	}
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return domainDevice.Device{}, "", err
	}
	if !isSuper {
		owner, err := s.deviceTenant(ctx, canonicalID(*found), found.ID)
		if err != nil {
			return domainDevice.Device{}, "", err
		}
		if owner != tenantID {
			return domainDevice.Device{}, "", store.ErrNotFound
		}
		// Migrate the mapping forward to the storage id now that the
		// device has one (same tenant only — MapDevice refuses moves).
		if canonicalID(*found) != found.ID {
			alias := ""
			if mappings, err := s.store.ListDevicesByTenant(ctx, tenantID); err == nil {
				for _, m := range mappings {
					if m.DeviceID == found.ID {
						alias = m.Alias
						break
					}
				}
			}
			_ = s.store.MapDevice(ctx, canonicalID(*found), tenantID, alias)
		}
	}
	return *found, found.ID, nil
}

// resolveRemote checks a remote device belongs to the caller's tenant
// (it must have been created through this API, which maps it) and
// returns the connection's client.
func (s *DeviceService) resolveRemote(ctx context.Context, id, connectionID string) (*GowaClient, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	if !isSuper {
		owner, err := s.deviceTenant(ctx, id)
		if err != nil {
			return nil, err
		}
		if owner != tenantID {
			return nil, store.ErrNotFound
		}
	}
	return s.gateways.ClientFor(ctx, connectionID)
}

// ListDevices lists the embedded manager's devices for the caller: the
// tenant's own (mapped) devices, or every device for the super-admin.
func (s *DeviceService) ListDevices(ctx context.Context) ([]DeviceInfo, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, err
	}
	devices, err := s.devices.ListDevices(ctx)
	if err != nil {
		return nil, err
	}
	// Aliases come from the tenant mapping: the caller's own rows, or
	// every row for the super-admin (platform scope, D20).
	var mappings []store.DeviceMapping
	if isSuper {
		mappings, err = s.store.ListAllDeviceMappings(ctx)
	} else {
		mappings, err = s.store.ListDevicesByTenant(ctx, tenantID)
	}
	if err != nil {
		return nil, err
	}
	aliases := make(map[string]string, len(mappings))
	for _, m := range mappings {
		aliases[m.DeviceID] = m.Alias
	}
	out := make([]DeviceInfo, 0, len(devices))
	for _, d := range devices {
		alias, owned := aliases[canonicalID(d)]
		if !owned {
			alias, owned = aliases[d.ID]
		}
		if isSuper {
			// Unmapped devices are still visible to the super-admin
			// (platform scope); they just carry no alias.
			owned = true
		}
		if !owned {
			continue
		}
		// Migrate the mapping forward to the storage id (same tenant
		// only — MapDevice refuses moves).
		if !isSuper && owned && canonicalID(d) != d.ID {
			_ = s.store.MapDevice(ctx, canonicalID(d), tenantID, alias)
		}
		out = append(out, s.toDeviceInfo(d, alias))
	}
	return out, nil
}

// ListUnifiedAccounts lists every account the caller may use: the
// embedded devices plus each enabled remote connection's devices
// (isolated — one down connection never fails the list; it falls back
// to nothing, since remote devices gain local cache rows only in PR5).
// The same device id on two connections appears twice, tagged per
// connection (Lite's listDevicesForAllConnections).
func (s *DeviceService) ListUnifiedAccounts(ctx context.Context) ([]AccountSummary, error) {
	accounts, _, _, err := s.listAccounts(ctx, false)
	return accounts, err
}

// ListAssignableAccounts is the /api/users/assignable-accounts catalog:
// the live list plus cached known devices with no live entry, the
// gowa_reachable flag, and per-connection errors. gowa_reachable is
// true when any connection's fetch succeeded — the embedded manager is
// live even with zero devices (Lite: perConnection.some(source=='live')).
func (s *DeviceService) ListAssignableAccounts(ctx context.Context) (*AssignableAccounts, error) {
	accounts, connErrs, reachable, err := s.listAccounts(ctx, true)
	if err != nil {
		return nil, err
	}
	out := &AssignableAccounts{
		GowaReachable:    reachable,
		ConnectionErrors: connErrs,
		Accounts:         accounts,
	}
	if len(connErrs) > 0 {
		out.ErrorMessage = connErrs[0].Message
	}
	if out.Accounts == nil {
		out.Accounts = []AccountSummary{}
	}
	if out.ConnectionErrors == nil {
		out.ConnectionErrors = []ConnectionError{}
	}
	return out, nil
}

func (s *DeviceService) listAccounts(ctx context.Context, includeCached bool) ([]AccountSummary, []ConnectionError, bool, error) {
	tenantID, isSuper, err := TenantFromSession(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	// Embedded devices first (tenant-scoped via ListDevices). The
	// embedded fetch succeeding makes the gateway reachable even with
	// zero devices.
	embedded, err := s.ListDevices(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	reachable := true
	seen := map[string]bool{}
	accounts := make([]AccountSummary, 0, len(embedded))
	for _, d := range embedded {
		key := EmbeddedConnectionID + "::" + d.ID
		seen[key] = true
		accounts = append(accounts, AccountSummary{
			ID: d.ID, DisplayName: d.ResolvedName,
			PhoneNumber: strPtrOrNil(d.PhoneNumber), State: d.State,
			JID:          strPtrOrNil(d.JID),
			ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
			Source: "live", ConnectionStatus: "connected",
		})
	}
	// Remote connections (the tenant's own, or all for the super-admin).
	var connections []*store.GatewayConnection
	if isSuper {
		connections, err = s.store.ListAllGatewayConnections(ctx)
	} else {
		connections, err = s.store.ListGatewayConnections(ctx, tenantID)
	}
	if err != nil {
		return nil, nil, false, err
	}
	var connErrs []ConnectionError
	for _, conn := range connections {
		if !conn.Enabled {
			continue
		}
		client, err := s.gateways.ClientFor(ctx, conn.ID)
		if err != nil {
			connErrs = append(connErrs, ConnectionError{
				ConnectionID: conn.ID, ConnectionName: conn.Name, Message: err.Error(),
			})
			continue
		}
		devices, err := client.ListDevices(ctx)
		if err != nil {
			msg := err.Error()
			if gwErr, ok := err.(*GatewayError); ok {
				msg = gwErr.Msg
			}
			connErrs = append(connErrs, ConnectionError{
				ConnectionID: conn.ID, ConnectionName: conn.Name, Message: msg,
			})
			continue
		}
		reachable = true
		for _, d := range devices {
			key := conn.ID + "::" + remoteCanonical(d)
			if seen[key] {
				continue
			}
			seen[key] = true
			accounts = append(accounts, AccountSummary{
				ID:          remoteCanonical(d),
				DisplayName: firstNonEmpty(d.DisplayName, remoteCanonical(d)),
				PhoneNumber: strPtrOrNil(d.PhoneNumber), State: d.State,
				JID:          strPtrOrNil(d.JID),
				ConnectionID: conn.ID, ConnectionName: conn.Name,
				Source: "live", ConnectionStatus: "connected",
			})
		}
	}
	if includeCached && !isSuper {
		// Known devices with no live entry: the tenant's mapped devices
		// the embedded manager no longer lists (e.g. slot removed).
		mappings, err := s.store.ListDevicesByTenant(ctx, tenantID)
		if err != nil {
			return nil, nil, false, err
		}
		for _, m := range mappings {
			key := EmbeddedConnectionID + "::" + m.DeviceID
			if seen[key] {
				continue
			}
			seen[key] = true
			display := m.Alias
			if display == "" {
				display = m.DeviceID
			}
			accounts = append(accounts, AccountSummary{
				ID: m.DeviceID, DisplayName: display,
				PhoneNumber: nil, State: "disconnected", JID: nil,
				ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
				Source: "cached", ConnectionStatus: "connected",
			})
		}
	}
	if accounts == nil {
		accounts = []AccountSummary{}
	}
	if connErrs == nil {
		connErrs = []ConnectionError{}
	}
	return accounts, connErrs, reachable, nil
}

// CreateDevice creates a device on the embedded manager (default) or a
// remote connection, maps it to the caller's tenant, and enforces
// plans.max_devices (spec D17/R-T5 — the quota error names the limit).
func (s *DeviceService) CreateDevice(ctx context.Context, deviceID, displayName, connectionID string) (*DeviceInfo, error) {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.tenants.CheckDeviceQuota(ctx, tenantID); err != nil {
		return nil, err
	}
	alias := strings.TrimSpace(displayName)
	if strings.TrimSpace(connectionID) == "" {
		created, err := s.devices.AddDevice(ctx, strings.TrimSpace(deviceID), nil)
		if err != nil {
			return nil, s.translateDeviceErr(err)
		}
		canonical := canonicalID(*created)
		if err := s.store.MapDevice(ctx, canonical, tenantID, alias); err != nil {
			return nil, err
		}
		return &DeviceInfo{
			ID: canonical, PhoneNumber: created.PhoneNumber, DisplayName: created.DisplayName,
			Alias: alias, ResolvedName: firstNonEmpty(alias, created.DisplayName, canonical),
			State: string(created.State), JID: created.JID, CreatedAt: created.CreatedAt,
			ConnectionID: EmbeddedConnectionID, ConnectionName: EmbeddedConnectionName,
			Source: "live", ConnectionStatus: "connected",
		}, nil
	}
	client, err := s.gateways.ClientFor(ctx, connectionID)
	if err != nil {
		return nil, err
	}
	created, err := client.CreateDevice(ctx, strings.TrimSpace(deviceID))
	if err != nil {
		return nil, err
	}
	canonical := created.JID
	if canonical == "" {
		canonical = created.ID
	}
	if err := s.store.MapDevice(ctx, canonical, tenantID, alias); err != nil {
		return nil, err
	}
	return &DeviceInfo{
		ID: canonical, PhoneNumber: created.PhoneNumber, DisplayName: created.DisplayName,
		Alias: alias, ResolvedName: firstNonEmpty(alias, created.DisplayName, canonical),
		State: created.State, JID: created.JID, CreatedAt: time.Now(),
		ConnectionID: connectionID, ConnectionName: "",
		Source: "live", ConnectionStatus: "connected",
	}, nil
}

// SetAlias renames a device (the alias lives in tenant_devices — Lite's
// settings-JSON aliases are not ported). Returns the device id + alias.
func (s *DeviceService) SetAlias(ctx context.Context, id, alias string) (string, string, error) {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return "", "", err
	}
	dev, _, err := s.resolveEmbedded(ctx, id)
	if err != nil {
		return "", "", err
	}
	alias = strings.TrimSpace(alias)
	updated := false
	for _, key := range []string{canonicalID(dev), dev.ID} {
		if key == "" {
			continue
		}
		if err := s.store.SetDeviceAlias(ctx, key, tenantID, alias); err == nil {
			updated = true
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", "", err
		}
	}
	if !updated {
		return "", "", store.ErrNotFound
	}
	return canonicalID(dev), alias, nil
}

// DeleteDevice purges a device (slot + session + chats, via the usecase)
// and drops its tenant mapping(s).
func (s *DeviceService) DeleteDevice(ctx context.Context, id string) error {
	if _, err := s.tenantForWrite(ctx); err != nil {
		return err
	}
	dev, slotID, err := s.resolveEmbedded(ctx, id)
	if err != nil {
		return err
	}
	if err := s.devices.RemoveDevice(ctx, slotID); err != nil {
		return s.translateDeviceErr(err)
	}
	for _, key := range []string{canonicalID(dev), dev.ID} {
		if key != "" {
			_ = s.store.UnmapDevice(ctx, key)
		}
	}
	return nil
}

// LoginQR starts a QR login and remembers where the QR image lives so
// QRImage can serve it. The public qr_link is built by the handler
// (it needs the request path); QRLink here stays empty for embedded.
func (s *DeviceService) LoginQR(ctx context.Context, id, connectionID string) (*LoginQR, error) {
	if _, err := s.tenantForWrite(ctx); err != nil {
		return nil, err
	}
	if strings.TrimSpace(connectionID) == "" {
		dev, slotID, err := s.resolveEmbedded(ctx, id)
		if err != nil {
			return nil, err
		}
		resp, err := s.devices.LoginDevice(ctx, slotID)
		if err != nil {
			return nil, s.translateDeviceErr(err)
		}
		canonical := canonicalID(dev)
		s.setQRTarget(canonical, qrTarget{localPath: resp.ImagePath})
		return &LoginQR{DeviceID: canonical, QRDuration: int64(resp.Duration)}, nil
	}
	client, err := s.resolveRemote(ctx, id, connectionID)
	if err != nil {
		return nil, err
	}
	qr, err := client.LoginQR(ctx, id)
	if err != nil {
		return nil, err
	}
	s.setQRTarget(connectionID+"::"+id, qrTarget{remoteURL: qr.QRLink, connection: connectionID})
	return &LoginQR{DeviceID: qr.DeviceID, QRDuration: qr.QRDuration}, nil
}

// LoginCode starts a phone-pairing login and returns the pair code.
func (s *DeviceService) LoginCode(ctx context.Context, id, connectionID, phone string) (*PairCode, error) {
	if _, err := s.tenantForWrite(ctx); err != nil {
		return nil, err
	}
	if strings.TrimSpace(phone) == "" {
		return nil, &ValidationError{Msg: "phone number is required"}
	}
	if strings.TrimSpace(connectionID) == "" {
		_, slotID, err := s.resolveEmbedded(ctx, id)
		if err != nil {
			return nil, err
		}
		code, err := s.devices.LoginDeviceWithCode(ctx, slotID, strings.TrimSpace(phone))
		if err != nil {
			return nil, s.translateDeviceErr(err)
		}
		return &PairCode{DeviceID: id, PairCode: code}, nil
	}
	client, err := s.resolveRemote(ctx, id, connectionID)
	if err != nil {
		return nil, err
	}
	code, err := client.LoginCode(ctx, id, strings.TrimSpace(phone))
	if err != nil {
		return nil, err
	}
	return &PairCode{DeviceID: code.DeviceID, PairCode: code.PairCode}, nil
}

// Logout logs a device out of WhatsApp, keeping the slot (it stays in
// the list, disconnected, and can be re-paired under the same id).
func (s *DeviceService) Logout(ctx context.Context, id, connectionID string) error {
	if _, err := s.tenantForWrite(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(connectionID) == "" {
		_, slotID, err := s.resolveEmbedded(ctx, id)
		if err != nil {
			return err
		}
		if err := s.devices.LogoutDevice(ctx, slotID); err != nil {
			return s.translateDeviceErr(err)
		}
		return nil
	}
	client, err := s.resolveRemote(ctx, id, connectionID)
	if err != nil {
		return err
	}
	return client.Logout(ctx, id)
}

// Reconnect asks a logged-in device to reconnect.
func (s *DeviceService) Reconnect(ctx context.Context, id, connectionID string) error {
	if _, err := s.tenantForWrite(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(connectionID) == "" {
		_, slotID, err := s.resolveEmbedded(ctx, id)
		if err != nil {
			return err
		}
		if err := s.devices.ReconnectDevice(ctx, slotID); err != nil {
			return s.translateDeviceErr(err)
		}
		return nil
	}
	client, err := s.resolveRemote(ctx, id, connectionID)
	if err != nil {
		return err
	}
	return client.Reconnect(ctx, id)
}

// Status returns a device's connection/login flags.
func (s *DeviceService) Status(ctx context.Context, id, connectionID string) (*DeviceStatus, error) {
	if _, err := s.tenantForWrite(ctx); err != nil {
		return nil, err
	}
	if strings.TrimSpace(connectionID) == "" {
		dev, slotID, err := s.resolveEmbedded(ctx, id)
		if err != nil {
			return nil, err
		}
		connected, loggedIn, err := s.devices.GetStatus(ctx, slotID)
		if err != nil {
			return nil, s.translateDeviceErr(err)
		}
		return &DeviceStatus{DeviceID: canonicalID(dev), IsConnected: connected, IsLoggedIn: loggedIn}, nil
	}
	client, err := s.resolveRemote(ctx, id, connectionID)
	if err != nil {
		return nil, err
	}
	remote, err := client.Status(ctx, id)
	if err != nil {
		return nil, err
	}
	return &DeviceStatus{DeviceID: remote.DeviceID, IsConnected: remote.IsConnected, IsLoggedIn: remote.IsLoggedIn}, nil
}

// QRImage serves the QR image of the last login started for a device:
// the local PNG the embedded login wrote, or the remote gateway's image
// (fetched through the connection's client, origin-checked).
func (s *DeviceService) QRImage(ctx context.Context, id, connectionID string) (string, []byte, error) {
	if _, err := s.tenantForWrite(ctx); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(connectionID) == "" {
		dev, _, err := s.resolveEmbedded(ctx, id)
		if err != nil {
			return "", nil, err
		}
		target, ok := s.qrTarget(canonicalID(dev))
		if !ok {
			target, ok = s.qrTarget(dev.ID)
		}
		if !ok || target.localPath == "" {
			return "", nil, store.ErrNotFound
		}
		data, err := os.ReadFile(target.localPath)
		if err != nil {
			return "", nil, store.ErrNotFound
		}
		return "image/png", data, nil
	}
	client, err := s.resolveRemote(ctx, id, connectionID)
	if err != nil {
		return "", nil, err
	}
	target, ok := s.qrTarget(connectionID + "::" + id)
	if !ok || target.remoteURL == "" {
		return "", nil, store.ErrNotFound
	}
	contentType, data, err := client.FetchBinary(ctx, target.remoteURL)
	if err != nil {
		return "", nil, err
	}
	if contentType == "" {
		contentType = "image/png"
	}
	return contentType, data, nil
}

func (s *DeviceService) setQRTarget(key string, target qrTarget) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.qrTargets[key] = target
}

func (s *DeviceService) qrTarget(key string) (qrTarget, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.qrTargets[key]
	return t, ok
}

// translateDeviceErr maps usecase "not found" failures to
// store.ErrNotFound (→ 404) so a missing device never leaks as a 500.
func (s *DeviceService) translateDeviceErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, pkgError.ErrDeviceNotFound) {
		return store.ErrNotFound
	}
	if strings.Contains(strings.ToLower(err.Error()), "not found") {
		return store.ErrNotFound
	}
	return err
}
