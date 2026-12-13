package types

// LimitFillEvent describes a resting limit order that just filled. The
// broker has already created the position and armed SL/TP protection by the
// time the event is returned — callers only notify.
type LimitFillEvent struct {
	Symbol      string  // Trading pair (e.g., "BTCUSDT")
	Side        string  // "long" or "short"
	FillPrice   float64 // Actual fill price (equals the limit price in paper mode)
	Quantity    float64 // Position size (base asset)
	Leverage    int
	StopLoss    float64
	TakeProfit  float64
	Fee         float64 // Maker fee charged on the fill
	OrderID     string  // Exchange order id
}

// LimitOrderTrader is the optional capability for brokers that support
// resting limit (maker) orders. Implementations arm SL/TP together with the
// order so protection activates the moment the entry fills.
type LimitOrderTrader interface {
	// OpenLongLimit places a resting buy limit order (must be below market).
	OpenLongLimit(symbol string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error)

	// OpenShortLimit places a resting sell limit order (must be above market).
	OpenShortLimit(symbol string, quantity, limitPrice, stopLoss, takeProfit float64, leverage int) (map[string]interface{}, error)

	// GetPendingLimitOrders returns unfilled limit orders with keys:
	// symbol / side / limitPrice / quantity / leverage / stopLoss /
	// takeProfit / createdAt (unix ms) / orderId
	GetPendingLimitOrders() ([]map[string]interface{}, error)

	// CancelLimitOrder cancels the resting limit order on symbol+side
	// (side "" cancels whichever exists).
	CancelLimitOrder(symbol, side string) error

	// CheckLimitFills polls for limit orders that filled since the last
	// check and returns their fill events.
	CheckLimitFills() ([]LimitFillEvent, error)
}
