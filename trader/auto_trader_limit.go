package trader

import (
	"fmt"
	"nofx/kernel"
	"nofx/logger"
	"nofx/notify"
	"strings"
	"time"

	"nofx/trader/types"
)

// ============================================================================
// Limit (maker) order execution — resting entries placed by the AI at
// structure levels instead of chasing with market orders.
// ============================================================================

// limitOrderTrader exposes the optional limit-order capability of the broker.
func (at *AutoTrader) limitOrderTrader() types.LimitOrderTrader {
	lo, ok := at.trader.(types.LimitOrderTrader)
	if !ok {
		return nil
	}
	return lo
}

// checkLimitFills polls the broker for filled limit orders and notifies.
// Protection is armed by the broker itself (paper: on the simulated position;
// OKX: attachAlgoOrds) — this only reports. Serialized with checkStops so a
// fill and a stop trigger can never race on the same position.
func (at *AutoTrader) checkLimitFills() {
	lo := at.limitOrderTrader()
	if lo == nil {
		return
	}

	at.stopCheckMu.Lock()
	defer at.stopCheckMu.Unlock()

	events, err := lo.CheckLimitFills()
	if err != nil {
		logger.Warnf("⚠️ [Trader %s] Limit fill check failed: %v", at.id, err)
		return
	}
	for _, event := range events {
		logger.Infof("🔔 [Trader %s] Limit filled on %s %s @ %.2f", at.id, event.Symbol, event.Side, event.FillPrice)
		msg := formatLimitFillMessage(event)
		at.notify(msg)
		margin := event.FillPrice * event.Quantity / float64(maxInt(event.Leverage, 1))
		at.notifyTradeEmail(limitFillEmailSubject(event.Symbol, event.Side),
			limitFillEmailHTML(event, margin),
			notify.FlattenMarkdown(msg))
	}
}

// executeOpenLimit places a resting limit entry from an AI decision.
func (at *AutoTrader) executeOpenLimit(decision *kernel.Decision, side string) error {
	logger.Infof("  🧾 Limit %s: %s @ %.2f", side, decision.Symbol, decision.LimitPrice)

	lo := at.limitOrderTrader()
	if lo == nil {
		return fmt.Errorf("broker does not support limit orders")
	}
	if at.OpensPaused() {
		return fmt.Errorf("opening new positions is paused (/resume to re-enable)")
	}

	positions, err := at.trader.GetPositions()
	if err != nil {
		return fmt.Errorf("failed to get positions: %w", err)
	}
	pending, err := lo.GetPendingLimitOrders()
	if err != nil {
		return fmt.Errorf("failed to get pending limit orders: %w", err)
	}

	// Pending orders occupy slots too — they become positions on fill.
	if err := at.enforceMaxPositions(len(positions) + len(pending)); err != nil {
		return err
	}
	for _, pos := range positions {
		if pos["symbol"] == decision.Symbol && pos["side"] == side {
			return fmt.Errorf("%s already has an open %s position", decision.Symbol, side)
		}
	}
	for _, o := range pending {
		if o["symbol"] == decision.Symbol {
			return fmt.Errorf("%s already has a pending limit order (%s @ %.2f), cancel it first",
				decision.Symbol, o["side"], safeFloat(o, "limitPrice"))
		}
	}

	// A resting order must sit on the far side of the market — a limit that
	// would fill immediately is a market order in disguise.
	currentPrice, err := at.trader.GetMarketPrice(decision.Symbol)
	if err != nil {
		return fmt.Errorf("failed to get market price for %s: %w", decision.Symbol, err)
	}
	if side == "long" && decision.LimitPrice >= currentPrice {
		return fmt.Errorf("long limit %.2f must be below current price %.2f (a marketable limit belongs in a market order)",
			decision.LimitPrice, currentPrice)
	}
	if side == "short" && decision.LimitPrice <= currentPrice {
		return fmt.Errorf("short limit %.2f must be above current price %.2f (a marketable limit belongs in a market order)",
			decision.LimitPrice, currentPrice)
	}
	// SL/TP ordering vs the limit price (entry reference = limit).
	if err := validateProtectionPrices(decision.Action, decision.LimitPrice, decision.StopLoss, decision.TakeProfit); err != nil {
		return err
	}

	balance, err := at.trader.GetBalance()
	if err != nil {
		return fmt.Errorf("failed to get account balance: %w", err)
	}
	equity := safeFloat(balance, "totalEquity")
	available := safeFloat(balance, "availableBalance")

	positionSize := decision.PositionSizeUSD
	if capped, wasCapped := at.enforcePositionValueRatio(positionSize, equity, decision.Symbol); wasCapped {
		positionSize = capped
	}
	// Taker fee overestimates the maker fee — conservative affordability.
	marginFactor := marginOverheadFactor/float64(decision.Leverage) + takerFeeRate
	if maxAffordable := available / marginFactor * positionSizeSafetyFactor; positionSize > maxAffordable {
		logger.Infof("  ⚠️ Position size %.2f exceeds max affordable %.2f, auto-reducing", positionSize, maxAffordable)
		positionSize = maxAffordable
	}
	if err := at.enforceMinPositionSize(positionSize); err != nil {
		return err
	}

	quantity := positionSize / decision.LimitPrice
	margin := positionSize / float64(decision.Leverage)

	if side == "long" {
		_, err = lo.OpenLongLimit(decision.Symbol, quantity, decision.LimitPrice, decision.StopLoss, decision.TakeProfit, decision.Leverage)
	} else {
		_, err = lo.OpenShortLimit(decision.Symbol, quantity, decision.LimitPrice, decision.StopLoss, decision.TakeProfit, decision.Leverage)
	}
	if err != nil {
		return fmt.Errorf("failed to place %s limit order for %s: %w", side, decision.Symbol, err)
	}

	logger.Infof("  ✓ Limit order placed: %s %s %.8f @ %.2f (%.2f USDT margin, %dx, SL %.2f TP %.2f)",
		decision.Symbol, side, quantity, decision.LimitPrice, margin, decision.Leverage, decision.StopLoss, decision.TakeProfit)
	at.notify(formatLimitPlacedMessage(decision, side, margin, quantity))
	return nil
}

// executeCancelLimit cancels the resting limit order named by an AI decision.
func (at *AutoTrader) executeCancelLimit(decision *kernel.Decision, side string) error {
	logger.Infof("  🚫 Cancel limit %s: %s", side, decision.Symbol)

	lo := at.limitOrderTrader()
	if lo == nil {
		return fmt.Errorf("broker does not support limit orders")
	}

	pending, err := lo.GetPendingLimitOrders()
	if err != nil {
		return fmt.Errorf("failed to get pending limit orders: %w", err)
	}
	var limitPrice float64
	found := false
	for _, o := range pending {
		if o["symbol"] == decision.Symbol && (side == "" || o["side"] == side) {
			limitPrice = safeFloat(o, "limitPrice")
			found = true
			break
		}
	}
	if err := lo.CancelLimitOrder(decision.Symbol, side); err != nil {
		return fmt.Errorf("failed to cancel limit order for %s: %w", decision.Symbol, err)
	}

	at.notify(formatLimitCanceledMessage(decision.Symbol, side, limitPrice, decision.Reasoning, found))
	return nil
}

// pendingLimitOrders returns the broker's resting limit orders (nil-capable).
func (at *AutoTrader) pendingLimitOrders() []map[string]interface{} {
	lo := at.limitOrderTrader()
	if lo == nil {
		return nil
	}
	orders, err := lo.GetPendingLimitOrders()
	if err != nil {
		logger.Warnf("⚠️ [Trader %s] Failed to list pending limit orders: %v", at.id, err)
		return nil
	}
	return orders
}

// ============================================================================
// Telegram messages
// ============================================================================

func formatLimitPlacedMessage(d *kernel.Decision, side string, margin, quantity float64) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🧾 *限价挂单 %s*\n\n", d.Symbol))
	sb.WriteString(fmt.Sprintf("方向: *%s* (GTC)\n", strings.ToUpper(side)))
	sb.WriteString(fmt.Sprintf("挂单价: %.2f\n", d.LimitPrice))
	trend1h, trend4h := marketTrend(d.Symbol)
	sb.WriteString(fmt.Sprintf("市场走向: 1h %.2f%% / 4h %.2f%%\n", trend1h, trend4h))
	sb.WriteString(fmt.Sprintf("本金: %.2f USDT\n", margin))
	sb.WriteString(fmt.Sprintf("杠杆: %dx\n", d.Leverage))
	sb.WriteString(fmt.Sprintf("仓位价值: %.2f USDT (%.4f)\n", margin*float64(d.Leverage), quantity))
	sb.WriteString(fmt.Sprintf("止损: %.2f 🛑 (成交后自动挂载)\n", d.StopLoss))
	sb.WriteString(fmt.Sprintf("止盈: %.2f 🎯 (成交后自动挂载)\n", d.TakeProfit))
	sb.WriteString(fmt.Sprintf("信心: %d%%\n", d.Confidence))
	if d.Reasoning != "" {
		sb.WriteString(fmt.Sprintf("\n🧠 AI 分析:\n%s\n", truncate(d.Reasoning, 700)))
	}
	return sb.String()
}

func formatLimitFillMessage(event types.LimitFillEvent) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🎯 *限价成交 %s*\n\n", event.Symbol))
	sb.WriteString(fmt.Sprintf("方向: *%s*\n", strings.ToUpper(event.Side)))
	sb.WriteString(fmt.Sprintf("成交价: %.2f\n", event.FillPrice))
	margin := event.FillPrice * event.Quantity / float64(maxInt(event.Leverage, 1))
	sb.WriteString(fmt.Sprintf("本金: %.2f USDT\n", margin))
	sb.WriteString(fmt.Sprintf("杠杆: %dx\n", event.Leverage))
	sb.WriteString(fmt.Sprintf("仓位价值: %.2f USDT (%.4f)\n", event.FillPrice*event.Quantity, event.Quantity))
	sb.WriteString(fmt.Sprintf("止损: %.2f 🛑\n", event.StopLoss))
	sb.WriteString(fmt.Sprintf("止盈: %.2f 🎯\n", event.TakeProfit))
	sb.WriteString("保护单已自动挂载\n")
	return sb.String()
}

func formatLimitCanceledMessage(symbol, side string, limitPrice float64, reasoning string, found bool) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🚫 *撤销挂单 %s*\n\n", symbol))
	if side != "" {
		sb.WriteString(fmt.Sprintf("方向: %s\n", strings.ToUpper(side)))
	}
	if limitPrice > 0 {
		sb.WriteString(fmt.Sprintf("挂单价: %.2f\n", limitPrice))
	}
	if !found {
		sb.WriteString("(未找到匹配挂单)\n")
	}
	if reasoning != "" {
		sb.WriteString(fmt.Sprintf("\n🧠 AI 分析:\n%s\n", truncate(reasoning, 700)))
	}
	return sb.String()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func limitFillEmailSubject(symbol, side string) string {
	return fmt.Sprintf("🎯 NOFX 限价成交 %s %s", symbol, strings.ToUpper(side))
}

func limitFillEmailHTML(event types.LimitFillEvent, margin float64) string {
	long := strings.EqualFold(event.Side, "long")
	accent := sideColor(long)
	rows := []emailRow{
		{label: "方向", value: fmt.Sprintf("%s · GTC 限价单", strings.ToUpper(event.Side)), color: accent},
		{label: "成交价", value: fmt.Sprintf("%.2f", event.FillPrice)},
		{label: "本金 (保证金)", value: fmt.Sprintf("%.2f USDT", margin)},
		{label: "杠杆", value: fmt.Sprintf("%dx", event.Leverage)},
		{label: "仓位价值", value: fmt.Sprintf("%.2f USDT (%.4f %s)", event.FillPrice*event.Quantity, event.Quantity, coinName(event.Symbol))},
		{label: "止损 🛑", value: fmt.Sprintf("%.2f", event.StopLoss), color: emailAccentShort},
		{label: "止盈 🎯", value: fmt.Sprintf("%.2f", event.TakeProfit), color: emailAccentLong},
	}
	title := fmt.Sprintf("🎯 限价成交 %s", event.Symbol)
	subtitle := fmt.Sprintf("AI 限价挂单已成交 · %s", time.Now().Format("2006-01-02 15:04:05"))
	return tradeEmailHTML(accent, title, subtitle, rows, "")
}
