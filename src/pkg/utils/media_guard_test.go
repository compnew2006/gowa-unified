package utils

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"go.mau.fi/whatsmeow"
	waE2E "go.mau.fi/whatsmeow/binary/proto"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// PR23 (spec D22/R-S3, D30 exception): the Lite-registered guard hook in
// the media-download path. These tests pin the hook surface inside
// ExtractMedia itself: consulted before any bytes are written, recorder
// called with the stored path + actual size after a successful download,
// transient send-items downloads exempt.

func TestExtractMediaGuardBlocksBeforeDownload(t *testing.T) {
	dir := t.TempDir()
	downloaded := false
	RegisterMediaDownloadHooks(
		func(_ context.Context, deviceID string, size int64) error {
			if deviceID != "628111@s.whatsapp.net" || size != 50 {
				t.Errorf("guard got device=%q size=%d, want 628111@s.whatsapp.net/50", deviceID, size)
			}
			return errors.New("disk quota exceeded")
		},
		func(_ context.Context, _, _ string, _ int64) error {
			t.Error("recorder must not run for a skipped download")
			return nil
		},
	)
	t.Cleanup(func() { RegisterMediaDownloadHooks(nil, nil) })

	jid, _ := types.ParseJID("628111@s.whatsapp.net")
	_, err := extractMedia(context.Background(), &jid, dir,
		&waE2E.ImageMessage{FileLength: proto.Uint64(50), DirectPath: proto.String("/v/img")},
		func(_ context.Context, _ whatsmeow.File) error {
			downloaded = true
			return nil
		})
	if err == nil || err.Error() != "disk quota exceeded" {
		t.Fatalf("extractMedia error = %v, want the guard's skip error", err)
	}
	if downloaded {
		t.Fatal("download ran despite the guard refusing")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("storage dir has %d entries, want none (skip before bytes written)", len(entries))
	}
}

func TestExtractMediaRecordsStoredFileAfterDownload(t *testing.T) {
	dir := t.TempDir()
	var recDevice, recPath string
	var recSize int64
	RegisterMediaDownloadHooks(
		func(_ context.Context, _ string, _ int64) error { return nil },
		func(_ context.Context, deviceID, path string, size int64) error {
			recDevice, recPath, recSize = deviceID, path, size
			return nil
		},
	)
	t.Cleanup(func() { RegisterMediaDownloadHooks(nil, nil) })

	jid, _ := types.ParseJID("628222@s.whatsapp.net")
	extracted, err := extractMedia(context.Background(), &jid, dir,
		&waE2E.ImageMessage{FileLength: proto.Uint64(4), DirectPath: proto.String("/v/img")},
		func(_ context.Context, w whatsmeow.File) error {
			_, err := w.Write([]byte("jpeg"))
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
	if recDevice != "628222@s.whatsapp.net" || recPath != extracted.MediaPath || recSize != 4 {
		t.Fatalf("recorded device=%q path=%q size=%d, want 628222@s.whatsapp.net/%q/4",
			recDevice, recPath, recSize, extracted.MediaPath)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.Base(extracted.MediaPath))); err != nil {
		t.Fatal(err)
	}
}

func TestExtractMediaSendItemsExemptFromGuard(t *testing.T) {
	// Forwarding downloads into statics/senditems and deletes the file
	// right after re-upload: transient working storage, not inbound
	// tenant media (same rationale as PR14's dedup exclusion).
	dir := t.TempDir()
	old := config.PathSendItems
	config.PathSendItems = dir
	t.Cleanup(func() { config.PathSendItems = old })
	RegisterMediaDownloadHooks(
		func(_ context.Context, _ string, _ int64) error {
			t.Error("guard must not run for send-items downloads")
			return errors.New("disk quota exceeded")
		},
		func(_ context.Context, _, _ string, _ int64) error {
			t.Error("recorder must not run for send-items downloads")
			return nil
		},
	)
	t.Cleanup(func() { RegisterMediaDownloadHooks(nil, nil) })

	jid, _ := types.ParseJID("628111@s.whatsapp.net")
	_, err := extractMedia(context.Background(), &jid, dir,
		&waE2E.ImageMessage{FileLength: proto.Uint64(4), DirectPath: proto.String("/v/img")},
		func(_ context.Context, w whatsmeow.File) error {
			_, err := w.Write([]byte("jpeg"))
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
}
