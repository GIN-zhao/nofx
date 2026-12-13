package trader

import (
	"fmt"
	"nofx/kernel"
	"nofx/logger"
	"strings"
)

// ============================================================================
// Protection adjustment — moving SL/TP on open positions. The cycle AI moves
// stops via adjust_long/adjust_short decisions; Telegram chat uses the same
// primitives through adjust_protection. Protection is not set-and-forget.
// ============================================================================

// validateProtectionSides checks that the new SL/TP prices sit on the correct
// side of the current market price. Zero legs are skipped (keep current).
// Errors are phrased in Chinese — they surface verbatim in Telegram replies.
func validateProtectionSides(isLong bool, price, stopLoss, takeProfit float64) error {
	if stopLoss > 0 {
		if isLong && stopLoss >= price {
			return fmt.Errorf("多头止损 %.4g 必须低于现价 %.4g", stopLoss, price)
		}
		if !isLong && stopLoss <= price {
			return fmt.Errorf("空头止损 %.4g 必须高于现价 %.4g", stopLoss, price)
		}
	}
	if takeProfit > 0 {
		if isLong && takeProfit <= price {
			return fmt.Errorf("多头止盈 %.4g 必须高于现价 %.4g", takeProfit, price)
		}
		if !isLong && takeProfit >= price {
			return fmt.Errorf("空头止盈 %.4g 必须低于现价 %.4g", takeProfit, price)
		}
	}
	return nil
}

// executeAdjustProtection moves SL/TP on an open position from an AI decision.
// Both brokers keep the untouched leg: paper only overwrites legs with value
// > 0; OKX carries over the live algo leg it does not replace.
func (at *AutoTrader) executeAdjustProtection(decision *kernel.Decision, side string) error {
	logger.Infof("  🛡 Adjust protection %s: %s (SL %.4g TP %.4g)", side, decision.Symbol, decision.StopLoss, decision.TakeProfit)

	if decision.StopLoss <= 0 && decision.TakeProfit <= 0 {
		return fmt.Errorf("%s: %s requires stop_loss and/or take_profit > 0", decision.Symbol, decision.Action)
	}

	pos, posSymbol, err := at.findOpenPosition(decision.Symbol, side)
	if err != nil {
		return fmt.Errorf("%s has no open %s position to adjust", decision.Symbol, side)
	}
	posSide, _ := pos["side"].(string)
	oldSL := safeFloat(pos, "stopLoss")
	oldTP := safeFloat(pos, "takeProfit")

	price, err := at.trader.GetMarketPrice(posSymbol)
	if err != nil {
		return fmt.Errorf("failed to get market price for %s: %w", posSymbol, err)
	}
	if err := validateProtectionSides(strings.EqualFold(posSide, "LONG"), price, decision.StopLoss, decision.TakeProfit); err != nil {
		return err
	}

	// Serialized with the stop checker so a stop trigger cannot close the
	// position between validation and update.
	at.stopCheckMu.Lock()
	if decision.StopLoss > 0 {
		if err := at.trader.SetStopLoss(posSymbol, strings.ToUpper(posSide), 0, decision.StopLoss); err != nil {
			at.stopCheckMu.Unlock()
			return fmt.Errorf("failed to set stop loss for %s: %w", posSymbol, err)
		}
	}
	if decision.TakeProfit > 0 {
		if err := at.trader.SetTakeProfit(posSymbol, strings.ToUpper(posSide), 0, decision.TakeProfit); err != nil {
			at.stopCheckMu.Unlock()
			return fmt.Errorf("failed to set take profit for %s: %w", posSymbol, err)
		}
	}
	at.stopCheckMu.Unlock()

	changed := (decision.StopLoss > 0 && decision.StopLoss != oldSL) ||
		(decision.TakeProfit > 0 && decision.TakeProfit != oldTP)
	if changed {
		at.notify(formatProtectionAdjustedMessage(posSymbol, posSide, oldSL, oldTP, decision, price))
	}
	logger.Infof("  ✓ Protection updated: %s %s SL %.4g→%.4g TP %.4g→%.4g (price %.4g)",
		posSymbol, posSide, oldSL, decision.StopLoss, oldTP, decision.TakeProfit, price)
	return nil
}

// ============================================================================
// Telegram messages
// ============================================================================

func formatProtectionAdjustedMessage(symbol, posSide string, oldSL, oldTP float64, d *kernel.Decision, price float64) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🛡 *保护单已调整 %s*\n\n", symbol))
	sb.WriteString(fmt.Sprintf("方向: *%s*\n", strings.ToUpper(posSide)))
	sb.WriteString(fmt.Sprintf("现价: %.4g\n", price))
	if d.StopLoss > 0 {
		if oldSL > 0 {
			sb.WriteString(fmt.Sprintf("止损: %.4g → %.4g 🛑\n", oldSL, d.StopLoss))
		} else {
			sb.WriteString(fmt.Sprintf("止损: (无) → %.4g 🛑\n", d.StopLoss))
		}
	} else {
		sb.WriteString(fmt.Sprintf("止损: %.4g (不变) 🛑\n", oldSL))
	}
	if d.TakeProfit > 0 {
		if oldTP > 0 {
			sb.WriteString(fmt.Sprintf("止盈: %.4g → %.4g 🎯\n", oldTP, d.TakeProfit))
		} else {
			sb.WriteString(fmt.Sprintf("止盈: (无) → %.4g 🎯\n", d.TakeProfit))
		}
	} else {
		sb.WriteString(fmt.Sprintf("止盈: %.4g (不变) 🎯\n", oldTP))
	}
	if d.Reasoning != "" {
		sb.WriteString(fmt.Sprintf("\n🧠 AI 分析:\n%s\n", truncate(d.Reasoning, 700)))
	}
	return sb.String()
}
