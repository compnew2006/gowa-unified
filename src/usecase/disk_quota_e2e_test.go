package usecase

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainMessage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/message"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
)

// PR23 mandatory regression test (spec D22/R-S3, owner order 2026-12-11
// 23:11): an over-quota download through the REAL download path is
// skipped. This enters at the message usecase's DownloadMedia, goes
// through the real utils.ExtractMedia (extractMediaFn is nil) and the
// real Lite guard registered exactly as cmd/rest.go registers it — no
// guard-only unit test. If upstream ever moves downloads to a path that
// skips the hook, this test goes red instead of the quota dying silently.
func TestDownloadMediaSkippedWhenTenantOverDiskQuota(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	tenants := service.NewTenantService(st)
	utils.RegisterMediaDownloadHooks(tenants.GuardMediaDownload, tenants.RecordMediaDownload)
	t.Cleanup(func() { utils.RegisterMediaDownloadHooks(nil, nil) })

	mediaDir := t.TempDir()
	oldPathMedia := config.PathMedia
	config.PathMedia = mediaDir
	t.Cleanup(func() { config.PathMedia = oldPathMedia })

	// Tenant A (device scopeDeviceA): 100-byte disk quota, 90 already used.
	planA, err := service.NewPlanService(st).CreatePlan(ctx, &store.Plan{Name: "disk-a", DiskQuotaBytes: 100})
	require.NoError(t, err)
	tenantA, _, err := tenants.CreateTenantWithAdmin(ctx, "A Co", planA.ID, nil, "a-admin", "pw", "A")
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, scopeDeviceA, tenantA.ID, ""))
	require.NoError(t, tenants.RecordMediaDownload(ctx, scopeDeviceA, filepath.Join(mediaDir, "old.jpg"), 90))

	// Tenant B (device scopeDeviceB): same quota, nothing used.
	planB, err := service.NewPlanService(st).CreatePlan(ctx, &store.Plan{Name: "disk-b", DiskQuotaBytes: 100})
	require.NoError(t, err)
	tenantB, _, err := tenants.CreateTenantWithAdmin(ctx, "B Co", planB.ID, nil, "b-admin", "pw", "B")
	require.NoError(t, err)
	require.NoError(t, st.MapDevice(ctx, scopeDeviceB, tenantB.ID, ""))

	f := newScopeFixture(t)
	f.storeChat(t, scopeDeviceA, 0)
	f.storeChat(t, scopeDeviceB, 0)
	for _, deviceID := range []string{scopeDeviceA, scopeDeviceB} {
		f.storeMessage(t, domainChatStorage.Message{
			ID:         "disk-image-1",
			DeviceID:   deviceID,
			Sender:     scopeMember.String(),
			MediaType:  "image",
			URL:        "https://mmg.whatsapp.net/v/t62.7118-24/disk.enc",
			DirectPath: "/v/t62.7118-24/disk.enc",
			MediaKey:   []byte("disk-quota-media-key-0123456789ab"),
			FileLength: 50, // 90 used + 50 incoming > 100 quota for A
		})
	}

	// A: the real download path consults the guard and skips before any
	// bytes are written; the stored message itself is untouched.
	_, err = f.service.DownloadMedia(diskQuotaContext(scopeDeviceA), domainMessage.DownloadMediaRequest{
		MessageID: "disk-image-1", Phone: scopeGroup.String(),
	})
	require.ErrorContains(t, err, "disk quota")
	var files []string
	require.NoError(t, filepath.Walk(mediaDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			files = append(files, path)
		}
		return err
	}))
	require.Empty(t, files, "over-quota download must write no file")

	// B: unaffected by A's overage — the download proceeds past the
	// guard and fails only at the (unconnected) WhatsApp client, never
	// with a quota error.
	_, err = f.service.DownloadMedia(diskQuotaContext(scopeDeviceB), domainMessage.DownloadMediaRequest{
		MessageID: "disk-image-1", Phone: scopeGroup.String(),
	})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "disk quota")
}

func diskQuotaContext(deviceID string) context.Context {
	jid, _ := types.ParseJID(deviceID)
	client := whatsmeow.NewClient(&waStore.Device{ID: &jid}, nil)
	return whatsapp.ContextWithDevice(context.Background(), whatsapp.NewDeviceInstance(deviceID, client, nil))
}
