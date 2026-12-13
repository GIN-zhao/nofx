package kernel

import (
	"fmt"
	"nofx/logger"
	"strings"
)

// ============================================================================
// Decision Validation
// ============================================================================

func validateDecisions(decisions []Decision, accountEquity float64, btcEthLeverage, altcoinLeverage int, btcEthPosRatio, altcoinPosRatio, minRiskReward float64) error {
	for i := range decisions {
		if err := validateDecisionForMode(&decisions[i], accountEquity, btcEthLeverage, altcoinLeverage, btcEthPosRatio, altcoinPosRatio, minRiskReward); err != nil {
			return fmt.Errorf("decision #%d validation failed: %w", i+1, err)
		}
	}
	return nil
}

func validateDecision(d *Decision, accountEquity float64, btcEthLeverage, altcoinLeverage int, btcEthPosRatio, altcoinPosRatio, minRiskReward float64) error {
	return validateDecisionForMode(d, accountEquity, btcEthLeverage, altcoinLeverage, btcEthPosRatio, altcoinPosRatio, minRiskReward)
}

func validateDecisionForMode(d *Decision, accountEquity float64, btcEthLeverage, altcoinLeverage int, btcEthPosRatio, altcoinPosRatio, minRiskReward float64) error {
	validActions := map[string]bool{
		"open_long":    true,
		"open_short":   true,
		"close_long":   true,
		"close_short":  true,
		"cancel_long":  true, // cancel a resting limit order
		"cancel_short": true,
		"adjust_long":  true, // move SL/TP on an open long position
		"adjust_short": true,
		"hold":         true,
		"wait":         true,
	}

	if !validActions[d.Action] {
		return fmt.Errorf("invalid action: %s", d.Action)
	}

	// Protection adjustments only need a symbol plus the new SL/TP values.
	// Side-of-price validation needs live market data and happens at
	// execution time; here we enforce structure: at least one leg set, and
	// sensible ordering when both are.
	if d.Action == "adjust_long" || d.Action == "adjust_short" {
		if d.StopLoss <= 0 && d.TakeProfit <= 0 {
			return fmt.Errorf("%s: %s requires stop_loss and/or take_profit > 0", d.Symbol, d.Action)
		}
		if d.StopLoss > 0 && d.TakeProfit > 0 {
			if d.Action == "adjust_long" && d.StopLoss >= d.TakeProfit {
				return fmt.Errorf("%s: adjust_long requires stop_loss %.2f < take_profit %.2f", d.Symbol, d.StopLoss, d.TakeProfit)
			}
			if d.Action == "adjust_short" && d.TakeProfit >= d.StopLoss {
				return fmt.Errorf("%s: adjust_short requires take_profit %.2f < stop_loss %.2f", d.Symbol, d.TakeProfit, d.StopLoss)
			}
		}
		if d.LimitPrice > 0 {
			return fmt.Errorf("%s: limit_price is not valid with %s", d.Symbol, d.Action)
		}
	}

	if d.Action == "open_long" || d.Action == "open_short" {
		// Order type normalization: "" and "market" both mean immediate
		// market fill; "limit" requires a limit_price. Unknown values are a
		// hard error — never silently downgrade to market.
		switch strings.ToLower(strings.TrimSpace(d.OrderType)) {
		case "", "market":
			d.OrderType = "market"
			if d.LimitPrice > 0 {
				return fmt.Errorf("%s: limit_price is only valid with order_type=limit", d.Symbol)
			}
		case "limit":
			d.OrderType = "limit"
			if d.LimitPrice <= 0 {
				return fmt.Errorf("%s: order_type=limit requires limit_price > 0", d.Symbol)
			}
		default:
			return fmt.Errorf("%s: unknown order_type %q (expected market or limit)", d.Symbol, d.OrderType)
		}

		// Asset tiering for validation:
		//   - BTC/ETH crypto perps use the BTC/ETH tier (typically 5x equity).
		//   - Everything else is altcoin (1x equity by default).
		maxLeverage := altcoinLeverage
		posRatio := altcoinPosRatio
		maxPositionValue := accountEquity * posRatio
		isMajor := d.Symbol == "BTCUSDT" || d.Symbol == "ETHUSDT"
		if isMajor {
			maxLeverage = btcEthLeverage
			posRatio = btcEthPosRatio
			maxPositionValue = accountEquity * posRatio
		}

		if d.Leverage <= 0 {
			return fmt.Errorf("leverage must be greater than 0: %d", d.Leverage)
		}
		if d.Leverage > maxLeverage {
			logger.Infof("⚠️  [Leverage Fallback] %s leverage exceeded (%dx > %dx), auto-adjusting to limit %dx",
				d.Symbol, d.Leverage, maxLeverage, maxLeverage)
			d.Leverage = maxLeverage
		}
		if d.PositionSizeUSD <= 0 {
			return fmt.Errorf("position size must be greater than 0: %.2f", d.PositionSizeUSD)
		}

		const minPositionSizeGeneral = 12.0
		const minPositionSizeBTCETH = 60.0

		if d.Symbol == "BTCUSDT" || d.Symbol == "ETHUSDT" {
			if d.PositionSizeUSD < minPositionSizeBTCETH {
				return fmt.Errorf("%s opening amount too small (%.2f USDT), must be ≥%.2f USDT", d.Symbol, d.PositionSizeUSD, minPositionSizeBTCETH)
			}
		} else {
			if d.PositionSizeUSD < minPositionSizeGeneral {
				return fmt.Errorf("opening amount too small (%.2f USDT), must be ≥%.2f USDT", d.PositionSizeUSD, minPositionSizeGeneral)
			}
		}

		tolerance := maxPositionValue * 0.01
		if d.PositionSizeUSD > maxPositionValue+tolerance {
			if d.Symbol == "BTCUSDT" || d.Symbol == "ETHUSDT" {
				return fmt.Errorf("BTC/ETH single coin position value cannot exceed %.0f USDT (%.1fx account equity), actual: %.0f", maxPositionValue, posRatio, d.PositionSizeUSD)
			}
			return fmt.Errorf("altcoin single coin position value cannot exceed %.0f USDT (%.1fx account equity), actual: %.0f", maxPositionValue, posRatio, d.PositionSizeUSD)
		}
		if d.StopLoss <= 0 {
			return fmt.Errorf("stop loss must be greater than 0")
		}
		if d.TakeProfit <= 0 {
			return fmt.Errorf("stop loss and take profit must be greater than 0")
		}

		// Entry reference for ordering checks and R:R: the actual limit
		// price for resting orders, otherwise the synthetic market entry.
		isLong := d.Action == "open_long"
		entryPrice := d.LimitPrice
		if d.OrderType != "limit" {
			if isLong {
				entryPrice = d.StopLoss + (d.TakeProfit-d.StopLoss)*0.2
			} else {
				entryPrice = d.StopLoss - (d.StopLoss-d.TakeProfit)*0.2
			}
		}

		if isLong {
			if !(d.StopLoss < entryPrice && entryPrice < d.TakeProfit) {
				return fmt.Errorf("for long positions, ordering must be stop loss < entry < take profit (SL %.2f, entry %.2f, TP %.2f)",
					d.StopLoss, entryPrice, d.TakeProfit)
			}
		} else {
			if !(d.TakeProfit < entryPrice && entryPrice < d.StopLoss) {
				return fmt.Errorf("for short positions, ordering must be take profit < entry < stop loss (TP %.2f, entry %.2f, SL %.2f)",
					d.TakeProfit, entryPrice, d.StopLoss)
			}
		}

		var riskPercent, rewardPercent, riskRewardRatio float64
		if isLong {
			riskPercent = (entryPrice - d.StopLoss) / entryPrice * 100
			rewardPercent = (d.TakeProfit - entryPrice) / entryPrice * 100
			if riskPercent > 0 {
				riskRewardRatio = rewardPercent / riskPercent
			}
		} else {
			riskPercent = (d.StopLoss - entryPrice) / entryPrice * 100
			rewardPercent = (entryPrice - d.TakeProfit) / entryPrice * 100
			if riskPercent > 0 {
				riskRewardRatio = rewardPercent / riskPercent
			}
		}

		if riskRewardRatio < minRiskReward {
			return fmt.Errorf("risk/reward ratio too low (%.2f:1), must be ≥%.1f:1 [risk: %.2f%% reward: %.2f%%] [entry: %.2f stop loss: %.2f take profit: %.2f]",
				riskRewardRatio, minRiskReward, riskPercent, rewardPercent, entryPrice, d.StopLoss, d.TakeProfit)
		}
	}

	// Cancel actions only need a symbol; any stray opening fields are ignored.
	return nil
}
