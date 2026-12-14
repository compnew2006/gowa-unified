package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A panicking background iteration is recovered and logged; the
// next iteration still runs.
func TestRunBackgroundTickRecoversPanic(t *testing.T) {
	ran := 0
	runBackgroundTick("test", func() { panic("boom") })
	runBackgroundTick("test", func() { ran++ })
	require.Equal(t, 1, ran)
}
