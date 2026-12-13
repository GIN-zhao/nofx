// Resting limit (maker) orders for the OKX live broker. SL/TP ride along via
// attachAlgoOrds, so protection arms the moment the entry fills (and dies
// with the order if it is canceled). Intent rows are persisted locally so
// fills are detected across restarts.
package okxlive

import (
	"fmt"
	"math"
	"strings"
	"time"

	"nofx/logger"
	"nofx/market"
	"nofx/store"
	"nofx/trader/types"
)

var _ types.LimitOrderTrader = (*Broker)(nil)

const clOrdIDPrefix = "nofxlmt"

// OpenLongLimit places a resting buy limit order with SL/TP attached.
func (b *Broker) OpenLongLimit(symbol string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error) {
	return b.placeLimit(symbol, "long", quantity, limitPrice, stopLoss, takeProfit, leverage)
}

// OpenShortLimit places a resting sell limit order with SL/TP attached.
func (b *Broker) OpenShortLimit(symbol string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error) {
	return b.placeLimit(symbol, "short", quantity, limitPrice, stopLoss, takeProfit, leverage)
}

func (b *Broker) requireLimitStore() error {
	if b.store == nil {
		return fmt.Errorf("okxlive: limit orders need Store+TraderID wiring (config missing)")
	}
	return nil
}

func (b *Broker) limitExchangeID() string {
	if b.demo {
		return "okx_demo"
	}
	return "okx"
}

func (b *Broker) placeLimit(symbol, posSide string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error) {
	if err := b.requireLimitStore(); err != nil {
		return nil, err
	}
	if quantity <= 0 || leverage <= 0 || limitPrice <= 0 || stopLoss <= 0 || takeProfit <= 0 {
		return nil, fmt.Errorf("okxlive: invalid limit order %s %s qty=%.8f px=%.2f sl=%.2f tp=%.2f lev=%d",
			symbol, posSide, quantity, limitPrice, stopLoss, takeProfit, leverage)
	}
	// Attached-SL sanity: a long's stop must sit below the entry trigger, a
	// short's above (OKX rejects otherwise).
	if posSide == "long" && stopLoss >= limitPrice {
		return nil, fmt.Errorf("okxlive: long SL %.2f must be below limit %.2f", stopLoss, limitPrice)
	}
	if posSide == "short" && stopLoss <= limitPrice {
		return nil, fmt.Errorf("okxlive: short SL %.2f must be above limit %.2f", stopLoss, limitPrice)
	}

	instID := market.ToOKXInstID(symbol)
	inst, err := b.getInstrument(symbol)
	if err != nil {
		return nil, err
	}
	contracts, err := contractsForQuantity(quantity, inst)
	if err != nil {
		return nil, err
	}
	px := roundToTick(limitPrice, inst.TickSz)

	_ = b.cancelAlgos(symbol, posSide) // stale protection from a previous position
	if err := b.setLeverage(instID, leverage); err != nil {
		logger.Warnf("  ⚠️ [OKX Live] set leverage %dx on %s: %v", leverage, instID, err)
	}

	clOrdID := fmt.Sprintf("%s%d", clOrdIDPrefix, time.Now().UTC().UnixMilli())
	body := map[string]any{
		"instId":  instID,
		"tdMode":  b.marginMode(),
		"side":    openSide(posSide),
		"posSide": posSide,
		"ordType": "limit",
		"sz":      formatContracts(contracts, inst),
		"px":      formatPrice(px),
		"clOrdId": clOrdID,
		"attachAlgoOrds": []map[string]any{{
			"slTriggerPx": formatPrice(roundToTick(stopLoss, inst.TickSz)),
			"slOrdPx":     "-1", // market fill on trigger
			"tpTriggerPx": formatPrice(roundToTick(takeProfit, inst.TickSz)),
			"tpOrdPx":     "-1",
		}},
	}

	var results []struct {
		OrdId  string `json:"ordId"`
		ClOrdId string `json:"clOrdId"`
		SCode  string `json:"sCode"`
		SMsg   string `json:"sMsg"`
	}
	if err := b.post(pathOrder, body, &results); err != nil {
		return nil, fmt.Errorf("limit %s %s: %w", posSide, instID, err)
	}
	if len(results) == 0 || results[0].SCode != "0" {
		msg := "unknown error"
		if len(results) > 0 {
			msg = results[0].SMsg
		}
		return nil, fmt.Errorf("limit %s %s rejected: %s", posSide, instID, msg)
	}
	ordID := results[0].OrdId
	if ordID == "" {
		ordID = clOrdID
	}

	if err := b.persistLimitIntent(ordID, symbol, posSide, quantity, px, stopLoss, takeProfit, leverage, clOrdID); err != nil {
		// The order is live on OKX; persist failure only degrades fill
		// detection — surface it loudly but keep the placement result.
		logger.Errorf("  ⚠️ [OKX Live] persist limit intent %s: %v", ordID, err)
	}

	logger.Infof("🧾 [OKX Live] limit %s %s placed: %.8g contracts @ %.8g (lev %dx, SL %.8g TP %.8g, algo attached, ord %s)",
		posSide, instID, contracts, px, leverage, stopLoss, takeProfit, ordID)
	return map[string]interface{}{
		"orderId":   ordID,
		"symbol":    symbol,
		"side":      posSide,
		"price":     px,
		"quantity":  quantity,
		"leverage":  leverage,
		"stopLoss":  stopLoss,
		"takeProfit": takeProfit,
		"status":    "NEW",
	}, nil
}

// persistLimitIntent stores the local NEW row used for fill detection.
func (b *Broker) persistLimitIntent(ordID, symbol, posSide string, quantity, px, stopLoss, takeProfit float64, leverage int, clOrdID string) error {
	nowMs := time.Now().UTC().UnixMilli()
	side := "LONG"
	if posSide == "short" {
		side = "SHORT"
	}
	return b.store.Order().CreateOrder(&store.TraderOrder{
		TraderID:        b.traderID,
		ExchangeID:      b.limitExchangeID(),
		ExchangeType:    b.limitExchangeID(),
		ExchangeOrderID: ordID,
		ClientOrderID:   clOrdID,
		Symbol:          symbol,
		Side:            openSide(strings.ToLower(posSide)),
		PositionSide:    side,
		Type:            "LIMIT",
		TimeInForce:     "GTC",
		Quantity:        quantity,
		Price:           px,
		StopPrice:       stopLoss,
		TakeProfitPrice: takeProfit,
		Status:          "NEW",
		Leverage:        leverage,
		OrderAction:     fmt.Sprintf("open_%s", posSide),
		CreatedAt:       nowMs,
		UpdatedAt:       nowMs,
	})
}

// pendingLimitRows loads local NEW limit-order rows.
func (b *Broker) pendingLimitRows() ([]*store.TraderOrder, error) {
	if err := b.requireLimitStore(); err != nil {
		return nil, err
	}
	return b.store.Order().GetPendingLimitOrders(b.traderID)
}

// GetPendingLimitOrders returns unfilled limit orders from local intent rows.
func (b *Broker) GetPendingLimitOrders() ([]map[string]interface{}, error) {
	rows, err := b.pendingLimitRows()
	if err != nil {
		return nil, err
	}
	result := make([]map[string]interface{}, 0, len(rows))
	for _, o := range rows {
		result = append(result, map[string]interface{}{
			"symbol":     o.Symbol,
			"side":       strings.ToLower(o.PositionSide),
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
	rows, err := b.pendingLimitRows()
	if err != nil {
		return err
	}
	instID := market.ToOKXInstID(symbol)
	for _, o := range rows {
		if o.Symbol != symbol {
			continue
		}
		if side != "" && !strings.EqualFold(o.PositionSide, side) {
			continue
		}
		var results []struct {
			SCode string `json:"sCode"`
			SMsg  string `json:"sMsg"`
		}
		body := map[string]any{"instId": instID, "ordId": o.ExchangeOrderID}
		if err := b.post(pathCancelOrder, body, &results); err != nil {
			return fmt.Errorf("cancel limit %s: %w", o.ExchangeOrderID, err)
		}
		if len(results) > 0 && results[0].SCode != "0" {
			return fmt.Errorf("cancel limit %s rejected: %s", o.ExchangeOrderID, results[0].SMsg)
		}
		if err := b.store.Order().UpdateOrderStatus(o.ID, "CANCELED", 0, 0, 0); err != nil {
			return err
		}
		logger.Infof("🚫 [OKX Live] limit order canceled: %s %s @ %.8g (ord %s)", symbol, o.PositionSide, o.Price, o.ExchangeOrderID)
		return nil
	}
	return fmt.Errorf("okxlive: no pending limit order on %s %s", symbol, side)
}

// CheckLimitFills polls local NEW rows against OKX order state and converts
// transitions into fill events. Protection is already armed exchange-side
// (attachAlgoOrds) — the caller only notifies.
func (b *Broker) CheckLimitFills() ([]types.LimitFillEvent, error) {
	rows, err := b.pendingLimitRows()
	if err != nil {
		return nil, err
	}

	events := make([]types.LimitFillEvent, 0)
	for _, o := range rows {
		var detail []struct {
			State string `json:"state"`
			AvgPx string `json:"avgPx"`
			Fee   string `json:"fee"`
			AccFillSz string `json:"accFillSz"`
		}
		path := fmt.Sprintf("%s?instId=%s&ordId=%s", pathOrderDetail, market.ToOKXInstID(o.Symbol), o.ExchangeOrderID)
		if err := b.get(path, &detail); err != nil || len(detail) == 0 {
			continue // transient API hiccup — retry next tick
		}
		state := detail[0].State
		switch state {
		case "filled":
		case "canceled":
			_ = b.store.Order().UpdateOrderStatus(o.ID, "CANCELED", 0, 0, 0)
			continue
		default: // live / partially_filled
			continue
		}

		fillPx := parseFloat(detail[0].AvgPx)
		if fillPx <= 0 {
			fillPx = o.Price
		}
		fee := parseFloat(detail[0].Fee)
		if fee < 0 {
			fee = -fee
		}
		if err := b.store.Order().UpdateOrderStatus(o.ID, "FILLED", o.Quantity, fillPx, fee); err != nil {
			continue
		}

		side := strings.ToLower(o.PositionSide)
		logger.Infof("🧾 [OKX Live] limit filled %s %s: %.8g @ %.8g (lev %dx, SL %.8g TP %.8g armed, fee %.4g)",
			o.Symbol, side, o.Quantity, fillPx, o.Leverage, o.StopPrice, o.TakeProfitPrice, fee)
		events = append(events, types.LimitFillEvent{
			Symbol:     o.Symbol,
			Side:       side,
			FillPrice:  fillPx,
			Quantity:   o.Quantity,
			Leverage:   o.Leverage,
			StopLoss:   o.StopPrice,
			TakeProfit: o.TakeProfitPrice,
			Fee:        fee,
			OrderID:    o.ExchangeOrderID,
		})
	}
	return events, nil
}

// roundToTick snaps a price onto the instrument's price grid.
func roundToTick(px, tickSz float64) float64 {
	if tickSz <= 0 {
		return px
	}
	return math.Round(px/tickSz) * tickSz
}
