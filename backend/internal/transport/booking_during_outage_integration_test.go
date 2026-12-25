package transport

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/config_management"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/stretchr/testify/require"
)

func TestBookingFromBalanceDuringJazzCashOutagePostgreSQL(t *testing.T) {
	pool := openQuotaTestPool(t)
	ctx := context.Background()
	configSvc := config_management.NewService(pool)
	require.NoError(t, configSvc.Initialize(ctx))
	require.NoError(t, configSvc.UpdateConfig(ctx, config_management.JazzCashDownBannerKey, "true"))
	t.Cleanup(func() {
		require.NoError(t, configSvc.UpdateConfig(ctx, config_management.JazzCashDownBannerKey, "false"))
	})

	fixture := seedConfirmBatchFixture(t, ctx, pool, strings.ReplaceAll(uuid.NewString(), "-", "")[:16], 1)
	t.Cleanup(func() { cleanupConfirmBatchFixture(t, pool, fixture) })
	walletSvc := wallet.NewService(pool, "integration-test-ledger-secret")
	fundStudentWallet(t, ctx, pool, walletSvc, fixture.bookingUserID, 500_000)

	resp, err := NewService(pool, walletSvc, worker.NewWorker(pool, nil), mustKarachi(t)).ConfirmBatch(ctx, fixture.bookingUserID, "STUDENT", []ConfirmItem{
		{HoldID: fixture.holdIDs[0], PassengerName: "Outage Booking", PassengerRelation: "SELF"},
	})
	require.NoError(t, err)
	require.Len(t, resp.Tickets, 1)
	require.Equal(t, 500_000-int64(fixture.basePrice), walletBalance(t, ctx, pool, fixture.bookingUserID))
}
