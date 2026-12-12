// L-17: stopLite is the one Lite cleanup for every restServer exit
// (deferred at registration, explicit on signal/listen-error). It
// stops producers/jobs in order, closes the store last, and runs
// once however many exits call it.
package cmd

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	liteservice "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/service"
	litestore "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	litews "github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ws"
	"github.com/stretchr/testify/require"
)

func TestStopLiteStopsJobsOnceAndClosesStoreLast(t *testing.T) {
	// Save/restore the Lite globals (serial test; see AGENTS.md).
	oldStore, oldHub, oldIngest := liteStore, liteWSHub, liteEventIngest
	oldBH, oldDedup, oldQuota := liteBusinessHoursStop, liteDedupStop, liteDiskQuotaStop
	oldBackup, oldRating := liteBackupStop, liteCloseRatingStop
	t.Cleanup(func() {
		liteStore, liteWSHub, liteEventIngest = oldStore, oldHub, oldIngest
		liteBusinessHoursStop, liteDedupStop, liteDiskQuotaStop = oldBH, oldDedup, oldQuota
		liteBackupStop, liteCloseRatingStop = oldBackup, oldRating
		liteShutdownOnce = sync.Once{}
	})
	liteShutdownOnce = sync.Once{}

	st, err := litestore.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	liteStore = st
	// Real ingest (unstarted, empty queue) and hub (no clients): both
	// Stop cleanly with nil dependencies and sit between the recorded
	// stops in stopLite's order.
	liteEventIngest = liteservice.NewEventIngest(nil, nil, nil)
	liteWSHub = litews.NewHub(nil, nil, nil)

	var order []string
	record := func(name string) func() {
		return func() {
			// The store must still be open while any job stops.
			_, err := st.ListTenants(context.Background())
			require.NoError(t, err, "store closed before %s stopped", name)
			order = append(order, name)
		}
	}
	liteCloseRatingStop = record("rating")
	liteBusinessHoursStop = record("business-hours")
	liteDedupStop = record("dedup")
	liteDiskQuotaStop = record("disk-quota")
	liteBackupStop = record("backup")

	stopLite()
	stopLite() // second exit path: once-only, no double stop

	require.Equal(t,
		[]string{"rating", "business-hours", "dedup", "disk-quota", "backup"},
		order)
	_, err = st.ListTenants(context.Background())
	require.ErrorContains(t, err, "closed", "stopLite must close the lite store")
}

func TestStopLiteNilSafeWhenLiteDisabled(t *testing.T) {
	oldStore, oldHub, oldIngest := liteStore, liteWSHub, liteEventIngest
	oldBH, oldDedup, oldQuota := liteBusinessHoursStop, liteDedupStop, liteDiskQuotaStop
	oldBackup, oldRating := liteBackupStop, liteCloseRatingStop
	t.Cleanup(func() {
		liteStore, liteWSHub, liteEventIngest = oldStore, oldHub, oldIngest
		liteBusinessHoursStop, liteDedupStop, liteDiskQuotaStop = oldBH, oldDedup, oldQuota
		liteBackupStop, liteCloseRatingStop = oldBackup, oldRating
		liteShutdownOnce = sync.Once{}
	})
	liteShutdownOnce = sync.Once{}
	liteStore, liteWSHub, liteEventIngest = nil, nil, nil
	liteBusinessHoursStop, liteDedupStop, liteDiskQuotaStop = nil, nil, nil
	liteBackupStop, liteCloseRatingStop = nil, nil

	stopLite() // failed registerLiteAPI leaves every global nil
}
