package trader

import (
	"fmt"
	"html"
	"strings"
	"time"

	"nofx/kernel"
)

// ============================================================================
// Trade email rendering — an inline-styled HTML card that renders in Gmail,
// QQ Mail and Outlook. All styles are inline (no external CSS); the plain
// text fallback is the Telegram message with Markdown markers stripped.
// ============================================================================

const (
	emailAccentLong  = "#16a34a" // green — open long / profit
	emailAccentShort = "#dc2626" // red — open short / loss
)

type emailRow struct {
	label string
	value string
	color string // empty = default text color
}

// openTradeEmailHTML renders the position-open email card.
func openTradeEmailHTML(d *kernel.Decision, side string, fillPrice, margin, quantity float64) string {
	long := strings.EqualFold(side, "long")
	accent := emailAccentShort
	sideLabel := "做空 · SHORT"
	if long {
		accent = emailAccentLong
		sideLabel = "做多 · LONG"
	}

	trend1h, trend4h := marketTrend(d.Symbol)
	rows := []emailRow{
		{label: "方向", value: sideLabel, color: accent},
		{label: "开仓价", value: fmt.Sprintf("%.2f", fillPrice)},
		{label: "市场走向", value: fmt.Sprintf("1h <span style='color:%s'>%+.2f%%</span> / 4h <span style='color:%s'>%+.2f%%</span>",
			trendColor(trend1h), trend1h, trendColor(trend4h), trend4h)},
		{label: "本金 (保证金)", value: fmt.Sprintf("%.2f USDT", margin)},
		{label: "杠杆", value: fmt.Sprintf("%dx", d.Leverage)},
		{label: "仓位价值", value: fmt.Sprintf("%.2f USDT (%.4f %s)", margin*float64(d.Leverage), quantity, coinName(d.Symbol))},
		{label: "止损 🛑", value: fmt.Sprintf("%.2f", d.StopLoss), color: emailAccentShort},
		{label: "止盈 🎯", value: fmt.Sprintf("%.2f", d.TakeProfit), color: emailAccentLong},
		{label: "信心度", value: fmt.Sprintf("%d%%", d.Confidence)},
	}

	title := fmt.Sprintf("📉 开仓 %s", html.EscapeString(d.Symbol))
	if long {
		title = fmt.Sprintf("📈 开仓 %s", html.EscapeString(d.Symbol))
	}
	subtitle := fmt.Sprintf("AI 多周期趋势决策 · %s", time.Now().Format("2006-01-02 15:04:05"))
	return tradeEmailHTML(accent, title, subtitle, rows, d.Reasoning)
}

// closeTradeEmailHTML renders the position-close email card.
func closeTradeEmailHTML(symbol, side string, exitPrice, pnl float64, leverage int, closeType, reasoning string) string {
	long := strings.EqualFold(side, "long")
	sideLabel := "SHORT"
	if long {
		sideLabel = "LONG"
	}

	pnlColor := emailAccentShort
	pnlSign := ""
	if pnl >= 0 {
		pnlColor = emailAccentLong
		pnlSign = "+"
	}

	rows := []emailRow{
		{label: "方向", value: sideLabel, color: sideColor(long)},
		{label: "退出价", value: fmt.Sprintf("%.2f", exitPrice)},
		{label: "盈亏", value: fmt.Sprintf("%s%.2f USDT", pnlSign, pnl), color: pnlColor},
		{label: "杠杆", value: fmt.Sprintf("%dx", leverage)},
		{label: "平仓原因", value: closeTypeLabel(closeType)},
	}

	icon := "❌"
	verdict := "亏损"
	if pnl >= 0 {
		icon = "✅"
		verdict = "盈利"
	}
	title := fmt.Sprintf("%s 平仓 %s · %s %s%.2f USDT", icon, html.EscapeString(symbol), verdict, pnlSign, pnl)
	subtitle := fmt.Sprintf("%s · %s", closeTypeLabel(closeType), time.Now().Format("2006-01-02 15:04:05"))
	return tradeEmailHTML(pnlColor, title, subtitle, rows, reasoning)
}

// tradeEmailHTML assembles the card: colored header, label/value table,
// optional AI-analysis block and a footer.
func tradeEmailHTML(accent, title, subtitle string, rows []emailRow, analysis string) string {
	var b strings.Builder
	b.WriteString(`<div style="background:#f0f2f5;padding:24px 12px;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI','PingFang SC','Hiragino Sans GB','Microsoft YaHei',sans-serif;">`)
	b.WriteString(`<div style="max-width:520px;margin:0 auto;background:#ffffff;border-radius:12px;overflow:hidden;border:1px solid #e5e7eb;">`)

	fmt.Fprintf(&b,
		`<div style="background:%s;padding:18px 24px;">
<div style="font-size:18px;font-weight:700;color:#ffffff;">%s</div>
<div style="font-size:12px;color:rgba(255,255,255,0.85);margin-top:6px;">%s</div>
</div>`, accent, title, html.EscapeString(subtitle))

	b.WriteString(`<table style="width:100%;border-collapse:collapse;">`)
	for _, r := range rows {
		color := "#1f2937"
		if r.color != "" {
			color = r.color
		}
		fmt.Fprintf(&b,
			`<tr>
<td style="padding:9px 24px;font-size:13px;color:#6b7280;width:120px;vertical-align:top;">%s</td>
<td style="padding:9px 24px;font-size:14px;font-weight:600;color:%s;text-align:right;">%s</td>
</tr>`, html.EscapeString(r.label), color, r.value)
	}
	b.WriteString(`</table>`)

	if strings.TrimSpace(analysis) != "" {
		fmt.Fprintf(&b,
			`<div style="padding:14px 24px 18px;background:#f9fafb;border-top:1px solid #f3f4f6;">
<div style="font-size:12px;color:#9ca3af;margin-bottom:6px;">🧠 AI 分析</div>
<div style="font-size:13px;line-height:1.7;color:#374151;">%s</div>
</div>`, html.EscapeString(truncate(strings.TrimSpace(analysis), 700)))
	}

	b.WriteString(`<div style="padding:10px 24px;background:#f9fafb;border-top:1px solid #f3f4f6;font-size:11px;color:#9ca3af;">NOFX 自动交易系统 · 此邮件由系统自动发送，请勿回复</div>`)
	b.WriteString(`</div></div>`)
	return b.String()
}

// closeTypeLabel maps a close type to its display label.
func closeTypeLabel(closeType string) string {
	switch closeType {
	case "ai":
		return "AI 决策平仓"
	case "manual":
		return "手动平仓 (Telegram)"
	case "stop_loss":
		return "触发止损 🛑"
	case "take_profit":
		return "触发止盈 🎯"
	case "liquidation":
		return "爆仓 💥"
	default:
		return "平仓"
	}
}

func sideColor(long bool) string {
	if long {
		return emailAccentLong
	}
	return emailAccentShort
}

func trendColor(v float64) string {
	if v >= 0 {
		return emailAccentLong
	}
	return emailAccentShort
}

// coinName strips the USDT quote suffix ("BTCUSDT" -> "BTC").
func coinName(symbol string) string {
	return strings.TrimSuffix(strings.ToUpper(symbol), "USDT")
}
