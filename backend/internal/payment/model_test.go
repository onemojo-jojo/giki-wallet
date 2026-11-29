package payment

import (
	"testing"

	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/stretchr/testify/require"
)

func TestGatewayStatusToPaymentStatus(t *testing.T) {
	tests := []struct {
		name string
		in   gateway.Status
		want PaymentStatus
	}{
		{name: "success", in: gateway.StatusSuccess, want: PaymentStatusSuccess},
		{name: "failed", in: gateway.StatusFailed, want: PaymentStatusFailed},
		{name: "pending", in: gateway.StatusPending, want: PaymentStatusPending},
		{name: "unknown", in: gateway.StatusUnknown, want: PaymentStatusUnknown},
		{name: "empty", in: gateway.Status(""), want: PaymentStatusUnknown},
		{name: "arbitrary", in: gateway.Status("WEIRD"), want: PaymentStatusUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, GatewayStatusToPaymentStatus(tt.in))
		})
	}
}
