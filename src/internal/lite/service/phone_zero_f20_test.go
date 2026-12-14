package service

import (
	"testing"
	"time"
)

// F-20: a local number without its country code must never become a
// JID (it would message a different person), in normalization or in
// schedule creation.
func TestPhoneLeadingZeroF20(t *testing.T) {
	for _, raw := range []string{"01001234567", "0501234567", "+01001234567", "00966501234567"} {
		if got := normalizeWhatsAppJID(raw); got != "" {
			t.Errorf("normalizeWhatsAppJID(%q) = %q, want \"\"", raw, got)
		}
	}
	if got := normalizeWhatsAppJID("+966 50 123 4567"); got != "966501234567@s.whatsapp.net" {
		t.Errorf("international number = %q", got)
	}
	if got := normalizeWhatsAppJID("0@s.whatsapp.net"); got != "0@s.whatsapp.net" {
		t.Errorf("explicit PSA JID = %q", got)
	}

	now := time.Now().UTC()
	_, err := validateScheduleInput(CreateScheduleInput{
		Phone:       "01001234567",
		Message:     "hi",
		ScheduledAt: now.Add(time.Hour).Format(time.RFC3339),
	}, false, now)
	if err == nil {
		t.Fatal("schedule to a local number must be rejected")
	}
	if _, err := validateScheduleInput(CreateScheduleInput{
		Phone:       "201001234567",
		Message:     "hi",
		ScheduledAt: now.Add(time.Hour).Format(time.RFC3339),
	}, false, now); err != nil {
		t.Fatalf("schedule to a full international number rejected: %v", err)
	}
}
