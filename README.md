# NOFX — OKX 行情 + AI 决策 + 模拟/实盘交易 + Telegram 推送

精简版 NOFX：只用 OKX 公开行情，由大模型做交易决策，并通过 Telegram bot 推送每笔交易的详细信息。默认在本地 SQLite 账本上模拟交易（无需交易所 API key）；`TRADING_MODE=live` 可直连 OKX 真实/模拟账户执行真实交易（详见 [LIVE.md](LIVE.md)）。

已移除：Web 前端、多交易所适配、网格策略等冗余模块。

## 功能

- **OKX 实时行情**：USDT 永续合约 K 线（多周期）、EMA/MACD/RSI/ATR/BOLL、持仓量、资金费率，全部来自 OKX v5 公开 REST。
- **双交易模式**：默认本地模拟盘；`TRADING_MODE=live` 可直连 OKX 真实/模拟（demo）账户（USDT 永续、双向持仓），SL/TP 挂交易所侧策略委托，服务端平仓（止损/止盈/爆仓/手动）自动检测并推送。详见 [LIVE.md](LIVE.md)。
- **AI 决策**：将行情 + 账户 + 持仓（含当前 SL/TP、峰值盈亏、持仓时长）+ 挂单 + 历史交易统计组装进 prompt，由配置的 LLM 输出结构化决策（开多/开空/平仓/撤挂单/移保护单/持有，含止损、止盈、杠杆、仓位大小、信心度）。支持**限价挂单**（`order_type=limit`）：AI 可在结构位（EMA 回踩、前高前低、布林带边缘）挂 GTC 限价单等待回踩成交，而不是市价追单；每个周期重新评估挂单，结构失效时用 `cancel_long`/`cancel_short` 撤单，改价=先撤后挂。
- **AI 移动止损止盈**：SL/TP 不是开仓后固定不变——AI 每个周期用 `adjust_long`/`adjust_short` 重新评估持仓保护：趋势确认后把止损追踪到结构位（波段低点/EMA）、强势推进后移保本、按动能延展或前移止盈；Telegram 同步推送「保护单已调整」。手动指令（「把 BTC 止损上移到 78000」）与 AI 走同一执行路径。
- **本地模拟交易**：SQLite 账本（trader/positions/orders/equity 表），市价即时成交（0.05% taker）/限价挂单成交（0.02% maker），未成交挂单预留保证金，强制止损/止盈，按 `1/杠杆` 估算爆仓价，重启后账本与挂单自动恢复。
- **Telegram 推送**：开仓/挂单/成交/平仓消息包含策略、币种现价与 1h/4h 涨跌（市场走向）、本金（保证金）、杠杆、仓位价值、止损止盈、信心度和 AI 分析；触发止损/止盈/爆仓/限价成交也会推送。连续 3 次周期失败自动进入安全模式并推送告警。
- **邮件通知**：配置 `EMAIL_TOKEN` 后，每次开仓/平仓/限价成交（含止损/止盈/爆仓/手动平仓）同步发邮件到配置的收件箱；其余事件不发邮件。
- **Telegram 双向指令**：直接给 bot 发消息即可查询和控制（仅限配置的 chat）：`/status` 账户总览、`/positions` 持仓明细、`/trades` 最近平仓、`/pause` 暂停开仓、`/resume` 恢复开仓、`/help` 帮助；自然语言还可查挂单（`list_pending_orders`）、撤挂单（`cancel_order`）；发任意问题 AI 会结合当前账户与持仓状态回答。
- **风控兜底**：最大持仓数、BTC/ETH 与山寨币仓位占比上限、最小仓位金额、SL/TP 价格合法性校验（方向错误立即拒绝开仓）。

## 快速开始

```bash
cp .env.example .env   # 填入 AI_API_KEY（和 Telegram 配置）
go build -o nofx .
./nofx
```

默认候选币种 BTC / ETH / SOL，每 300 秒一个决策周期（`SCAN_INTERVAL` 可调，最小 30s），初始本金 1000 USDT（`INITIAL_BALANCE`）。

服务器部署、进程管理（systemd）、AI provider 协议选择与代理配置的完整说明见 [DEPLOY.md](DEPLOY.md)。

## 环境变量

| 变量 | 说明 | 默认 |
| :--- | :--- | :--- |
| `DB_PATH` | SQLite 文件路径 | `data/data.db` |
| `AI_PROVIDER` | deepseek / openai / claude / qwen / gemini / grok / kimi / minimax | `deepseek` |
| `AI_MODEL` | 模型名，留空用 provider 默认 | 空 |
| `AI_API_KEY` | AI key（也可用 `DEEPSEEK_API_KEY` 等常规变量） | 必填 |
| `TELEGRAM_BOT_TOKEN` | @BotFather 创建 bot 获得 | 空（禁用推送） |
| `TELEGRAM_CHAT_ID` | 目标 chat id | 空（禁用推送） |
| `EMAIL_TOKEN` | Cloudflare Email Sending token（cfut_ 开头），每次开/平仓发邮件 | 空（禁用邮件） |
| `EMAIL_TO` | 收件人（逗号分隔） | `1599601858@qq.com,gincodebug@gmail.com,caizhongrui2001@163.com` |
| `INITIAL_BALANCE` | 初始本金 USDT（仅首次建账生效） | `1000` |
| `SCAN_INTERVAL` | 决策周期秒数 | `300` |
| `STOP_CHECK_INTERVAL` | 止损/止盈/挂单成交检查间隔秒数（5-60） | `10` |
| `OKX_BASE_URL` | OKX REST 地址（公开行情 + 私有交易） | `https://www.okx.com` |
| `TRADING_MODE` | `paper` 本地模拟 / `live` OKX 真实账户 | `paper` |
| `OKX_API_KEY` | OKX API key（仅 live；权限只需「交易」） | 空 |
| `OKX_SECRET_KEY` | OKX secret key（仅 live） | 空 |
| `OKX_PASSPHRASE` | OKX API 口令（仅 live） | 空 |
| `OKX_DEMO` | `1` OKX 模拟盘 / `0` 实盘（仅 live） | `0` |
| `OKX_ISOLATED` | `1` 逐仓 / `0` 全仓（仅 live） | `0` |

## 交易周期流程

1. 独立止损检查：默认每 10 秒检查一次止损/止盈/爆仓与限价挂单成交（`STOP_CHECK_INTERVAL` 可调，不依赖决策周期），触发/成交后推送 Telegram + 邮件（限价成交时 SL/TP 自动挂载）；每个决策周期开始时也会再查一遍。
2. 组装上下文：账户权益、持仓（当前 SL/TP、峰值盈亏、持仓时长）、未成交挂单（含挂单年龄与距现价距离）、最近平仓记录、胜率/盈亏比/最大回撤。
3. 拉取候选币种多周期 K 线与指标，调用 LLM 输出决策。
4. 持久化决策与权益快照，然后按「先平仓、再撤挂单、后开仓，高信心优先」执行（同一周期可对同币先撤旧单再挂新单换价）。
5. 节流保护：最小持仓 90 分钟（价格亏损 ≤ -3% 或盈利 ≥ +8% 可提前平），噪声区间（90 分钟~3 小时、-2%~+3%）不平，平仓后 4 小时内禁止同币种再入场；同币种已有挂单时禁止再挂新单。限价单必须挂在现价远端（买单低于现价、卖单高于现价），可立即成交的限价单会被拒绝。

> 邮件通知在交易后几秒内提交到 Cloudflare 发信队列；收件箱的最终到达时间还取决于 QQ/Gmail 的入站投递，偶有几分钟延迟属正常。

## 目录结构

```
main.go               启动装配
config/               进程配置（.env）
market/               OKX 公开行情 + 指标计算
kernel/               AI 决策引擎（prompt 组装、决策解析、风控参数）
trader/               自动交易循环（周期调度、节流、风控、Telegram 消息）
trader/paper/         本地模拟账本 broker
trader/okxlive/       OKX 实盘/demo broker（TRADING_MODE=live 时启用）
trader/types/         broker 接口
store/                GORM + SQLite 持久层
mcp/                  多 provider LLM 客户端
notify/               Telegram bot 推送
```

## 免责声明

本项目仅用于模拟交易研究，不构成投资建议。模拟结果不代表实盘表现。
