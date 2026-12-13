package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Global configuration instance
var global *Config

// Config is the global configuration (loaded from .env / environment).
// Trading parameters (risk controls, indicators, prompts) live in the
// strategy row in the database; this struct only holds process-level config.
type Config struct {
	// Database (SQLite)
	DBType string // sqlite
	DBPath string // SQLite database file path

	// AI strategy brain (LLM)
	AIProvider string // deepseek / openai / claude / qwen / gemini / grok / kimi / minimax
	AIModel    string // optional; empty = provider default
	AIAPIKey   string
	AIBaseURL  string // optional; OpenAI-compatible base URL (e.g. https://open.bigmodel.cn/api/paas/v4)

	// Telegram notifier
	TelegramBotToken string
	TelegramChatID   string

	// Email notifier (Cloudflare Email Sending; trade open/close only)
	EmailToken     string
	EmailAccountID string // empty = built-in default account
	EmailFrom      string // empty = built-in default sender
	EmailTo        []string

	// Paper trading
	InitialBalance    float64 // simulated account principal (USDT)
	ScanInterval      int     // seconds between trading cycles
	StopCheckInterval int     // seconds between SL/TP/limit-fill checks (5-60, default 10)

	// Market data
	OKXBaseURL string // OKX public REST base URL

	// Live/demo trading (OKX private REST)
	TradingMode     string // "paper" (default) or "live"
	OKXAPIKey       string
	OKXSecretKey    string
	OKXPassphrase   string
	OKXDemo         bool // OKX demo-trading environment
	OKXCrossMargin  bool // cross margin (default true)
}

// MustInit initializes global configuration or panics.
func MustInit() {
	if err := initConfig(); err != nil {
		panic(fmt.Sprintf("config: %v", err))
	}
}

// Init initializes global configuration (from .env). Prefer MustInit from main.
func Init() {
	if err := initConfig(); err != nil {
		fmt.Fprintf(os.Stderr, "config init failed: %v\n", err)
	}
}

// providerAPIKeyEnv maps provider names to their conventional API key env var.
var providerAPIKeyEnv = map[string]string{
	"deepseek": "DEEPSEEK_API_KEY",
	"openai":   "OPENAI_API_KEY",
	"claude":   "ANTHROPIC_API_KEY",
	"qwen":     "QWEN_API_KEY",
	"gemini":   "GEMINI_API_KEY",
	"grok":     "GROK_API_KEY",
	"kimi":     "KIMI_API_KEY",
	"minimax":  "MINIMAX_API_KEY",
}

func initConfig() error {
	cfg := &Config{
		DBType:         "sqlite",
		DBPath:         "data/data.db",
		AIProvider:     "deepseek",
		InitialBalance: 1000,
		ScanInterval:   300,
		OKXBaseURL:     "https://www.okx.com",
	}

	if v := os.Getenv("DB_TYPE"); v != "" {
		cfg.DBType = strings.ToLower(v)
	}
	if v := os.Getenv("DB_PATH"); v != "" {
		cfg.DBPath = v
	}

	// AI provider / model / key
	if v := os.Getenv("AI_PROVIDER"); v != "" {
		cfg.AIProvider = strings.ToLower(strings.TrimSpace(v))
	}
	cfg.AIModel = strings.TrimSpace(os.Getenv("AI_MODEL"))
	cfg.AIBaseURL = strings.TrimSpace(os.Getenv("AI_BASE_URL"))
	cfg.AIAPIKey = strings.TrimSpace(os.Getenv("AI_API_KEY"))
	if cfg.AIAPIKey == "" {
		// Fall back to provider-specific conventional env vars
		if envName, ok := providerAPIKeyEnv[cfg.AIProvider]; ok {
			cfg.AIAPIKey = strings.TrimSpace(os.Getenv(envName))
		}
	}

	// Telegram notifier
	cfg.TelegramBotToken = strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	cfg.TelegramChatID = strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID"))

	// Email notifier (token empty → disabled; recipients have a built-in default)
	cfg.EmailToken = strings.TrimSpace(os.Getenv("EMAIL_TOKEN"))
	cfg.EmailAccountID = strings.TrimSpace(os.Getenv("EMAIL_ACCOUNT_ID"))
	cfg.EmailFrom = strings.TrimSpace(os.Getenv("EMAIL_FROM"))
	cfg.EmailTo = splitList(os.Getenv("EMAIL_TO"), defaultEmailRecipients)

	// Paper trading
	if v := os.Getenv("INITIAL_BALANCE"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			cfg.InitialBalance = f
		}
	}
	if v := os.Getenv("SCAN_INTERVAL"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 30 {
			cfg.ScanInterval = n
		}
	}
	// Independent SL/TP/limit-fill check cadence (default 10s, clamped 5-60)
	cfg.StopCheckInterval = 10
	if v := os.Getenv("STOP_CHECK_INTERVAL"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.StopCheckInterval = n
		}
	}
	if cfg.StopCheckInterval < 5 {
		cfg.StopCheckInterval = 5
	}
	if cfg.StopCheckInterval > 60 {
		cfg.StopCheckInterval = 60
	}

	if v := os.Getenv("OKX_BASE_URL"); v != "" {
		cfg.OKXBaseURL = strings.TrimRight(v, "/")
	}

	// Trading mode: "paper" (default) or "live" (OKX real/demo account).
	cfg.TradingMode = "paper"
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("TRADING_MODE"))); v != "" {
		cfg.TradingMode = v
	}
	if cfg.TradingMode != "paper" && cfg.TradingMode != "live" {
		return fmt.Errorf("TRADING_MODE 必须是 paper 或 live, 当前为 %q", cfg.TradingMode)
	}
	cfg.OKXAPIKey = strings.TrimSpace(os.Getenv("OKX_API_KEY"))
	cfg.OKXSecretKey = strings.TrimSpace(os.Getenv("OKX_SECRET_KEY"))
	cfg.OKXPassphrase = strings.TrimSpace(os.Getenv("OKX_PASSPHRASE"))
	cfg.OKXDemo = envBool("OKX_DEMO")
	cfg.OKXCrossMargin = !envBool("OKX_ISOLATED")

	if cfg.TradingMode == "live" {
		if cfg.OKXAPIKey == "" || cfg.OKXSecretKey == "" || cfg.OKXPassphrase == "" {
			return fmt.Errorf("TRADING_MODE=live 需要 OKX_API_KEY / OKX_SECRET_KEY / OKX_PASSPHRASE")
		}
	}

	if cfg.AIAPIKey == "" {
		return fmt.Errorf("AI_API_KEY is required (or set the provider key e.g. DEEPSEEK_API_KEY; AI_PROVIDER=%s)", cfg.AIProvider)
	}

	global = cfg
	return nil
}

// Get returns the global configuration
func Get() *Config {
	if global == nil {
		Init()
	}
	return global
}

// envBool reports whether the env var is set to a truthy value ("1"/"true"/"yes"/"y"/"on").
func envBool(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "y", "on":
		return true
	}
	return false
}

// defaultEmailRecipients receives every trade open/close email.
const defaultEmailRecipients = "1599601858@qq.com,gincodebug@gmail.com,caizhongrui2001@163.com"

// splitList splits a comma-separated env value, falling back to the default.
func splitList(v, fallback string) []string {
	if strings.TrimSpace(v) == "" {
		v = fallback
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
