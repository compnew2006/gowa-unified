package service

import (
	"context"
	"log"
	"time"
)

// Expiry full stop, device half (Instinct batch2 #157): an expired
// tenant's embedded device must actually disconnect — not merely
// lose login/API access while staying connected and receiving
// events. Disconnect is NOT logout: the pairing/session survives,
// so renewal reconnects without re-pairing. External (remote
// gateway) devices are untouched: their socket belongs to the
// gateway operator, and Lite only stops using them (existing F-9
// gates).
//
// The disconnect primitive lives in the whatsapp infrastructure
// (GOWA-owned); Lite receives it as an injected func through the
// grandfathered cmd/rest.go seam (same pattern as the embedded
// device-context/media fetchers). No new GOWA touch.

const expiryDisconnectInterval = 30 * time.Second

// SetEmbeddedDisconnect wires the embedded-device disconnect
// primitive and starts the expiry sweep: an immediate pass (boot:
// LoadExistingDevices may have reconnected an expired tenant's
// device before Lite wired up) then every 30s, bounding how long
// an expiring tenant's device stays connected.
func (s *DeviceService) SetEmbeddedDisconnect(fn func(deviceID string) error) {
	s.embeddedDisconnect = fn
	if fn == nil {
		return
	}
	// Immediate synchronous pass: an expired tenant's device that
	// reconnected at boot is disconnected before Lite serves.
	if n := s.DisconnectExpiredTenantDevices(context.Background()); n > 0 {
		log.Printf("[expiry] disconnected %d embedded device(s) of expired tenants (full stop)", n)
	}
	s.expirySweepOnce.Do(func() {
		go func() {
			for {
				time.Sleep(expiryDisconnectInterval)
				runBackgroundTick("expiry-device-disconnect", func() {
					if n := s.DisconnectExpiredTenantDevices(context.Background()); n > 0 {
						log.Printf("[expiry] disconnected %d embedded device(s) of expired tenants (full stop)", n)
					}
					if n := s.ReconnectRenewedTenantDevices(context.Background()); n > 0 {
						log.Printf("[expiry] reconnected %d embedded device(s) after tenant renewal", n)
					}
				})
			}
		}()
	})
}

// DisconnectExpiredTenantDevices disconnects every embedded device
// mapped to an expired tenant. Returns how many disconnect calls
// succeeded. A device the embedded manager does not know (remote
// gateway mapping, orphan) is skipped — external gateways are
// untouched. Idempotent: disconnecting a disconnected device is a
// no-op at the client.
func (s *DeviceService) DisconnectExpiredTenantDevices(ctx context.Context) int {
	if s.embeddedDisconnect == nil || s.store == nil {
		return 0
	}
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		return 0
	}
	now := time.Now()
	disconnected := 0
	for _, tenant := range tenants {
		if tenant.ExpiresAt == nil || !now.After(*tenant.ExpiresAt) {
			continue
		}
		mappings, err := s.store.ListDevicesByTenant(ctx, tenant.ID)
		if err != nil {
			continue
		}
		for _, mapping := range mappings {
			if err := s.embeddedDisconnect(mapping.DeviceID); err == nil {
				// Remember for renewal reconnect (migration 019).
				// Unknown/remote mappings error above and are
				// never marked. Marker failure is loud and not
				// counted: next sweep retries disconnect+mark, so
				// renewal reconnect is never silently lost.
				if merr := s.store.SetDeviceExpiryDisconnected(ctx, tenant.ID, mapping.DeviceID, true); merr != nil {
					log.Printf("[expiry] mark expiry-disconnected %s failed (retried next sweep): %v", mapping.DeviceID, merr)
					continue
				}
				disconnected++
			}
		}
	}
	return disconnected
}

// assertTenantLiveForConnect refuses connect-side device actions
// (create/login/reconnect) for an expired tenant, so a disconnected
// device cannot be brought back while expired. Stopping actions
// (logout/delete) stay allowed.
func (s *DeviceService) assertTenantLiveForConnect(ctx context.Context) error {
	tenantID, err := s.tenantForWrite(ctx)
	if err != nil {
		return err
	}
	return checkTenantNotExpired(ctx, s.store, tenantID)
}

// ReconnectRenewedTenantDevices auto-reconnects embedded devices
// Lite disconnected for expiry once their tenant is live again
// (Instinct #202 caveat). Only migration-019-marked devices are
// touched — a user-logged-out or remote device is never brought
// back. Marker clears only on successful reconnect; failures
// retry next sweep.
func (s *DeviceService) ReconnectRenewedTenantDevices(ctx context.Context) int {
	if s.store == nil || s.devices == nil {
		return 0
	}
	mappings, err := s.store.ListExpiryDisconnectedDevices(ctx)
	if err != nil {
		return 0
	}
	reconnected := 0
	for _, mapping := range mappings {
		if err := s.devices.ReconnectDevice(ctx, mapping.DeviceID); err != nil {
			continue
		}
		if merr := s.store.SetDeviceExpiryDisconnected(ctx, mapping.TenantID, mapping.DeviceID, false); merr != nil {
			// Marker retained: next sweep reconnects again
			// (idempotent at client) and retries the clear —
			// logged, not silently double-counted.
			log.Printf("[expiry] clear expiry-disconnected %s failed (retried next sweep): %v", mapping.DeviceID, merr)
			continue
		}
		reconnected++
	}
	return reconnected
}
