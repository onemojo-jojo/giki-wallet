// Production-path system-wallet provisioning tests. Requires TEST_DATABASE_URL.
// Deletes shared Transport Revenue row temporarily; must not run concurrently with wallet/payment
// provisioning tests against the same database (go test -p 1 ./...).
package transport

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func removeTransportRevenueWalletForProvisioningTest(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		DELETE FROM giki_wallet.ledger WHERE wallet_id IN (
			SELECT id FROM giki_wallet.wallets WHERE name = $1 AND type = $2
		)
	`, string(wallet.TransportSystemWallet), string(wallet.SystemWalletRevenue))
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(wallet.TransportSystemWallet), string(wallet.SystemWalletRevenue))
	require.NoError(t, err)
	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = walletSvc.EnsureSystemWallet(cctx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue)
	})
}

func TestConfirmBatchProvisionsTransportRevenueWhenAbsent(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	removeTransportRevenueWalletForProvisioningTest(t, ctx, pool)

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.payerUserID))
	liabilityID, err := walletSvc.EnsureSystemWallet(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)
	personalID, err := walletSvc.GetWalletIDByUserIDInTx(ctx, nil, fix.payerUserID)
	require.NoError(t, err)
	require.NoError(t, commonWithWalletFunding(t, ctx, pool, liabilityID, personalID, 100000))

	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	holdResp, err := svc.HoldSeats(ctx, fix.payerUserID, "STUDENT", HoldSeatsRequest{
		TripID: fix.tripID, Count: 1, PickupStopID: fix.pickupStopID, DropoffStopID: fix.dropoffStopID,
	})
	require.NoError(t, err)

	_, err = svc.ConfirmBatch(ctx, fix.payerUserID, "STUDENT", []ConfirmItem{{
		HoldID: holdResp.Holds[0].HoldID, PassengerName: "Self", PassengerRelation: "SELF",
	}})
	require.NoError(t, err)

	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(wallet.TransportSystemWallet), string(wallet.SystemWalletRevenue)).Scan(&count))
	require.Equal(t, 1, count)
}

func TestCancelTripProvisionsTransportRevenueWhenAbsent(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	ensureTransportIntegrationSystemWallets(t, ctx, walletSvc)
	fundAndConfirmTicket(t, ctx, pool, &fix)
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.refundeeID))

	removeTransportRevenueWalletForProvisioningTest(t, ctx, pool)

	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	require.NoError(t, svc.CancelTrip(ctx, fix.tripID))

	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(wallet.TransportSystemWallet), string(wallet.SystemWalletRevenue)).Scan(&count))
	require.Equal(t, 1, count)
}

func TestCancelTicketWithRoleProvisionsRevenueWhenAbsent(t *testing.T) {
	pool := openIssue38Pool(t)
	runID := strings.ReplaceAll(uuid.New().String(), "-", "")
	ctx := context.Background()
	fix := seedIssue38CancelFixture(t, ctx, pool, runID)
	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cleanupIssue38Fixture(t, cctx, pool, fix)
	})

	walletSvc := wallet.NewService(pool, "test-ledger-secret")
	ensureTransportIntegrationSystemWallets(t, ctx, walletSvc)
	fundAndConfirmTicket(t, ctx, pool, &fix)
	require.NoError(t, walletSvc.EnsurePersonalWallet(ctx, fix.refundeeID))

	removeTransportRevenueWalletForProvisioningTest(t, ctx, pool)

	svc := NewService(pool, walletSvc, nil, mustKarachi(t))
	require.NoError(t, svc.CancelTicketWithRole(ctx, fix.refundeeID, fix.ticketID, "STUDENT"))

	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM giki_wallet.wallets WHERE name = $1 AND type = $2`, string(wallet.TransportSystemWallet), string(wallet.SystemWalletRevenue)).Scan(&count))
	require.Equal(t, 1, count)
}