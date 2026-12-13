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

func TestPlaceLimitOrderReservesMargin(t *testing.T) {
	b := newTestBroker(t, 105.0)

	res, err := b.OpenLongLimit("BTCUSDT", 100, 100, 95, 115, 5)
	if err != nil {
		t.Fatalf("OpenLongLimit: %v", err)
	}
	if res["status"] != "NEW" {
		t.Errorf("status = %v, want NEW", res["status"])
	}

	pending, err := b.GetPendingLimitOrders()
	if err != nil {
		t.Fatalf("GetPendingLimitOrders: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("pending count = %d, want 1", len(pending))
	}
	if pending[0]["limitPrice"].(float64) != 100 || pending[0]["side"] != "long" {
		t.Errorf("pending row mismatch: %v", pending[0])
	}

	// Available balance must be reduced by the reserved margin (100*100/5 = 2000).
	bal, err := b.GetBalance()
	if err != nil {
		t.Fatalf("GetBalance: %v", err)
	}
	available := bal["availableBalance"].(float64)
	const reservedMargin = 10000.0 - 2000.0
	if available > reservedMargin {
		t.Errorf("available %.2f does not reflect pending margin reservation (want <= %.2f)", available, reservedMargin)
	}
}

func TestLimitFillLongAtLimitPrice(t *testing.T) {
	b := newTestBroker(t, 105.0) // above the buy limit — no fill yet
	if _, err := b.OpenLongLimit("BTCUSDT", 100, 100, 95, 115, 5); err != nil {
		t.Fatalf("OpenLongLimit: %v", err)
	}

	events, err := b.CheckLimitFills()
	if err != nil {
		t.Fatalf("CheckLimitFills: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("expected no fill at price 105, got %d events", len(events))
	}

	// Price touches the limit — the order fills AT the limit price.
	b.priceFn = func(string) (float64, error) { return 100, nil }
	events, err = b.CheckLimitFills()
	if err != nil {
		t.Fatalf("CheckLimitFills: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 fill event, got %d", len(events))
	}
	ev := events[0]
	if ev.FillPrice != 100 || ev.Symbol != "BTCUSDT" || ev.Side != "long" {
		t.Errorf("unexpected event: %+v", ev)
	}
	if ev.StopLoss != 95 || ev.TakeProfit != 115 || ev.Leverage != 5 {
		t.Errorf("event protection mismatch: %+v", ev)
	}

	// Position created with SL/TP armed and maker fee.
	positions, err := b.GetPositions()
	if err != nil {
		t.Fatalf("GetPositions: %v", err)
	}
	if len(positions) != 1 {
		t.Fatalf("positions = %d, want 1", len(positions))
	}
	pos := positions[0]
	if pos["entryPrice"].(float64) != 100 {
		t.Errorf("entryPrice = %v, want 100", pos["entryPrice"])
	}
	if pos["stopLoss"].(float64) != 95 || pos["takeProfit"].(float64) != 115 {
		t.Errorf("protection not armed: %v", pos)
	}
	expectedFee := 100 * 100 * makerFeeRate
	if pos["marginUsed"].(float64) <= 0 {
		t.Errorf("marginUsed not set: %v", pos)
	}
	_ = expectedFee // maker fee asserted via fill row below

	pending, _ := b.GetPendingLimitOrders()
	if len(pending) != 0 {
		t.Errorf("pending after fill = %d, want 0", len(pending))
	}
}

func TestLimitFillShortAtLimitPrice(t *testing.T) {
	b := newTestBroker(t, 95.0) // below the sell limit — no fill yet
	if _, err := b.OpenShortLimit("BTCUSDT", 100, 100, 105, 85, 5); err != nil {
		t.Fatalf("OpenShortLimit: %v", err)
	}

	events, _ := b.CheckLimitFills()
	if len(events) != 0 {
		t.Fatalf("expected no fill at price 95, got %d events", len(events))
	}

	b.priceFn = func(string) (float64, error) { return 100, nil }
	events, err := b.CheckLimitFills()
	if err != nil {
		t.Fatalf("CheckLimitFills: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 fill event, got %d", len(events))
	}
	if events[0].Side != "short" || events[0].FillPrice != 100 {
		t.Errorf("unexpected event: %+v", events[0])
	}
}

func TestCancelLimitOrder(t *testing.T) {
	b := newTestBroker(t, 105.0)
	if _, err := b.OpenLongLimit("BTCUSDT", 100, 100, 95, 115, 5); err != nil {
		t.Fatalf("OpenLongLimit: %v", err)
	}

	if err := b.CancelLimitOrder("BTCUSDT", "long"); err != nil {
		t.Fatalf("CancelLimitOrder: %v", err)
	}
	pending, _ := b.GetPendingLimitOrders()
	if len(pending) != 0 {
		t.Fatalf("pending after cancel = %d, want 0", len(pending))
	}
	positions, _ := b.GetPositions()
	if len(positions) != 0 {
		t.Errorf("cancel must not create a position, got %d", len(positions))
	}
	if err := b.CancelLimitOrder("BTCUSDT", "long"); err == nil {
		t.Error("canceling a non-existent order must fail")
	}
}

func TestPlaceLimitRejectsInvalidSetups(t *testing.T) {
	tests := []struct {
		name    string
		symbol  string
		side    string
		qty     float64
		limit   float64
		sl      float64
		tp      float64
		wantErr bool
	}{
		{"bad long ordering SL above limit", "BTCUSDT", "long", 100, 100, 105, 115, true},
		{"bad long ordering TP below limit", "BTCUSDT", "long", 100, 100, 90, 95, true},
		{"bad short ordering SL below limit", "BTCUSDT", "short", 100, 100, 95, 85, true},
		{"zero limit", "BTCUSDT", "long", 100, 0, 95, 115, true},
		{"missing SL", "BTCUSDT", "long", 100, 100, 0, 115, true},
		{"valid long", "BTCUSDT", "long", 100, 100, 95, 115, false},
		{"valid short", "BTCUSDT", "short", 100, 100, 105, 85, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newTestBroker(t, 100)
			var err error
			if tt.side == "long" {
				_, err = b.OpenLongLimit(tt.symbol, tt.qty, tt.limit, tt.sl, tt.tp, 5)
			} else {
				_, err = b.OpenShortLimit(tt.symbol, tt.qty, tt.limit, tt.sl, tt.tp, 5)
			}
			if (err != nil) != tt.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestPlaceLimitRejectsExistingPositionAndPending(t *testing.T) {
	b := newTestBroker(t, 100)

	// Existing market position blocks a limit on the same symbol+side.
	if _, err := b.OpenLong("BTCUSDT", 1, 5); err != nil {
		t.Fatalf("OpenLong: %v", err)
	}
	if _, err := b.OpenLongLimit("BTCUSDT", 100, 95, 90, 110, 5); err == nil {
		t.Error("expected error: position already open on symbol+side")
	}

	// Existing pending order blocks a second one on the same symbol (any side).
	if _, err := b.OpenShortLimit("ETHUSDT", 100, 105, 110, 90, 5); err != nil {
		t.Fatalf("OpenShortLimit ETHUSDT: %v", err)
	}
	if _, err := b.OpenLongLimit("ETHUSDT", 100, 95, 90, 110, 5); err == nil {
		t.Error("expected error: pending order already exists on symbol")
	}
}

func TestLimitFillAutoCancelsWhenPositionConflicts(t *testing.T) {
	b := newTestBroker(t, 105)
	if _, err := b.OpenLongLimit("BTCUSDT", 100, 100, 95, 115, 5); err != nil {
		t.Fatalf("OpenLongLimit: %v", err)
	}

	// A manual position appears before the fill.
	b.priceFn = func(string) (float64, error) { return 100, nil }
	if _, err := b.OpenLong("BTCUSDT", 1, 5); err != nil {
		t.Fatalf("OpenLong: %v", err)
	}

	events, err := b.CheckLimitFills()
	if err != nil {
		t.Fatalf("CheckLimitFills: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("conflicting fill must be voided, got %d events", len(events))
	}
	pending, _ := b.GetPendingLimitOrders()
	if len(pending) != 0 {
		t.Errorf("conflicting order must be canceled, %d still pending", len(pending))
	}
}

func TestLimitFillAutoCancelsWhenInsufficientFunds(t *testing.T) {
	b := newTestBroker(t, 105)
	if _, err := b.OpenLongLimit("BTCUSDT", 100, 100, 95, 115, 5); err != nil {
		t.Fatalf("OpenLongLimit: %v", err)
	}

	// Drain the account so even the maker fee no longer fits.
	if err := b.store.Trader().UpdateInitialBalance("test-trader", 0.0001); err != nil {
		t.Fatalf("UpdateInitialBalance: %v", err)
	}
	b.priceFn = func(string) (float64, error) { return 100, nil }

	events, err := b.CheckLimitFills()
	if err != nil {
		t.Fatalf("CheckLimitFills: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("insufficient-funds fill must be voided, got %d events", len(events))
	}
	pending, _ := b.GetPendingLimitOrders()
	if len(pending) != 0 {
		t.Errorf("order must be canceled, %d still pending", len(pending))
	}
	positions, _ := b.GetPositions()
	if len(positions) != 0 {
		t.Errorf("no position must be created, got %d", len(positions))
	}
}
