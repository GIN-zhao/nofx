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

// TestAdjustValidation covers the adjust_long/adjust_short contract: at
// least one SL/TP leg is required, and the legs must order correctly when
// both are set.
func TestAdjustValidation(t *testing.T) {
	tests := []struct {
		name      string
		decision  Decision
		wantError bool
	}{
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := tt.decision
			if err := validateDecision(&d, 1000, 10, 5, 10.0, 1.5, 3.0); (err != nil) != tt.wantError {
				t.Errorf("validateDecision() error = %v, wantError %v", err, tt.wantError)
			}
		})
	}
}

// TestRiskRewardThresholdFromConfig verifies the open-validation R:R floor
// follows the configured min_risk_reward_ratio — the prompt advertises the
// config value, so the validator must enforce the same number. Market
// opens compute R:R exactly 4.0 (synthetic entry at 20% of the SL→TP
// range), so a 5.0 floor must reject and a 3.0 floor must pass.
func TestRiskRewardThresholdFromConfig(t *testing.T) {
	d := Decision{
		Symbol: "SOLUSDT", Action: "open_long",
		Leverage: 5, PositionSizeUSD: 200, StopLoss: 95, TakeProfit: 120,
	}
	if err := validateDecision(&d, 1000, 10, 5, 10.0, 1.5, 5.0); err == nil {
		t.Fatal("R:R 4.0 must be rejected when min_risk_reward_ratio is 5.0")
	}
	if err := validateDecision(&d, 1000, 10, 5, 10.0, 1.5, 3.0); err != nil {
		t.Fatalf("R:R 4.0 must pass with min_risk_reward_ratio 3.0: %v", err)
	}
}

// TestValidateJSONFormatTilde verifies "~" inside JSON string values (the
// model writes it in reasoning prose) no longer fails the cycle, while a
// "~" in a numeric field still does.
func TestValidateJSONFormatTilde(t *testing.T) {
	prose := `[{"symbol":"ETHUSDT","action":"close_short","confidence":80,
		"reasoning":"full stop = ~-28 USDT, RSI7 ~67, pullback to ~1390"}]`
	if err := validateJSONFormat(prose); err != nil {
		t.Errorf("tilde in reasoning prose must be tolerated: %v", err)
	}

	numeric := `[{"symbol":"ETHUSDT","action":"close_short","confidence":80,
		"stop_loss":130~140}]`
	if err := validateJSONFormat(numeric); err == nil {
		t.Error("tilde between numeric fields must still be rejected")
	}
}
