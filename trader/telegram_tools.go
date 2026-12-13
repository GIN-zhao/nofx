package trader

import (
	"encoding/json"
	"fmt"
	"nofx/logger"
	"nofx/market"
	"nofx/mcp"
	"nofx/notify"
	"nofx/store"
	"strings"
	"time"
)

// ============================================================================
// Telegram agentic chat: the AI can call nofx tools on demand to fetch live
// market data, account state, and to modify the trading strategy.
// ============================================================================

const maxToolRounds = 5 // hard cap on tool-calling round trips per question

// telegramTools returns the tool definitions offered to the chat AI.
func telegramTools() []mcp.Tool {
	objectSchema := map[string]any{"type": "object", "properties": map[string]any{}}
	return []mcp.Tool{
		{Type: "function", Function: mcp.FunctionDef{
			Name: "get_market_data",
			Description: "Fetch live OKX market data for a coin: current price, 1h/4h change, open interest, funding rate, plus EMA/MACD/RSI/BOLL/ATR indicators across timeframes. Always call this tool before answering any market-related question.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"symbol": map[string]any{"type": "string", "description": "Coin symbol, e.g. BTC, ETH, SOL"},
					"timeframes": map[string]any{
						"type": "array", "items": map[string]any{"type": "string"},
						"description": "Optional list of kline timeframes, default [15m, 1h, 4h]; allowed: 1m/3m/5m/15m/30m/1h/2h/4h/6h/8h/12h/1d/3d/1w",
					},
				},
				"required": []string{"symbol"},
			},
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name:        "get_latest_price",
			Description: "Fetch the latest price of a coin (lightweight; use this when you only need the price).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"symbol": map[string]any{"type": "string", "description": "Coin symbol, e.g. BTC"},
				},
				"required": []string{"symbol"},
			},
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name:        "get_positions",
			Description: "Fetch all open positions on the paper account (side, leverage, entry price, mark price, unrealized PnL, stop-loss/take-profit).",
			Parameters:  objectSchema,
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name:        "get_account_status",
			Description: "Fetch the account overview: equity, available balance, unrealized PnL, historical win rate, profit factor, max drawdown.",
			Parameters:  objectSchema,
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name:        "get_recent_trades",
			Description: "Fetch recent closed trades.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer", "description": "Number of records, default 10, max 30"},
				},
			},
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name:        "get_strategy",
			Description: "Fetch the currently active trading strategy config (full JSON).",
			Parameters:  objectSchema,
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name: "close_position",
			Description: "Immediately market-close the full position on a symbol (bypasses the minimum hold time). Use when the user explicitly asks to close a position, cut a loss early, or exit. A trade record is pushed automatically on success. " +
				"This executes a real trade — call it only when the user clearly expresses the intent to close, never on your own initiative.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"symbol": map[string]any{"type": "string", "description": "Position symbol, e.g. BTCUSDT (use the symbol returned by get_positions)"},
					"side":   map[string]any{"type": "string", "enum": []string{"long", "short"}, "description": "Optional side; defaults to the position on that symbol"},
					"reason": map[string]any{"type": "string", "description": "Optional close reason (recorded in the pushed message)"},
				},
				"required": []string{"symbol"},
			},
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name: "adjust_protection",
			Description: "Modify the stop-loss/take-profit of an open position (overwrites the given legs). Use when the user wants to tighten or move a stop-loss, move to breakeven, or adjust a take-profit. " +
				"For longs the stop-loss must be below the current price and the take-profit above it; shorts are mirrored. Provide at least one of stop_loss or take_profit.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"symbol":     map[string]any{"type": "string", "description": "Position symbol, e.g. BTCUSDT"},
					"side":       map[string]any{"type": "string", "enum": []string{"long", "short"}, "description": "Optional side; defaults to the position on that symbol"},
					"stop_loss":  map[string]any{"type": "number", "description": "New stop-loss price (0 = leave unchanged)"},
					"take_profit": map[string]any{"type": "number", "description": "New take-profit price (0 = leave unchanged)"},
				},
				"required": []string{"symbol"},
			},
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name:        "list_pending_orders",
			Description: "Fetch the currently resting limit orders (symbol, side, limit price, quantity, leverage, SL/TP, order age).",
			Parameters:  objectSchema,
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name: "cancel_order",
			Description: "Cancel the resting limit order on a symbol (GTC orders never expire). Use when the user asks to cancel an order. This executes a real action — call it only when the user clearly expresses the intent to cancel.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"symbol": map[string]any{"type": "string", "description": "Order symbol, e.g. BTCUSDT"},
					"side":   map[string]any{"type": "string", "enum": []string{"long", "short"}, "description": "Optional side; defaults to the order on that symbol"},
				},
				"required": []string{"symbol"},
			},
		}},
		{Type: "function", Function: mcp.FunctionDef{
			Name: "update_strategy",
			Description: "Modify the trading strategy config (persisted immediately and hot-applied from the next decision cycle). patch is a partial JSON object shaped like the get_strategy response; it is deep-merged and untouched fields stay unchanged. " +
				"Common paths: ai_config.coin_source.static_coins (candidate coins array), ai_config.indicators.klines.selected_timeframes (timeframe array), " +
				"ai_config.indicators.klines.primary_timeframe, ai_config.risk_control.max_positions / min_confidence / min_position_size / " +
				"btceth_max_leverage / altcoin_max_leverage / max_margin_usage / min_risk_reward_ratio / custom_prompt.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"patch": map[string]any{
						"type":       "object",
						"description": `Partial config, e.g. {"ai_config":{"risk_control":{"min_confidence":70}}} sets the minimum confidence to 70`,
					},
				},
				"required": []string{"patch"},
			},
		}},
	}
}

// telegramAgentChat runs an agentic tool-calling conversation and returns the
// final answer text.
func (at *AutoTrader) telegramAgentChat(question string) string {
	messages := []mcp.Message{
		mcp.NewSystemMessage(at.telegramAgentSystemPrompt()),
		mcp.NewUserMessage(question),
	}

	for round := 0; round < maxToolRounds; round++ {
		req := &mcp.Request{Messages: messages, Tools: telegramTools(), ToolChoice: "auto"}
		if round == maxToolRounds-1 {
			// Last round: drop tools to force a textual final answer.
			req.Tools = nil
			req.ToolChoice = ""
		}

		resp, err := at.aiClient.CallWithRequestFull(req)
		if err != nil {
			logger.Warnf("⚠️ [Trader %s] telegram agent chat failed: %v", at.id, err)
			return fmt.Sprintf("AI 暂时无法回答: %v", err)
		}

		if len(resp.ToolCalls) == 0 {
			answer := strings.TrimSpace(resp.Content)
			if answer == "" {
				return "AI 没有返回内容，请稍后再试"
			}
			return truncateTelegram(answer)
		}

		// Echo the assistant tool-call message back, then append tool results.
		messages = append(messages, mcp.Message{
			Role:             "assistant",
			Content:          resp.Content,
			ReasoningContent: resp.ReasoningContent,
			ToolCalls:        resp.ToolCalls,
		})
		for _, tc := range resp.ToolCalls {
			result := at.executeTelegramTool(tc.Function.Name, tc.Function.Arguments)
			logger.Infof("🛠 [Trader %s] telegram tool %s(%s) -> %d chars", at.id, tc.Function.Name, tc.Function.Arguments, len(result))
			messages = append(messages, mcp.Message{Role: "tool", ToolCallID: tc.ID, Content: result})
		}
	}

	return "AI 工具调用次数已达上限，请缩小问题范围后重试。"
}

// executeTelegramTool dispatches a single tool call and always returns a
// string result (errors become "ERROR: ..." so the model can react).
func (at *AutoTrader) executeTelegramTool(name, argsJSON string) string {
	var args map[string]any
	if strings.TrimSpace(argsJSON) != "" {
		if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
			return "ERROR: arguments are not valid JSON: " + err.Error()
		}
	}

	str := func(key string) string {
		v, _ := args[key].(string)
		return strings.TrimSpace(v)
	}

	switch name {
	case "get_market_data":
		symbol := str("symbol")
		if symbol == "" {
			return "ERROR: symbol is required"
		}
		timeframes := []string{"15m", "1h", "4h"}
		if raw, ok := args["timeframes"].([]any); ok && len(raw) > 0 {
			timeframes = timeframes[:0]
			for _, v := range raw {
				if s, ok := v.(string); ok && s != "" {
					timeframes = append(timeframes, s)
				}
			}
		}
		data, err := market.GetWithTimeframes(symbol, timeframes, timeframes[0], 30)
		if err != nil {
			return "ERROR: failed to fetch market data: " + err.Error()
		}
		return formatMarketForChat(data)

	case "get_latest_price":
		symbol := str("symbol")
		if symbol == "" {
			return "ERROR: symbol is required"
		}
		price, err := market.GetLatestPrice(symbol)
		if err != nil {
			return "ERROR: failed to fetch price: " + err.Error()
		}
		return fmt.Sprintf("%s latest price: %.4g USDT", market.Normalize(symbol), price)

	case "get_positions":
		return at.positionsForChat()

	case "list_pending_orders":
		return at.toolListPendingOrders()

	case "get_account_status":
		return at.accountStatusForChat()

	case "get_recent_trades":
		limit := 10
		if v, ok := args["limit"].(float64); ok && v >= 1 {
			limit = int(v)
		}
		if limit > 30 {
			limit = 30
		}
		closed, err := at.store.Position().GetClosedPositions(at.id, limit)
		if err != nil {
			return "ERROR: failed to query history: " + err.Error()
		}
		if len(closed) == 0 {
			return "No closed trades yet."
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "Last %d closed trades:\n", len(closed))
		for _, pos := range closed {
			fmt.Fprintf(&sb, "- %s %s %dx %.4g→%.4g PnL %.2f USDT\n",
				pos.Symbol, strings.ToUpper(pos.Side), pos.Leverage, pos.EntryPrice, pos.ExitPrice, pos.RealizedPnL)
		}
		return sb.String()

	case "get_strategy":
		cfgJSON, err := json.Marshal(at.currentEngine().GetConfig())
		if err != nil {
			return "ERROR: failed to serialize strategy: " + err.Error()
		}
		return "Current strategy config:\n" + string(cfgJSON)

	case "update_strategy":
		patch, ok := args["patch"].(map[string]any)
		if !ok {
			return "ERROR: missing patch argument (must be a JSON object)"
		}
		summary, err := at.toolUpdateStrategy(patch)
		if err != nil {
			logger.Warnf("⚠️ [Trader %s] telegram update_strategy failed: %v", at.id, err)
			return "ERROR: " + err.Error()
		}
		return summary

	case "close_position":
		symbol := str("symbol")
		if symbol == "" {
			return "ERROR: symbol is required"
		}
		reason, _ := args["reason"].(string)
		return at.toolClosePosition(symbol, strings.ToLower(str("side")), reason)

	case "adjust_protection":
		symbol := str("symbol")
		if symbol == "" {
			return "ERROR: symbol is required"
		}
		var sl, tp float64
		if v, ok := args["stop_loss"].(float64); ok {
			sl = v
		}
		if v, ok := args["take_profit"].(float64); ok {
			tp = v
		}
		return at.toolAdjustProtection(symbol, strings.ToLower(str("side")), sl, tp)

	case "cancel_order":
		symbol := str("symbol")
		if symbol == "" {
			return "ERROR: symbol is required"
		}
		return at.toolCancelLimitOrder(market.Normalize(symbol), strings.ToLower(str("side")))

	default:
		return "ERROR: unknown tool " + name
	}
}

// accountStatusForChat renders an English account overview for the chat AI
// (the /status command keeps its Chinese user-facing rendering).
func (at *AutoTrader) accountStatusForChat() string {
	balance, err := at.trader.GetBalance()
	if err != nil {
		return "ERROR: failed to query balance: " + err.Error()
	}
	equity := safeFloat(balance, "totalEquity")
	available := safeFloat(balance, "availableBalance")
	unrealized := safeFloat(balance, "totalUnrealizedProfit")
	positions, _ := at.trader.GetPositions()
	initial := at.initialBalance()

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Equity %.2f USDT | available %.2f | unrealized PnL %.2f | initial capital %.2f\n",
		equity, available, unrealized, initial))
	if totalPnL := equity - initial; initial > 0 {
		sb.WriteString(fmt.Sprintf("Total PnL: %.2f USDT (%.2f%%)\n", totalPnL, totalPnL/initial*100))
	}
	sb.WriteString(fmt.Sprintf("Open positions: %d\n", len(positions)))
	if stats := at.computeTradingStats(); stats != nil {
		sb.WriteString(fmt.Sprintf("History: %d trades, win rate %.1f%%", stats.TotalTrades, stats.WinRate))
		if stats.ProfitFactor > 0 {
			sb.WriteString(fmt.Sprintf(", profit factor %.2f, max drawdown %.1f%%", stats.ProfitFactor, stats.MaxDrawdownPct))
		}
		sb.WriteString("\n")
	}
	if at.OpensPaused() {
		sb.WriteString("Opening new positions is PAUSED (existing positions are still managed).\n")
	}
	if safe, _ := at.safeModeState(); safe {
		sb.WriteString("Safe mode active: consecutive decision-cycle failures; SL/TP and liquidation checks continue.\n")
	}
	return sb.String()
}

// positionsForChat renders open positions in English for the chat AI
// (the /positions command keeps its Chinese user-facing rendering).
func (at *AutoTrader) positionsForChat() string {
	positions, err := at.trader.GetPositions()
	if err != nil {
		return "ERROR: failed to query positions: " + err.Error()
	}
	if len(positions) == 0 {
		return "No open positions."
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%d open positions:\n", len(positions)))
	for _, pos := range positions {
		symbol, _ := pos["symbol"].(string)
		side, _ := pos["side"].(string)
		entry := safeFloat(pos, "entryPrice")
		mark := safeFloat(pos, "markPrice")
		qty := safeFloat(pos, "positionAmt")
		pnl := safeFloat(pos, "unRealizedProfit")
		leverage := int(safeFloat(pos, "leverage"))
		liq := safeFloat(pos, "liquidationPrice")
		stopLoss := safeFloat(pos, "stopLoss")
		takeProfit := safeFloat(pos, "takeProfit")
		margin := entry * abs(qty) / float64(leverage)
		pnlPct := 0.0
		if margin > 0 {
			pnlPct = pnl / margin * 100
		}
		fmt.Fprintf(&sb, "- %s %s %dx | entry %.4g → mark %.4g | margin %.2f | unrealized %.2f (%.1f%%)",
			strings.ToUpper(symbol), strings.ToUpper(side), leverage, entry, mark, margin, pnl, pnlPct)
		if stopLoss > 0 {
			fmt.Fprintf(&sb, " | SL %.4g", stopLoss)
		}
		if takeProfit > 0 {
			fmt.Fprintf(&sb, " | TP %.4g", takeProfit)
		}
		if liq > 0 {
			fmt.Fprintf(&sb, " | liq price %.4g", liq)
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// ============================================================================
// Trade execution tools (invoked only from the configured Telegram chat)
// ============================================================================

// findOpenPosition locates an open position by symbol (and optional side).
// Accepts the ledger symbol form ("BTCUSDT") and the bare base coin ("BTC").
func (at *AutoTrader) findOpenPosition(symbol, side string) (map[string]interface{}, string, error) {
	positions, err := at.trader.GetPositions()
	if err != nil {
		return nil, "", fmt.Errorf("failed to query positions: %w", err)
	}
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	for _, pos := range positions {
		posSymbol, _ := pos["symbol"].(string)
		posSide, _ := pos["side"].(string)
		posSide = strings.ToUpper(posSide)
		if posSymbol != symbol && posSymbol != symbol+"USDT" {
			continue
		}
		if side != "" && posSide != strings.ToUpper(side) {
			continue
		}
		return pos, posSymbol, nil
	}
	return nil, "", fmt.Errorf("no open position on %s", symbol)
}

// toolClosePosition market-closes the full position and pushes the standard
// close notification. Bypasses the AI-cycle throttle by design: chat closes
// exist so the user can cut a losing trade early.
func (at *AutoTrader) toolClosePosition(symbol, side, reason string) string {
	pos, posSymbol, err := at.findOpenPosition(symbol, side)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	posSide, _ := pos["side"].(string)
	leverage := int(safeFloat(pos, "leverage"))
	if leverage < 1 {
		leverage = 1
	}

	var order map[string]interface{}
	if strings.EqualFold(posSide, "LONG") {
		order, err = at.trader.CloseLong(posSymbol, 0)
	} else {
		order, err = at.trader.CloseShort(posSymbol, 0)
	}
	if err != nil {
		logger.Warnf("⚠️ [Trader %s] telegram close_position %s failed: %v", at.id, posSymbol, err)
		return "ERROR: close failed: " + err.Error()
	}

	exitPrice := safeFloat(order, "price")
	pnl := safeFloat(order, "realizedPnl")
	logger.Infof("  ✓ Telegram manual close: %s %s @ %.2f (PnL %.2f)", posSymbol, posSide, exitPrice, pnl)

	closeReason := "Telegram 手动平仓"
	if reason != "" {
		closeReason += ": " + reason
	}
	closeMsg := formatCloseMessage(posSymbol, posSide, exitPrice, pnl, leverage, "manual", closeReason)
	at.notify(closeMsg)
	at.notifyTradeEmail(closeEmailSubject(posSymbol, posSide, pnl),
		closeTradeEmailHTML(posSymbol, posSide, exitPrice, pnl, leverage, "manual", closeReason),
		notify.FlattenMarkdown(closeMsg))
	return fmt.Sprintf("✅ Market-closed %s %s @ %.4g, PnL %.2f USDT (trade record pushed)", posSymbol, posSide, exitPrice, pnl)
}

// toolAdjustProtection overwrites SL/TP on an open position after validating
// the new prices sit on the correct side of the current market price.
func (at *AutoTrader) toolAdjustProtection(symbol, side string, stopLoss, takeProfit float64) string {
	pos, posSymbol, err := at.findOpenPosition(symbol, side)
	if err != nil {
		return "ERROR: " + err.Error()
	}
	posSide, _ := pos["side"].(string)
	if stopLoss <= 0 && takeProfit <= 0 {
		return "ERROR: provide at least one of stop_loss or take_profit (>0 to modify)"
	}

	price, err := at.trader.GetMarketPrice(posSymbol)
	if err != nil {
		return "ERROR: failed to fetch the current price: " + err.Error()
	}
	if err := validateProtectionSides(strings.EqualFold(posSide, "LONG"), price, stopLoss, takeProfit); err != nil {
		return "ERROR: " + err.Error()
	}

	if stopLoss > 0 {
		if err := at.trader.SetStopLoss(posSymbol, strings.ToUpper(posSide), 0, stopLoss); err != nil {
			return "ERROR: failed to set stop-loss: " + err.Error()
		}
	}
	if takeProfit > 0 {
		if err := at.trader.SetTakeProfit(posSymbol, strings.ToUpper(posSide), 0, takeProfit); err != nil {
			return "ERROR: failed to set take-profit: " + err.Error()
		}
	}

	logger.Infof("  ✓ Telegram protection update: %s %s SL %.4g TP %.4g (price %.4g)", posSymbol, posSide, stopLoss, takeProfit, price)
	var sb strings.Builder
	fmt.Fprintf(&sb, "✅ Updated %s %s protection (current price %.4g)", posSymbol, posSide, price)
	if stopLoss > 0 {
		fmt.Fprintf(&sb, "\nNew stop-loss: %.4g", stopLoss)
	}
	if takeProfit > 0 {
		fmt.Fprintf(&sb, "\nNew take-profit: %.4g", takeProfit)
	}
	return sb.String()
}

// toolListPendingOrders renders the resting limit orders for the chat AI.
func (at *AutoTrader) toolListPendingOrders() string {
	pending := at.pendingLimitOrders()
	if len(pending) == 0 {
		return "No resting limit orders."
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%d resting limit orders:\n", len(pending))
	for _, o := range pending {
		symbol, _ := o["symbol"].(string)
		side, _ := o["side"].(string)
		createdAt := int64(safeFloat(o, "createdAt"))
		age := ""
		if createdAt > 0 {
			age = fmt.Sprintf(" | age %s", roundDuration(time.Since(time.UnixMilli(createdAt)).Round(time.Minute)))
		}
		fmt.Fprintf(&sb, "- %s %s LIMIT @ %.4g | qty %.4g | %dx | SL %.4g TP %.4g%s\n",
			symbol, strings.ToUpper(side), safeFloat(o, "limitPrice"), safeFloat(o, "quantity"),
			int(safeFloat(o, "leverage")), safeFloat(o, "stopLoss"), safeFloat(o, "takeProfit"), age)
	}
	return sb.String()
}

// toolCancelLimitOrder cancels a resting limit order from the chat.
func (at *AutoTrader) toolCancelLimitOrder(symbol, side string) string {
	lo := at.limitOrderTrader()
	if lo == nil {
		return "ERROR: the current broker does not support limit orders"
	}
	if err := lo.CancelLimitOrder(symbol, side); err != nil {
		logger.Warnf("⚠️ [Trader %s] telegram cancel_order %s failed: %v", at.id, symbol, err)
		return "ERROR: cancel failed: " + err.Error()
	}
	logger.Infof("  ✓ Telegram manual cancel: %s %s limit order", symbol, side)
	scope := strings.ToUpper(side)
	if scope == "" {
		scope = "all sides"
	}
	return fmt.Sprintf("✅ Cancelled the limit order on %s (%s)", symbol, scope)
}

// ============================================================================
// Strategy modification
// ============================================================================

// toolUpdateStrategy deep-merges the patch into the persisted strategy,
// persists it, and hot-swaps the engine. Returns a human-readable summary.
func (at *AutoTrader) toolUpdateStrategy(patch map[string]any) (string, error) {
	if len(patch) == 0 {
		return "", fmt.Errorf("patch is empty")
	}

	current, row, err := at.loadEditableStrategy()
	if err != nil {
		return "", err
	}
	before := current

	merged, err := store.MergeStrategyConfig(current, patch)
	if err != nil {
		return "", fmt.Errorf("failed to merge config: %w", err)
	}
	merged.ClampLimits()

	if row != nil {
		if err := row.SetConfig(&merged); err != nil {
			return "", err
		}
		if err := at.store.Strategy().Update(row); err != nil {
			return "", fmt.Errorf("failed to save strategy: %w", err)
		}
	} else {
		newRow := &store.Strategy{ID: "default", Name: "默认策略", IsDefault: true}
		if err := newRow.SetConfig(&merged); err != nil {
			return "", err
		}
		if err := at.store.Strategy().Create(newRow); err != nil {
			return "", fmt.Errorf("failed to save strategy: %w", err)
		}
	}

	at.UpdateStrategy(&merged)

	changes := strategyDiff(before, merged)
	var sb strings.Builder
	sb.WriteString("✅ Strategy updated; effective from the next decision cycle\n")
	if len(changes) == 0 {
		sb.WriteString("(no config values changed)")
	} else {
		sb.WriteString("Changes:\n")
		for _, c := range changes {
			sb.WriteString("- " + c + "\n")
		}
	}
	for _, w := range store.StrategyClampWarnings(before, merged, "en") {
		sb.WriteString("⚠️ " + w + "\n")
	}
	return sb.String(), nil
}

// loadEditableStrategy loads the persisted default strategy (or the built-in
// default when none exists) together with its store row (nil if unsaved).
func (at *AutoTrader) loadEditableStrategy() (store.StrategyConfig, *store.Strategy, error) {
	if row, err := at.store.Strategy().GetDefault(); err == nil && row != nil {
		if parsed, perr := row.ParseConfig(); perr == nil && parsed != nil {
			return *parsed, row, nil
		}
	}
	return store.GetDefaultStrategyConfig("zh"), nil, nil
}

// strategyDiff renders the changed strategy fields as readable lines.
func strategyDiff(before, after store.StrategyConfig) []string {
	changes := make([]string, 0, 12)
	add := func(format string, args ...any) {
		changes = append(changes, fmt.Sprintf(format, args...))
	}

	b, a := before.CoinSource.StaticCoins, after.CoinSource.StaticCoins
	if !equalStringSlices(b, a) {
		add("Candidate coins: [%s] → [%s]", strings.Join(b, ","), strings.Join(a, ","))
	}

	bk, ak := before.Indicators.Klines, after.Indicators.Klines
	if bk.PrimaryTimeframe != ak.PrimaryTimeframe {
		add("Primary timeframe: %s → %s", bk.PrimaryTimeframe, ak.PrimaryTimeframe)
	}
	if bk.LongerTimeframe != ak.LongerTimeframe {
		add("Longer timeframe: %s → %s", bk.LongerTimeframe, ak.LongerTimeframe)
	}
	if !equalStringSlices(bk.SelectedTimeframes, ak.SelectedTimeframes) {
		add("Analysis timeframes: [%s] → [%s]", strings.Join(bk.SelectedTimeframes, ","), strings.Join(ak.SelectedTimeframes, ","))
	}
	if bk.PrimaryCount != ak.PrimaryCount {
		add("Kline count: %d → %d", bk.PrimaryCount, ak.PrimaryCount)
	}

	brc, arc := before.RiskControl, after.RiskControl
	if brc.MaxPositions != arc.MaxPositions {
		add("Max positions: %d → %d", brc.MaxPositions, arc.MaxPositions)
	}
	if brc.MinConfidence != arc.MinConfidence {
		add("Min confidence: %d → %d", brc.MinConfidence, arc.MinConfidence)
	}
	if brc.MinPositionSize != arc.MinPositionSize {
		add("Min position size: %.1f → %.1f USDT", brc.MinPositionSize, arc.MinPositionSize)
	}
	if brc.BTCETHMaxLeverage != arc.BTCETHMaxLeverage {
		add("BTC/ETH max leverage: %d → %d", brc.BTCETHMaxLeverage, arc.BTCETHMaxLeverage)
	}
	if brc.AltcoinMaxLeverage != arc.AltcoinMaxLeverage {
		add("Altcoin max leverage: %d → %d", brc.AltcoinMaxLeverage, arc.AltcoinMaxLeverage)
	}
	if brc.BTCETHMaxPositionValueRatio != arc.BTCETHMaxPositionValueRatio {
		add("BTC/ETH position value ratio cap: %.1f → %.1f", brc.BTCETHMaxPositionValueRatio, arc.BTCETHMaxPositionValueRatio)
	}
	if brc.AltcoinMaxPositionValueRatio != arc.AltcoinMaxPositionValueRatio {
		add("Altcoin position value ratio cap: %.1f → %.1f", brc.AltcoinMaxPositionValueRatio, arc.AltcoinMaxPositionValueRatio)
	}
	if brc.MaxMarginUsage != arc.MaxMarginUsage {
		add("Max margin usage: %.0f%% → %.0f%%", brc.MaxMarginUsage*100, arc.MaxMarginUsage*100)
	}
	if brc.MinRiskRewardRatio != arc.MinRiskRewardRatio {
		add("Min risk/reward ratio: %.1f → %.1f", brc.MinRiskRewardRatio, arc.MinRiskRewardRatio)
	}
	if before.CustomPrompt != after.CustomPrompt {
		add("Custom prompt updated")
	}
	return changes
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ============================================================================
// Market data formatting
// ============================================================================

// formatMarketForChat renders a compact market snapshot for the chat AI.
func formatMarketForChat(data *market.Data) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s price %.4g USDT (1h %+.2f%% / 4h %+.2f%%)\n",
		data.Symbol, data.CurrentPrice, data.PriceChange1h, data.PriceChange4h)
	if data.OpenInterest != nil {
		fmt.Fprintf(&sb, "Open interest: %.4g\n", data.OpenInterest.Latest)
	}
	fmt.Fprintf(&sb, "Funding rate: %.4f%%\n", data.FundingRate*100)

	timeframes := make([]string, 0, len(data.TimeframeData))
	for tf := range data.TimeframeData {
		timeframes = append(timeframes, tf)
	}
	sortStrings(timeframes)
	for _, tf := range timeframes {
		series := data.TimeframeData[tf]
		if series == nil {
			continue
		}
		fmt.Fprintf(&sb, "\n[%s] ", tf)
		if n := len(series.Klines); n > 0 {
			last := series.Klines[n-1]
			fmt.Fprintf(&sb, "Close %.4g H %.4g L %.4g | ", last.Close, last.High, last.Low)
		}
		if n := len(series.EMA20Values); n > 0 {
			fmt.Fprintf(&sb, "EMA20 %.4g ", series.EMA20Values[n-1])
		}
		if n := len(series.EMA50Values); n > 0 {
			fmt.Fprintf(&sb, "EMA50 %.4g ", series.EMA50Values[n-1])
		}
		if n := len(series.MACDValues); n > 0 {
			fmt.Fprintf(&sb, "| MACD %.4g ", series.MACDValues[n-1])
		}
		if n := len(series.RSI14Values); n > 0 {
			fmt.Fprintf(&sb, "| RSI14 %.1f ", series.RSI14Values[n-1])
		} else if n := len(series.RSI7Values); n > 0 {
			fmt.Fprintf(&sb, "| RSI7 %.1f ", series.RSI7Values[n-1])
		}
		if series.ATR14 > 0 {
			fmt.Fprintf(&sb, "| ATR14 %.4g", series.ATR14)
		}
		if n := len(series.BOLLUpper); n > 0 {
			fmt.Fprintf(&sb, "\nBOLL upper %.4g / mid %.4g / lower %.4g",
				series.BOLLUpper[n-1], series.BOLLMiddle[n-1], series.BOLLLower[n-1])
		}
		sb.WriteString("\n")
	}
	return strings.TrimRight(sb.String(), "\n")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// telegramAgentSystemPrompt builds the system prompt for agentic chat.
func (at *AutoTrader) telegramAgentSystemPrompt() string {
	var sb strings.Builder
	sb.WriteString(at.telegramChatContext())
	sb.WriteString("\nYou can call tools. Rules:\n")
	sb.WriteString("- Before answering anything about price, market, or indicators, call get_market_data or get_latest_price for fresh data; never invent prices.\n")
	sb.WriteString("- Use get_account_status / get_positions for account and position state.\n")
	sb.WriteString("- When the user asks to close a position or cut a loss early: confirm the position with get_positions first, then execute with close_position (market close of the full position, bypasses the minimum hold time), then report the exit price and PnL to the user.\n")
	sb.WriteString("- When the user asks to tighten or move a stop-loss, or adjust a take-profit, use adjust_protection (a long stop-loss must be below the current price; a short stop-loss must be above it).\n")
	sb.WriteString("- Use list_pending_orders when the user asks about resting orders; when the user asks to cancel one, confirm it exists first, then call cancel_order (GTC orders never expire).\n")
	sb.WriteString("- close_position, adjust_protection and cancel_order execute real actions: call them only on explicit user intent; when unsure, confirm with the user first. Never open or close positions on your own initiative.\n")
	sb.WriteString("- When the user asks to change the strategy, inspect the current config with get_strategy first, then submit a partial patch with update_strategy (untouched fields stay unchanged), and report the exact changes to the user.\n")
	sb.WriteString("- If a tool returns ERROR, tell the user the reason honestly.\n")
	sb.WriteString("- Always reply to the user in Simplified Chinese, plain text, under 800 characters.")
	return sb.String()
}
