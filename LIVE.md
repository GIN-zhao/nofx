# NOFX 实盘交易说明（TRADING_MODE=live）

`live-trading` 分支新增：机器人可直连 OKX 真实账户（或 OKX 模拟盘 demo），替代本地
模拟账本执行交易。行情、AI 决策、Telegram 推送与指令、风控节流逻辑全部不变，只换了
执行交易的 broker。配置方法见 [DEPLOY.md](DEPLOY.md) §3.5。

> ⚠️ 实盘涉及真实资金。请先 `OKX_DEMO=1` 在 OKX 模拟盘完整验证一个交易日以上，
> 确认开仓/止损/止盈/平仓推送都符合预期后再切 `OKX_DEMO=0`。

## 1. 三种运行模式对比

| | paper（默认） | live + OKX_DEMO=1 | live + OKX_DEMO=0 |
| :--- | :--- | :--- | :--- |
| 交易场所 | 本地 SQLite 账本 | OKX 模拟盘 | **OKX 实盘** |
| 资金 | 虚拟 USDT | 交易所虚拟资金 | **真实 USDT** |
| 需要 OKX API key | 否 | 是 | 是 |
| SL/TP 执行方 | 本地周期检查（默认 10s 一次） | 交易所策略委托（实时触发） | 交易所策略委托（实时触发） |
| 机器人宕机时持仓 | 账本重启恢复，SL/TP 恢复 | 交易所侧继续保护 | 交易所侧继续保护 |
| 启动日志标识 | `Paper trader ready` | `🎮 OKX 模拟盘` | `🚨 OKX 实盘` |

三种模式下 AI 决策周期、Telegram 双向指令（平仓/改止损）、风控（最大持仓数、
仓位占比、最小仓位、节流）行为完全一致。

## 2. 架构：可插拔 broker

所有交易动作通过 `trader/types.Trader` 接口（trader/types/interface.go），
`main.go` 按 `TRADING_MODE` 选择实现：

```
types.Trader 接口
├── trader/paper    本地模拟账本（默认）
└── trader/okxlive  OKX v5 私有 REST（本分支新增）
```

`trader/okxlive` 三个文件的职责：

| 文件 | 内容 |
| :--- | :--- |
| `trader.go` | HMAC-SHA256 签名客户端、账户校验与双向持仓切换、合约参数（ctVal/lotSz/minSz/tickSz）缓存 |
| `orders.go` | 市价开/平仓（张数换算）、SL/TP 策略委托（挂单/改单/撤单）、杠杆设置 |
| `limits.go` | 限价挂单（tickSz 取整 + attachAlgoOrds 附带 SL/TP）、挂单成交轮询、撤单 |
| `account.go` | 余额/持仓/最新价（映射为 paper 兼容格式）、服务端平仓检测（CheckStops） |

## 3. OKX 账户要求

- **合约类型**：USDT 永续（SWAP），其他品种（币本位、交割、现货）不下单。
- **持仓模式**：双向持仓 (long_short_mode)。启动时若检测到单向持仓会自动尝试切换，
  账户有持仓或挂单时切换会失败——先在 OKX 网页平掉，或手动切换后重启。
- **保证金模式**：默认全仓（`OKX_ISOLATED=0`），可切逐仓。
- **API key 权限**：只需「交易」，不要勾选「提币」；建议绑定服务器 IP 白名单。

## 4. 交易行为细节

### 下单

- AI 决策给出的是**币的数量**（如 0.05 BTC），broker 按 `张数 = 数量 / ctVal`
  换算并向下取整到 lotSz；低于最小张数直接报错（不会部分成交）。
- 开仓前自动撤掉该币该方向的旧策略委托（防止残留保护单干扰）、设置杠杆、然后市价单。

### 限价挂单（GTC maker 单，paper + live 一致）

AI 可输出 `order_type=limit` + `limit_price` 在结构位挂限价单（GTC，永不过期），
等待回踩成交而不是市价追单。行为细节：

- **挂单价按 tickSz 取整**（OKX 合约参数），方向必须挂在现价远端（买单低于现价、
  卖单高于现价），可立即成交的限价单会被拒绝——那是市价单的活。
- **SL/TP 随挂单提交**（OKX `attachAlgoOrds`）：成交（含部分成交）即自动激活
  策略委托，撤单/过期即失效——不需要机器人二次挂保护单。
- **成交检测**：机器人每 60 秒轮询订单状态，`live → filled` 转换时推送 Telegram
  + 邮件（成交价 = avgPx）。paper 账本在价格穿越限价时按限价成交（0.02% maker
  费率），未成交挂单预留保证金。
- **生命周期**：每个决策周期 AI 重新评估挂单——结构失效用 `cancel_long`/`cancel_short`
  撤单；改价 = 先撤后挂（同一周期执行）。机器人重启后挂单自动恢复
  （paper 读本地 NEW 状态 LIMIT 单；live 用本地意图行与 OKX orders-pending 对账）。
- 同币种同时只允许一张挂单；挂单占用持仓名额。

### 止损 / 止盈（挂交易所侧）

- 以 OKX 策略委托（algo order）挂在交易所：单腿 conditional，双腿 OCO，触发后市价成交。
- **机器人宕机 SL/TP 依然有效**，由 OKX 服务器触发。
- 单独修改一腿时（如「把 BTC 止损上移」），另一腿价格自动保留，不会丢。

### AI 移动止损止盈（adjust_long / adjust_short）

SL/TP 不是开仓后固定不变。AI 每个决策周期（5 分钟）重新评估所有持仓的保护单，
通过 `adjust_long`/`adjust_short` 决策移动它们：趋势确认后把止损追踪到结构位
（波段低点/EMA）、强势推进后移保本、按动能延展或前移止盈，也可为波动合理放宽。
行为细节：

- AI 看到的持仓上下文包含**当前 SL/TP、峰值盈亏、持仓时长**，移损决策有据可依。
- 新价格必须在现价正确一侧（多头止损 < 现价 < 止盈，空头镜像），执行前校验。
- paper：直接改账本持仓的 SL/TP，10s 止损检查按新价位触发；live：撤旧策略委托后
  重新挂出（未修改的一腿自动保留原价），调整即时在交易所生效。
- 每次实际调整推送 Telegram「🛡 保护单已调整」（旧值 → 新值 + AI 理由）；
  Telegram 手动指令（「把 X 止损上移到 Y」）与 AI 走同一执行路径和校验。

### 平仓

- 全平走 OKX close-position 接口（自动撤掉该仓位的策略委托）；部分平仓走 reduce-only 市价单。
- 平仓后从 positions-history 拉取交易所计算的真实盈亏用于推送。

### 服务端平仓检测（CheckStops）

周期轮询 positions-history，发现以下平仓会推送 Telegram：

- 止损/止盈触发（通过 algo 历史单匹配类型）
- 爆仓 / ADL（强平记录）
- 在 OKX 网页手动平仓

机器人自己发起的平仓不会重复推送（内部记录了已发起平仓的去重表）。

### 交易节流（与 paper 一致）

最小持仓 90 分钟、噪声区间不平仓、平仓后 4 小时同币种禁止再入场——live 模式同样生效，
防止 AI 频繁开平被手续费磨损。紧急情况（亏损 ≤ -3% 或盈利 ≥ +8%）可提前平，
Telegram 自然语言指令（「平掉 BTC」）不受节流限制。

## 5. 安全机制

- **缺 key 快速失败**：`TRADING_MODE=live` 而未配 OKX key 时启动直接报错。
- **demo/实盘醒目标识**：demo 启动打 `🎮`，实盘打 `🚨 ... 所有开平仓均为真实交易！`。
- **签名不随重定向外发**：所有私有请求禁止 HTTP 重定向携带凭据（`CheckRedirect`
  返回 `ErrUseLastResponse`），响应体限制 8 MB。
- **AI 风控约束继续生效**：Telegram 让 AI 平仓/改止损仍走风控方向校验
  （long 的止损必须低于现价等），非法参数直接拒绝。

## 6. 已知限制

- 仅 REST 轮询（5 分钟决策周期 + 90s 止损检查），无 WebSocket 行情；SL/TP 交给
  交易所侧实时触发弥补延迟。
- `TRADING_MODE=live` 时 SQLite 仍记录决策与权益快照（供 `/status` 与胜率统计），
  但真实持仓/权益以 OKX 账户为准；paper 账本的持仓表在 live 模式下不再写入。
- API key 未绑定 IP 白名单时 OKX 会报 `50113 该服务需完成验证`。
- 不支持组合保证金账户（single-ccy / spot-diy 模式未验证）。

## 7. 上实盘检查清单

1. `OKX_DEMO=1` 跑通一个交易日：开仓 → SL/TP 挂单可见 → 平仓推送 → `/positions` 正常。
2. 在 OKX 网页手动平一个仓，确认机器人能检测到并推送。
3. 重启机器人，确认持仓与 SL/TP 显示不丢（实时从 OKX 读取）。
4. 确认风控参数：候选币种、最大持仓数、单仓占比、最低信心度（Telegram「改策略」可调）。
5. 切 `OKX_DEMO=0`，从最小仓位开始观察。
