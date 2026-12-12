package utils

import (
	"context"
	"sync"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// Media-download guard hooks (PR23, spec D22/R-S3; D30 exception granted
// by the owner 2026-12-11). The embedding Lite layer registers a guard
// and a recorder here (cmd/rest.go); GOWA-owned code only calls them —
// the allow/skip decision and the per-tenant inventory live in Lite.
// Same registry precedent as infrastructure/whatsapp's
// RegisterExtraEventHandler (PR6). With nothing registered (standalone
// GOWA, no Lite store) downloads behave exactly as before.
//
// The guard is consulted before any bytes are written, with the
// receiving device's storage identity (client.Store.ID.ToNonAD()) and
// the size the message announces (0 when unknown). A non-nil guard
// error skips the download: callers already treat an ExtractMedia
// error as "media unavailable, message still stored/forwarded".
// The recorder runs after a successful download with the stored path
// and the actual size; its error is logged, never fatal.
//
// Downloads into config.PathSendItems are exempt: forwarding stages a
// file there and deletes it right after re-upload, so it is transient
// working storage, not inbound tenant media.
type (
	MediaDownloadGuard    func(ctx context.Context, deviceID string, sizeBytes int64) error
	MediaDownloadRecorder func(ctx context.Context, deviceID, path string, sizeBytes int64) error
)

var (
	mediaHooksMu sync.RWMutex
	mediaGuard   MediaDownloadGuard
	mediaRecord  MediaDownloadRecorder
)

// RegisterMediaDownloadHooks installs the Lite guard/recorder pair.
// Passing nil, nil clears both (tests, shutdown).
func RegisterMediaDownloadHooks(guard MediaDownloadGuard, recorder MediaDownloadRecorder) {
	mediaHooksMu.Lock()
	defer mediaHooksMu.Unlock()
	mediaGuard, mediaRecord = guard, recorder
}

func mediaHooks() (MediaDownloadGuard, MediaDownloadRecorder) {
	mediaHooksMu.RLock()
	defer mediaHooksMu.RUnlock()
	return mediaGuard, mediaRecord
}

// mediaDeviceID is the storage identity downloads are attributed to.
func mediaDeviceID(client *whatsmeow.Client) string {
	if client == nil || client.Store == nil || client.Store.ID == nil {
		return ""
	}
	return client.Store.ID.ToNonAD().String()
}

// consultMediaGuard asks the registered guard whether this download may
// proceed. A panicking guard is recovered and treated as allow: a hook
// bug must never crash the event loop or lose messages (the
// client_events precedent).
func consultMediaGuard(ctx context.Context, deviceID, storageLocation string, sizeBytes int64) (err error) {
	guard, _ := mediaHooks()
	if guard == nil || storageLocation == config.PathSendItems {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			logrus.Warnf("media download guard panicked, allowing download: %v", r)
			err = nil
		}
	}()
	return guard(ctx, deviceID, sizeBytes)
}

// recordMediaDownload reports a stored file to the registered recorder.
func recordMediaDownload(ctx context.Context, deviceID, storageLocation, path string, sizeBytes int64) {
	_, recorder := mediaHooks()
	if recorder == nil || storageLocation == config.PathSendItems {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			logrus.Warnf("media download recorder panicked: %v", r)
		}
	}()
	if err := recorder(ctx, deviceID, path, sizeBytes); err != nil {
		logrus.Warnf("media download recorder failed for %s: %v", path, err)
	}
}

// announcedMediaSize is the size the message announces, 0 when unknown.
func announcedMediaSize(mediaFile whatsmeow.DownloadableMessage) int64 {
	if sized, ok := mediaFile.(interface{ GetFileLength() uint64 }); ok {
		return int64(sized.GetFileLength())
	}
	return 0
}

// clientDeviceJID extracts the receiving device JID for extractMedia.
func clientDeviceJID(client *whatsmeow.Client) *types.JID {
	if client == nil || client.Store == nil {
		return nil
	}
	return client.Store.ID
}
