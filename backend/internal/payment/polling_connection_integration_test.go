package payment

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/payment/gateway"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// blockingGateway holds every inquiry open until release is closed.
type blockingGateway struct {
	scriptedGateway
	entered chan struct{}
	release chan struct{}
}

func (g *blockingGateway) Inquiry(ctx context.Context, req gateway.InquiryRequest) (*gateway.InquiryResponse, error) {
	g.entered <- struct{}{}
	select {
	case <-g.release:
		return g.scriptedGateway.Inquiry(ctx, req)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Several pollers share a one-connection pool, so a poller that keeps a connection while it
// waits on the gateway blocks the others and every other query.
func TestPollersHoldNoConnectionDuringInquiry(t *testing.T) {
	const pollers = 4
	for _, tc := range []struct {
		status gateway.Status
		code   string
	}{{gateway.StatusSuccess, "000"}, {gateway.StatusFailed, "004"}} {
		t.Run(string(tc.status), func(t *testing.T) {
			setup := openPaymentTestPool(t)
			config := setup.Config()
			config.MaxConns = 1
			single, err := pgxpool.NewWithConfig(context.Background(), config)
			require.NoError(t, err)

			gw := &blockingGateway{
				scriptedGateway: scriptedGateway{status: tc.status, code: tc.code},
				entered:         make(chan struct{}, pollers),
				release:         make(chan struct{}),
			}
			svc := newPaymentTestService(t, single)
			svc.gatewayClient = gw
			svc.rateLimiter = NewRateLimiter(pollers)

			users := map[string]uuid.UUID{}
			var wg sync.WaitGroup
			for range pollers {
				userID, ref := seedPayment(t, setup, "PENDING", 0)
				users[ref] = userID
				wg.Add(1)
				go func() {
					defer wg.Done()
					svc.startPollingForTransaction(ref)
				}()
			}
			done := make(chan struct{})
			go func() { wg.Wait(); close(done) }()

			deadline := time.After(10 * time.Second)
			for i := range pollers {
				select {
				case <-gw.entered:
				case <-deadline:
					t.Fatalf("only %d of %d pollers reached the gateway", i, pollers)
				}
			}
			require.Zero(t, single.Stat().AcquiredConns())
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			for ref := range users {
				held, _ := lockState(t, svc, ref)
				require.True(t, held)
				require.NotContains(t, svc.StalePendingRefNos(ctx), ref)
			}

			close(gw.release)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("pollers did not stop after a final result")
			}
			for ref, userID := range users {
				held, _ := lockState(t, svc, ref)
				require.False(t, held)
				if tc.status == gateway.StatusSuccess {
					requireCreditedOnce(t, setup, svc, userID, ref)
					continue
				}
				require.Equal(t, "FAILED", gatewayTxnStatus(t, ctx, setup, ref))
				deposits, err := countJazzCashDepositHeaders(ctx, setup, ref)
				require.NoError(t, err)
				require.Zero(t, deposits)
			}
			single.Close()
		})
	}
}
