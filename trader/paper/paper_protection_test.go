package paper

import (
	"testing"

	"nofx/store"
)

// newTestBroker builds a paper broker over a temp SQLite store with a
// trader row (initial balance 10000 USDT) and an injectable price function.
func newTestBroker(t *testing.T, price float64) *Broker {
	t.Helper()
	st, err := store.New(t.TempDir() + "/paper_test.db")
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if err := st.Trader().Create(&store.Trader{ID: "test-trader", Name: "test", InitialBalance: 10000}); err != nil {
		t.Fatalf("create trader: %v", err)
	}
	b := New(st, "test-trader")
	b.priceFn = func(string) (float64, error) { return price, nil }
	return b
}

// TestProtectionPartialUpdate verifies the moving-stop contract the AI adjust
// action relies on: setting one leg keeps the other, values persist in
// GetPositions, and createdTime is the real entry time.
func TestProtectionPartialUpdate(t *testing.T) {
	b := newTestBroker(t, 100)
	if _, err := b.OpenLong("BTCUSDT", 1, 5); err != nil {
		t.Fatalf("OpenLong: %v", err)
	}
	if err := b.SetStopLoss("BTCUSDT", "LONG", 0, 95); err != nil {
		t.Fatalf("SetStopLoss: %v", err)
	}
	if err := b.SetTakeProfit("BTCUSDT", "LONG", 0, 115); err != nil {
		t.Fatalf("SetTakeProfit: %v", err)
	}

	// Trail the stop up — the take-profit leg must survive.
	if err := b.SetStopLoss("BTCUSDT", "LONG", 0, 98); err != nil {
		t.Fatalf("SetStopLoss (trail): %v", err)
	}

	positions, err := b.GetPositions()
	if err != nil {
		t.Fatalf("GetPositions: %v", err)
	}
	if len(positions) != 1 {
		t.Fatalf("positions = %d, want 1", len(positions))
	}
	pos := positions[0]
	if pos["stopLoss"].(float64) != 98 {
		t.Errorf("stopLoss = %v, want 98", pos["stopLoss"])
	}
	if pos["takeProfit"].(float64) != 115 {
		t.Errorf("takeProfit = %v, want 115 (untouched leg must survive)", pos["takeProfit"])
	}
	if pos["createdTime"].(int64) <= 0 {
		t.Errorf("createdTime = %v, want the real entry time", pos["createdTime"])
	}

	// Zero means "keep the current value", not "clear the leg".
	if err := b.SetStopLoss("BTCUSDT", "LONG", 0, 0); err != nil {
		t.Fatalf("SetStopLoss(0): %v", err)
	}
	positions, _ = b.GetPositions()
	if positions[0]["stopLoss"].(float64) != 98 {
		t.Errorf("zero update must keep the leg, got %v", positions[0]["stopLoss"])
	}

	// No position on the symbol+side → error.
	if err := b.SetStopLoss("ETHUSDT", "LONG", 0, 100); err == nil {
		t.Error("adjusting protection on a non-existent position must fail")
	}
}

// TestCheckStopsUsesMovedStop verifies a trailed stop actually triggers at
// the new level (moving stops must move the exit).
func TestCheckStopsUsesMovedStop(t *testing.T) {
	b := newTestBroker(t, 100)
	if _, err := b.OpenLong("BTCUSDT", 1, 5); err != nil {
		t.Fatalf("OpenLong: %v", err)
	}
	if err := b.SetStopLoss("BTCUSDT", "LONG", 0, 98); err != nil {
		t.Fatalf("SetStopLoss: %v", err)
	}

	// Price at 100 — above the moved stop, nothing triggers.
	events, err := b.CheckStops()
	if err != nil {
		t.Fatalf("CheckStops: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected no trigger at price 100, got %d", len(events))
	}

	// Price crosses the moved stop — closes at the moved level.
	b.priceFn = func(string) (float64, error) { return 97.9, nil }
	events, err = b.CheckStops()
	if err != nil {
		t.Fatalf("CheckStops: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 stop event, got %d", len(events))
	}
	if events[0].CloseType != "stop_loss" || events[0].ExitPrice != 98 {
		t.Errorf("unexpected event: %+v", events[0])
	}
}
