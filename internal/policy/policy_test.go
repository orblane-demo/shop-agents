package policy

import "testing"

func TestEvaluateReturnBoundaries(t *testing.T) {
	baseOrder := Order{
		OrderID:   "ord-test-1",
		SKU:       "demo-widget-1",
		Quantity:  1,
		OrderDate: "2026-11-30",
		Status:    "completed",
	}

	cases := []struct {
		name        string
		asOf        string
		wantAllowed bool
		wantDays    int
	}{
		{name: "day 29 allowed", asOf: "2026-12-29", wantAllowed: true, wantDays: 29},
		{name: "day 30 is the end of the window", asOf: "2026-12-30", wantAllowed: false, wantDays: 30},
		{name: "day 31 denied", asOf: "2026-12-31", wantAllowed: false, wantDays: 31},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EvaluateReturn(baseOrder, tc.asOf)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Allowed != tc.wantAllowed || got.DaysElapsed != tc.wantDays || got.RefundIssued {
				t.Fatalf("got %+v, want allowed=%v days=%d refundIssued=false", got, tc.wantAllowed, tc.wantDays)
			}
		})
	}
}
