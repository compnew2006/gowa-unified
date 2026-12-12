package whatsapp

import (
	"context"
	"errors"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/binary/proto"
	waStore "go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// PR23 (spec D22/R-S3): when the disk-quota guard skips an inbound
// download, the message is still stored/forwarded — only the media is
// unavailable. buildMediaFields is the inbound webhook-payload path; a
// guard refusal must behave like any other download failure there.
func TestBuildMediaFieldsSkipsMediaWhenGuardRefuses(t *testing.T) {
	oldAuto := config.WhatsappAutoDownloadMedia
	config.WhatsappAutoDownloadMedia = true
	t.Cleanup(func() { config.WhatsappAutoDownloadMedia = oldAuto })

	consulted := false
	utils.RegisterMediaDownloadHooks(
		func(_ context.Context, deviceID string, size int64) error {
			consulted = true
			if deviceID != "628111@s.whatsapp.net" {
				t.Errorf("guard device = %q, want the receiving device", deviceID)
			}
			return errors.New("disk quota exceeded")
		},
		nil,
	)
	t.Cleanup(func() { utils.RegisterMediaDownloadHooks(nil, nil) })

	jid, _ := types.ParseJID("628111@s.whatsapp.net")
	client := &whatsmeow.Client{Store: &waStore.Device{ID: &jid}}
	msg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption:    proto.String("hello"),
		FileLength: proto.Uint64(50),
		DirectPath: proto.String("/v/img"),
	}}
	payload := map[string]any{"message": "hello"}
	buildMediaFields(context.Background(), client, msg, func(key string, value any) {
		payload[key] = value
	}, "msg-1")
	if !consulted {
		t.Fatal("inbound download path never consulted the guard hook")
	}
	// v10 buildMediaFields marks a failed download as an explicit nil
	// media field; the skipped file itself must not be attached.
	if payload["image"] != nil {
		t.Fatalf("payload carries skipped media: %v", payload["image"])
	}
	if payload["message"] != "hello" {
		t.Fatalf("message body lost: %v", payload)
	}
}
