package kernel

import (
	"testing"
)

// TestLeverageFallback tests automatic correction when leverage exceeds limit
func TestLeverageFallback(t *testing.T) {
	tests := []struct {
		name            string
		decision        Decision
		accountEquity   float64
		btcEthLeverage  int
		altcoinLeverage int
		wantLeverage    int // Expected leverage after correction
		wantError       bool
	}{
		{
			name: "Altcoin leverage exceeded - auto-correct to limit",
			decision: Decision{
				Symbol:          "SOLUSDT",
				Action:          "open_long",
				Leverage:        20, // Exceeds limit
				PositionSizeUSD: 100,
				StopLoss:        50,
				TakeProfit:      200,
			},
			accountEquity:   100,
			btcEthLeverage:  10,
			altcoinLeverage: 5, // Limit 5x
			wantLeverage:    5, // Should be corrected to 5
			wantError:       false,
		},
		{
			name: "BTC leverage exceeded - auto-correct to limit",
			decision: Decision{
				Symbol:          "BTCUSDT",
				Action:          "open_long",
				Leverage:        20, // Exceeds limit
				PositionSizeUSD: 1000,
				StopLoss:        90000,
				TakeProfit:      110000,
			},
			accountEquity:   100,
			btcEthLeverage:  10, // Limit 10x
			altcoinLeverage: 5,
			wantLeverage:    10, // Should be corrected to 10
			wantError:       false,
		},
		{
			name: "Leverage within limit - no correction",
			decision: Decision{
				Symbol:          "ETHUSDT",
				Action:          "open_short",
				Leverage:        5, // Not exceeded
				PositionSizeUSD: 500,
				StopLoss:        4000,
				TakeProfit:      3000,
			},
			accountEquity:   100,
			btcEthLeverage:  10,
			altcoinLeverage: 5,
			wantLeverage:    5, // Stays unchanged
			wantError:       false,
		},
		{
			name: "Leverage is 0 - should error",
			decision: Decision{
				Symbol:          "SOLUSDT",
				Action:          "open_long",
				Leverage:        0, // Invalid
				PositionSizeUSD: 100,
				StopLoss:        50,
				TakeProfit:      200,
			},
			accountEquity:   100,
			btcEthLeverage:  10,
			altcoinLeverage: 5,
			wantLeverage:    0,
			wantError:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Use default position value ratios for testing (10x for BTC/ETH, 1.5x for altcoins)
			err := validateDecision(&tt.decision, tt.accountEquity, tt.btcEthLeverage, tt.altcoinLeverage, 10.0, 1.5, 3.0)

			// Check error status
			if (err != nil) != tt.wantError {
				t.Errorf("validateDecision() error = %v, wantError %v", err, tt.wantError)
				return
			}

			// If shouldn't error, check if leverage was correctly corrected
			if !tt.wantError && tt.decision.Leverage != tt.wantLeverage {
				t.Errorf("Leverage not corrected: got %d, want %d", tt.decision.Leverage, tt.wantLeverage)
			}
		})
	}
}

func TestFixedExitDecisionStillRequiresTakeProfit(t *testing.T) {
	decision := Decision{
		Symbol:          "BTCUSDT",
		Action:          "open_long",
		Leverage:        10,
		PositionSizeUSD: 300,
		StopLoss:        95000,
		TakeProfit:      0,
	}

	if err := validateDecision(&decision, 30, 10, 10, 10.0, 10.0, 3.0); err == nil {
		t.Fatal("ordinary fixed-exit strategy should still reject zero take profit")
	}
}

// TestLimitOrderValidation covers the order_type matrix: limit entries are
// validated against the limit price as the entry reference, marketable
// ordering is rejected, and unknown types error instead of falling back.
func TestLimitOrderValidation(t *testing.T) {
	tests := []struct {
		name      string
		decision  Decision
		wantError bool
	}{
		{
			name: "valid long limit (SL < limit < TP, R:R >= 3)",
			decision: Decision{
				Symbol: "SOLUSDT", Action: "open_long", OrderType: "limit", LimitPrice: 100,
				Leverage: 5, PositionSizeUSD: 200, StopLoss: 95, TakeProfit: 120,
			},
			wantError: false,
		},
		{
			name: "valid short limit (TP < limit < SL)",
			decision: Decision{
				Symbol: "SOLUSDT", Action: "open_short", OrderType: "limit", LimitPrice: 200,
				Leverage: 5, PositionSizeUSD: 200, StopLoss: 210, TakeProfit: 170,
			},
			wantError: false,
		},
		{
			name: "limit without limit_price errors",
			decision: Decision{
				Symbol: "SOLUSDT", Action: "open_long", OrderType: "limit",
				Leverage: 5, PositionSizeUSD: 200, StopLoss: 95, TakeProfit: 120,
			},
			wantError: true,
		},
		{
			name: "market with limit_price errors",
			decision: Decision{
				Symbol: "SOLUSDT", Action: "open_long", OrderType: "market", LimitPrice: 100,
				Leverage: 5, PositionSizeUSD: 200, StopLoss: 95, TakeProfit: 120,
			},
			wantError: true,
		},
		{
			name: "unknown order_type errors (no silent fallback)",
			decision: Decision{
				Symbol: "SOLUSDT", Action: "open_long", OrderType: "stop",
				Leverage: 5, PositionSizeUSD: 200, StopLoss: 95, TakeProfit: 120,
			},
			wantError: true,
		},
		{
			name: "long limit with SL above limit errors",
			decision: Decision{
				Symbol: "SOLUSDT", Action: "open_long", OrderType: "limit", LimitPrice: 100,
				Leverage: 5, PositionSizeUSD: 200, StopLoss: 105, TakeProfit: 120,
			},
			wantError: true,
		},
		{
			name: "limit R:R below 3 from limit price errors",
			decision: Decision{
				Symbol: "SOLUSDT", Action: "open_long", OrderType: "limit", LimitPrice: 100,
				Leverage: 5, PositionSizeUSD: 200, StopLoss: 95, TakeProfit: 110,
			},
			wantError: true,
		},
		{
			name:      "cancel_long passes with symbol only",
			decision:  Decision{Symbol: "SOLUSDT", Action: "cancel_long"},
			wantError: false,
		},
		{
			name:      "adjust_long single leg passes",
			decision:  Decision{Symbol: "SOLUSDT", Action: "adjust_long", StopLoss: 95},
			wantError: false,
		},
		{
			name:      "adjust_short both legs pass",
			decision:  Decision{Symbol: "SOLUSDT", Action: "adjust_short", StopLoss: 210, TakeProfit: 170},
			wantError: false,
		},
		{
			name:      "adjust with both legs zero errors",
			decision:  Decision{Symbol: "SOLUSDT", Action: "adjust_long"},
			wantError: true,
		},
		{
			name:      "adjust_long with SL >= TP errors",
			decision:  Decision{Symbol: "SOLUSDT", Action: "adjust_long", StopLoss: 120, TakeProfit: 110},
			wantError: true,
		},
		{
			name:      "adjust_short with TP >= SL errors",
			decision:  Decision{Symbol: "SOLUSDT", Action: "adjust_short", StopLoss: 170, TakeProfit: 210},
			wantError: true,
		},
		{
			name: "backward compat: open without order_type is market",
			decision: Decision{
				Symbol: "SOLUSDT", Action: "open_long",
				Leverage: 5, PositionSizeUSD: 200, StopLoss: 95, TakeProfit: 120,
			},
			wantError: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := tt.decision
			err := validateDecision(&d, 1000, 10, 5, 10.0, 1.5, 3.0)
			if (err != nil) != tt.wantError {
				t.Errorf("validateDecision() error = %v, wantError %v", err, tt.wantError)
			}
			if !tt.wantError && tt.decision.Action == "open_long" && tt.decision.OrderType == "" && d.OrderType != "market" {
				t.Errorf("empty order_type not normalized to market, got %q", d.OrderType)
			}
		})
	}
}

// TestRiskRewardThresholdFromConfig verifies the open-validation R:R floor
// follows the configured min_risk_reward_ratio — the prompt advertises the
// config value, so the validator must enforce the same number.
func TestRiskRewardThresholdFromConfig(t *testing.T) {
	d := Decision{
		Symbol: "SOLUSDT", Action: "open_long", OrderType: "limit", LimitPrice: 100,
		Leverage: 5, PositionSizeUSD: 200, StopLoss: 98, TakeProfit: 104, // R:R exactly 2.0
	}
	if err := validateDecision(&d, 1000, 10, 5, 10.0, 1.5, 3.0); err == nil {
		t.Fatal("R:R 2.0 must be rejected when min_risk_reward_ratio is 3.0")
	}
	if err := validateDecision(&d, 1000, 10, 5, 10.0, 1.5, 2.0); err != nil {
		t.Fatalf("R:R 2.0 must pass with min_risk_reward_ratio 2.0: %v", err)
	}
}
