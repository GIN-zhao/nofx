// Limit (maker) order support for the paper broker. Orders rest in the
// trader_orders ledger as Type=LIMIT / Status=NEW rows; the fill check
// converts them into positions with SL/TP armed atomically.
package paper

import (
	"fmt"
	"time"

	"nofx/logger"
	"nofx/store"
	"nofx/trader/types"
)

var _ types.LimitOrderTrader = (*Broker)(nil)

// OpenLongLimit places a resting buy limit order (below market).
func (b *Broker) OpenLongLimit(symbol string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error) {
	return b.placeLimit(symbol, "LONG", quantity, limitPrice, stopLoss, takeProfit, leverage)
}

// OpenShortLimit places a resting sell limit order (above market).
func (b *Broker) OpenShortLimit(symbol string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error) {
	return b.placeLimit(symbol, "SHORT", quantity, limitPrice, stopLoss, takeProfit, leverage)
}

// placeLimit validates and persists a resting limit order. Caller-facing;
// takes b.mu itself.
func (b *Broker) placeLimit(symbol, side string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.placeLimitLocked(symbol, side, quantity, limitPrice, stopLoss, takeProfit, leverage)
}

// placeLimitLocked performs the placement. Caller must hold b.mu.
func (b *Broker) placeLimitLocked(symbol, side string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error) {
	if quantity <= 0 || leverage <= 0 || limitPrice <= 0 {
		return nil, fmt.Errorf("paper: invalid limit order %s %s qty=%.8f px=%.2f lev=%d", symbol, side, quantity, limitPrice, leverage)
	}
	if stopLoss <= 0 || takeProfit <= 0 {
		return nil, fmt.Errorf("paper: limit order %s %s needs both SL and TP", symbol, side)
	}
	if side == "LONG" && !(stopLoss < limitPrice && limitPrice < takeProfit) {
		return nil, fmt.Errorf("paper: long limit %s ordering invalid: SL %.2f < entry %.2f < TP %.2f", symbol, stopLoss, limitPrice, takeProfit)
	}
	if side == "SHORT" && !(takeProfit < limitPrice && limitPrice < stopLoss) {
		return nil, fmt.Errorf("paper: short limit %s ordering invalid: TP %.2f < entry %.2f < SL %.2f", symbol, takeProfit, limitPrice, stopLoss)
	}

	existing, err := b.store.Position().GetOpenPositionBySymbol(b.traderID, symbol, side)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return nil, fmt.Errorf("paper: %s already has an open %s position", symbol, side)
	}

	pending, err := b.store.Order().GetPendingLimitOrders(b.traderID)
	if err != nil {
		return nil, err
	}
	for _, o := range pending {
		if o.Symbol == symbol {
			return nil, fmt.Errorf("paper: %s already has a pending limit order (%s)", symbol, o.ExchangeOrderID)
		}
	}

	// The order reserves margin (already reflected in balance via
	// pendingMargin); the maker fee must still fit in what's left.
	bal, err := b.balance()
	if err != nil {
		return nil, err
	}
	available, _ := bal["availableBalance"].(float64)
	fee := quantity * limitPrice * makerFeeRate
	if available < fee {
		return nil, fmt.Errorf("paper: insufficient balance for %s limit fee %.4f, available %.2f", symbol, fee, available)
	}

	nowMs := time.Now().UTC().UnixMilli()
	order := &store.TraderOrder{
		TraderID:        b.traderID,
		ExchangeID:      exchangeID,
		ExchangeType:    exchangeID,
		ExchangeOrderID: fmt.Sprintf("paper_limit_%s_%s_%d", symbol, side, nowMs),
		Symbol:          symbol,
		Side:            buySideFor(side),
		PositionSide:    side,
		Type:            "LIMIT",
		TimeInForce:     "GTC",
		Quantity:        quantity,
		Price:           limitPrice,
		StopPrice:       stopLoss,
		TakeProfitPrice: takeProfit,
		Status:          "NEW",
		Leverage:        leverage,
		OrderAction:     openActionFor(side),
		CreatedAt:       nowMs,
		UpdatedAt:       nowMs,
	}
	if err := b.store.Order().CreateOrder(order); err != nil {
		return nil, fmt.Errorf("paper: record limit order: %w", err)
	}

	logger.Infof("🧾 [PAPER] Limit %s %s placed: %.8f @ %.2f (lev %dx, SL %.2f, TP %.2f)",
		symbol, side, quantity, limitPrice, leverage, stopLoss, takeProfit)
	return map[string]interface{}{
		"orderId":   order.ExchangeOrderID,
		"symbol":    symbol,
		"side":      side,
		"price":     limitPrice,
		"quantity":  quantity,
		"leverage":  leverage,
		"stopLoss":  stopLoss,
		"takeProfit": takeProfit,
		"status":    "NEW",
	}, nil
}

// GetPendingLimitOrders returns unfilled limit orders in the standard map shape.
func (b *Broker) GetPendingLimitOrders() ([]map[string]interface{}, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	orders, err := b.store.Order().GetPendingLimitOrders(b.traderID)
	if err != nil {
		return nil, err
	}
	result := make([]map[string]interface{}, 0, len(orders))
	for _, o := range orders {
		result = append(result, map[string]interface{}{
			"symbol":     o.Symbol,
			"side":       lowerSide(o.PositionSide),
			"limitPrice": o.Price,
			"quantity":   o.Quantity,
			"leverage":   o.Leverage,
			"stopLoss":   o.StopPrice,
			"takeProfit": o.TakeProfitPrice,
			"createdAt":  o.CreatedAt,
			"orderId":    o.ExchangeOrderID,
		})
	}
	return result, nil
}

// CancelLimitOrder cancels the resting limit order on symbol (side
// "long"/"short" narrows the match; "" matches either).
func (b *Broker) CancelLimitOrder(symbol, side string) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	orders, err := b.store.Order().GetPendingLimitOrders(b.traderID)
	if err != nil {
		return err
	}
	for _, o := range orders {
		if o.Symbol != symbol {
			continue
		}
		if side != "" && !equalsIgnoreCaseSide(o.PositionSide, side) {
			continue
		}
		if err := b.store.Order().UpdateOrderStatus(o.ID, "CANCELED", 0, 0, 0); err != nil {
			return err
		}
		logger.Infof("🚫 [PAPER] Limit order canceled: %s %s @ %.2f", symbol, o.PositionSide, o.Price)
		return nil
	}
	return fmt.Errorf("paper: no pending limit order on %s %s", symbol, side)
}

func equalsIgnoreCaseSide(orderSide, want string) bool {
	if orderSide == "LONG" {
		return want == "long" || want == "LONG"
	}
	return want == "short" || want == "SHORT"
}

// CheckLimitFills evaluates resting limit orders against the live price and
// fills the ones whose trigger crossed. Positions are created with SL/TP
// already armed (the order carries them), so no follow-up protection call is
// needed.
func (b *Broker) CheckLimitFills() ([]types.LimitFillEvent, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	orders, err := b.store.Order().GetPendingLimitOrders(b.traderID)
	if err != nil {
		return nil, err
	}

	events := make([]types.LimitFillEvent, 0)
	for _, o := range orders {
		price, err := b.GetMarketPrice(o.Symbol)
		if err != nil || price <= 0 {
			continue
		}

		fills := false
		switch o.PositionSide {
		case "LONG": // buy limit
			fills = price <= o.Price
		case "SHORT": // sell limit
			fills = price >= o.Price
		}
		if !fills {
			continue
		}

		if event, canceled, err := b.fillLimitOrder(o); err != nil {
			logger.Errorf("🧾 [PAPER] limit fill failed for %s %s: %v", o.Symbol, o.PositionSide, err)
		} else if canceled {
			logger.Infof("🚫 [PAPER] limit order %s auto-canceled (%s)", o.ExchangeOrderID, err)
		} else {
			events = append(events, event)
		}
	}
	return events, nil
}

// fillLimitOrder converts a triggered order into a position. Caller must
// hold b.mu. canceled=true means the order was voided (conflict or funds).
func (b *Broker) fillLimitOrder(o *store.TraderOrder) (types.LimitFillEvent, bool, error) {
	event := types.LimitFillEvent{
		Symbol:     o.Symbol,
		Side:       lowerSide(o.PositionSide),
		FillPrice:  o.Price,
		Quantity:   o.Quantity,
		Leverage:   o.Leverage,
		StopLoss:   o.StopPrice,
		TakeProfit: o.TakeProfitPrice,
		OrderID:    o.ExchangeOrderID,
	}

	// Guard: a position appeared meanwhile (manual trade) — void the order.
	existing, err := b.store.Position().GetOpenPositionBySymbol(b.traderID, o.Symbol, o.PositionSide)
	if err != nil {
		return event, false, err
	}
	if existing != nil {
		if err := b.store.Order().UpdateOrderStatus(o.ID, "CANCELED", 0, 0, 0); err != nil {
			return event, false, err
		}
		return event, true, fmt.Errorf("position already open")
	}

	// Guard: margin already reserved by the order, but the maker fee must fit.
	bal, err := b.balance()
	if err != nil {
		return event, false, err
	}
	available, _ := bal["availableBalance"].(float64)
	fee := o.Quantity * o.Price * makerFeeRate
	if available < fee {
		if err := b.store.Order().UpdateOrderStatus(o.ID, "CANCELED", 0, 0, 0); err != nil {
			return event, false, err
		}
		return event, true, fmt.Errorf("insufficient balance for fee")
	}

	nowMs := time.Now().UTC().UnixMilli()
	pos := &store.TraderPosition{
		TraderID:           b.traderID,
		ExchangeID:         exchangeID,
		ExchangeType:       exchangeID,
		ExchangePositionID: fmt.Sprintf("paper_limit_%s_%s_%d", o.Symbol, o.PositionSide, nowMs),
		Symbol:             o.Symbol,
		Side:               o.PositionSide,
		Quantity:           o.Quantity,
		EntryPrice:         o.Price,
		EntryOrderID:       o.ExchangeOrderID,
		EntryTime:          nowMs,
		StopLoss:           o.StopPrice,
		TakeProfit:         o.TakeProfitPrice,
		Fee:                fee,
		Leverage:           o.Leverage,
		Source:             "paper_limit",
		CreatedAt:          nowMs,
		UpdatedAt:          nowMs,
	}
	if err := b.store.Position().CreateOpenPosition(pos); err != nil {
		return event, false, fmt.Errorf("paper: create limit position: %w", err)
	}
	if err := b.store.Order().UpdateOrderStatus(o.ID, "FILLED", o.Quantity, o.Price, fee); err != nil {
		return event, false, err
	}
	if err := b.recordFill(o, o.Price, o.Quantity, fee, 0, true); err != nil {
		return event, false, err
	}

	logger.Infof("🧾 [PAPER] Limit filled %s %s: %.8f @ %.2f (lev %dx, SL %.2f, TP %.2f, fee %.4f)",
		o.Symbol, o.PositionSide, o.Quantity, o.Price, o.Leverage, o.StopPrice, o.TakeProfitPrice, fee)
	return event, false, nil
}

// PendingLimitOrderCount returns the number of resting limit orders (used by
// the trader loop for max-position accounting).
func (b *Broker) PendingLimitOrderCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	orders, err := b.store.Order().GetPendingLimitOrders(b.traderID)
	if err != nil {
		return 0
	}
	return len(orders)
}
