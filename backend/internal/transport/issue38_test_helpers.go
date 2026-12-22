package transport

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// testPartyBarrier synchronizes N goroutines at a point (each Wait must be called from one goroutine).
// Safe only when callers are not holding DB locks that prevent other parties from arriving.
type testPartyBarrier struct {
	mu      sync.Mutex
	cond    *sync.Cond
	arrived int
	parties int
	gen     int
}

func newTestPartyBarrier(parties int) *testPartyBarrier {
	b := &testPartyBarrier{parties: parties}
	b.cond = sync.NewCond(&b.mu)
	return b
}

func (b *testPartyBarrier) Wait() {
	b.mu.Lock()
	defer b.mu.Unlock()
	gen := b.gen
	b.arrived++
	if b.arrived >= b.parties {
		b.arrived = 0
		b.gen++
		b.cond.Broadcast()
		return
	}
	for b.gen == gen {
		b.cond.Wait()
	}
}

// winnerPauseGate pauses the winner after trip row lock until Release (always via t.Cleanup).
type winnerPauseGate struct {
	reached     chan struct{}
	release     chan struct{}
	reachedOnce sync.Once
	releaseOnce sync.Once
}

func newWinnerPauseGate(t *testing.T) *winnerPauseGate {
	t.Helper()
	g := &winnerPauseGate{
		reached: make(chan struct{}),
		release: make(chan struct{}),
	}
	t.Cleanup(func() { g.Release() })
	return g
}

func (g *winnerPauseGate) TripRowHook(uuid.UUID) {
	g.Pause()
}

// Pause blocks until Release is called (safe via t.Cleanup on the gate).
func (g *winnerPauseGate) Pause() {
	g.reachedOnce.Do(func() { close(g.reached) })
	<-g.release
}

func (g *winnerPauseGate) Release() {
	g.releaseOnce.Do(func() { close(g.release) })
}

func (g *winnerPauseGate) WaitReached(t *testing.T, timeout time.Duration) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(timeout):
		require.FailNow(t, "timed out waiting for winner to reach pause point")
	}
}

// contenderStarted signals when the contender goroutine has entered its service call.
func startContender(t *testing.T, fn func() error) (started <-chan struct{}, done <-chan error) {
	t.Helper()
	startedCh := make(chan struct{})
	doneCh := make(chan error, 1)
	go func() {
		close(startedCh)
		doneCh <- fn()
	}()
	return startedCh, doneCh
}

func waitContenderStarted(t *testing.T, started <-chan struct{}, timeout time.Duration) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(timeout):
		require.FailNow(t, "timed out waiting for contender to start")
	}
}

func waitWithTimeout(t *testing.T, ch <-chan error, timeout time.Duration) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(timeout):
		require.FailNow(t, "timed out waiting for operation")
		return nil
	}
}

// Package-level hooks are not safe with t.Parallel().
func clearTransportTestHooks(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		TestHookAfterTripAdvisories = nil
		TestHookAfterTripRowForUpdate = nil
		TestHookAfterCancelTripRowForUpdate = nil
		TestHookBeforeConfirmBatchWalletLock = nil
		TestHookAfterConfirmBatchWalletLock = nil
		TestHookBeforeCancelTicketWalletLock = nil
		TestHookBeforeCancelTripRefundApply = nil
		TestHookAfterReleaseAllHoldsTripRowForUpdate = nil
		TestHookAfterCleanupSingleHoldTripRowForUpdate = nil
		TestHookCleanupSingleHoldAfterTripLock = nil
		TestHookBeforeCancelTripWalletPhase = nil
	})
}

func clearWalletTestHooks(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		wallet.TestHookOnWalletRowLock = nil
		wallet.TestHookOnWalletLockBatch = nil
		wallet.TestWalletRowLockDeniedWhenSet = nil
	})
}

// ensureTransportIntegrationSystemWallets provisions ledger-related system wallets for fixtures (not production tests).
func ensureTransportIntegrationSystemWallets(t *testing.T, ctx context.Context, walletSvc *wallet.Service) {
	t.Helper()
	_, err := walletSvc.EnsureSystemWallet(ctx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue)
	require.NoError(t, err)
	_, err = walletSvc.EnsureSystemWallet(ctx, wallet.GikiWallet, wallet.SystemWalletLiability)
	require.NoError(t, err)
}

// issue38FixtureInitialAvailableSeats is available_seats seeded by seedIssue38CancelFixture (total_capacity is 50).
const issue38FixtureInitialAvailableSeats = 48

func insertTestUserWithID(t *testing.T, ctx context.Context, db transport_db.DBTX, userID uuid.UUID, name, email, phone string) {
	t.Helper()
	_, err := db.Exec(ctx, `
		INSERT INTO giki_wallet.users (id, name, email, phone_number, password_hash, user_type)
		VALUES ($1, $2, $3, $4, 'test-hash', 'STUDENT')
	`, userID, name, email, phone)
	require.NoError(t, err)
}

func insertPersonalWalletWithID(t *testing.T, ctx context.Context, db transport_db.DBTX, walletID, userID uuid.UUID) {
	t.Helper()
	_, err := db.Exec(ctx, `
		INSERT INTO giki_wallet.wallets (id, user_id, name, type, status)
		VALUES ($1, $2, 'Personal Wallet', 'PERSONAL', 'ACTIVE')
	`, walletID, userID)
	require.NoError(t, err)
}

func deterministicWalletID(salt byte) uuid.UUID {
	var id uuid.UUID
	id[0] = 0x10
	id[1] = salt
	id[6] = 0x40
	id[7] = 0x00
	id[8] = 0x80
	return id
}

func uuidLess(a, b uuid.UUID) bool {
	return a.String() < b.String()
}

// pickPersonalWalletIDForOrder returns a deterministic personal wallet UUID ordered relative to revenueID.
func pickPersonalWalletIDForOrder(t *testing.T, revenueID uuid.UUID, usersBeforeRevenue bool) uuid.UUID {
	t.Helper()
	for salt := byte(0); salt < 250; salt++ {
		id := deterministicWalletID(salt)
		if id == revenueID {
			continue
		}
		if usersBeforeRevenue && uuidLess(id, revenueID) {
			return id
		}
		if !usersBeforeRevenue && uuidLess(revenueID, id) {
			return id
		}
	}
	for i := 0; i < 10000; i++ {
		id := uuid.New()
		if id == revenueID {
			continue
		}
		if usersBeforeRevenue && uuidLess(id, revenueID) {
			return id
		}
		if !usersBeforeRevenue && uuidLess(revenueID, id) {
			return id
		}
	}
	t.Fatalf("could not construct personal wallet ID (usersBeforeRevenue=%v) for revenue %s", usersBeforeRevenue, revenueID)
	return uuid.Nil
}

func sortedWalletUUIDs(ids ...uuid.UUID) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{})
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id == uuid.Nil {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if uuidLess(out[j], out[i]) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func countRefundsForTicket(ctx context.Context, pool *pgxpool.Pool, ticketID uuid.UUID) (int, error) {
	var n int
	err := pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM giki_wallet.transactions WHERE type = 'REFUND' AND reference_id = $1
	`, ticketID.String()).Scan(&n)
	return n, err
}

func walletBalance(ctx context.Context, pool *pgxpool.Pool, walletID uuid.UUID) (int64, error) {
	var bal int64
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount), 0) FROM giki_wallet.ledger WHERE wallet_id = $1
	`, walletID).Scan(&bal)
	return bal, err
}
