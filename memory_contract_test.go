package pulse_test

import (
	"testing"
	"time"

	"fletch.page/pulse"
	"fletch.page/pulse/pulsetest"
)

func TestMemoryStoreContract(t *testing.T) {
	pulsetest.StoreContract(t, func(*testing.T) pulse.Store {
		now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
		return pulse.NewMemoryStore(pulse.WithStoreClock(func() time.Time { return now }))
	})
}
