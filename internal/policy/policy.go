package policy

import (
	"fmt"
	"time"
)

const (
	// ReturnWindowDays is the inclusive maximum age in calendar days for a return.
	ReturnWindowDays = 30
	RuleID           = "brightwave-30-day-inclusive"
)

// Order holds the read-only order metadata returned by orders-mcp / checkout-api.
type Order struct {
	OrderID   string `json:"orderId"`
	SKU       string `json:"sku"`
	Quantity  int    `json:"quantity"`
	OrderDate string `json:"orderDate"` // YYYY-MM-DD (UTC)
	Status    string `json:"status"`
}

// Decision is the deterministic policy result computed solely by code.
// RefundIssued is always false because neither agent has refund authority.
type Decision struct {
	Allowed      bool   `json:"allowed"`
	DaysElapsed  int    `json:"daysElapsed"`
	Rule         string `json:"rule"`
	Reason       string `json:"reason"`
	RefundIssued bool   `json:"refundIssued"`
}

// IsValidOrderID restricts order identifiers to the syntax emitted by checkout-api.
func IsValidOrderID(id string) bool {
	if len(id) < 5 || len(id) > 64 {
		return false
	}
	if id[:4] != "ord-" {
		return false
	}
	for i := 4; i < len(id); i++ {
		c := id[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		isDigit := c >= '0' && c <= '9'
		if !isLetter && !isDigit && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// EvaluateReturn deterministically checks whether an order may be returned on asOfDate.
// Day 30 is included (days <= 30). Code never issues a refund.
func EvaluateReturn(order Order, asOfDate string) (Decision, error) {
	if !IsValidOrderID(order.OrderID) {
		return Decision{}, fmt.Errorf("invalid order id")
	}
	ordered, err := time.Parse("2006-01-02", order.OrderDate)
	if err != nil {
		return Decision{}, fmt.Errorf("invalid orderDate: %w", err)
	}
	asOf, err := time.Parse("2006-01-02", asOfDate)
	if err != nil {
		return Decision{}, fmt.Errorf("invalid asOfDate: %w", err)
	}
	elapsed := asOf.Sub(ordered)
	days := int(elapsed.Hours() / 24)
	if days < 0 {
		return Decision{
			Allowed:      false,
			DaysElapsed:  days,
			Rule:         RuleID,
			Reason:       "return date precedes the order date",
			RefundIssued: false,
		}, nil
	}
	if elapsed < ReturnWindowDays*24*time.Hour {
		return Decision{
			Allowed:      true,
			DaysElapsed:  days,
			Rule:         RuleID,
			Reason:       fmt.Sprintf("eligible: %d days since purchase is within the 30-day return window (day 30 included)", days),
			RefundIssued: false,
		}, nil
	}
	return Decision{
		Allowed:      false,
		DaysElapsed:  days,
		Rule:         RuleID,
		Reason:       fmt.Sprintf("ineligible: %d days since purchase exceeds the 30-day return window (day 30 included)", days),
		RefundIssued: false,
	}, nil
}
