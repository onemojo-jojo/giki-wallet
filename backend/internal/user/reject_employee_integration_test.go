package user

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/audit"
	"github.com/hash-walker/giki-wallet/internal/auth"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/mailer"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const rejectionJob = "SEND_EMPLOYEE_REJECTED_EMAIL"

type rejectFixture struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	svc   *Service
	id    uuid.UUID
	email string
	phone string
}

func newRejectFixture(t *testing.T, userType string, active, verified bool) *rejectFixture {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	pool, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	run := strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	f := &rejectFixture{t: t, ctx: ctx, pool: pool, svc: NewService(pool, worker.NewWorker(pool, nil)),
		email: "reject-" + run + "@example.test", phone: run}
	require.NoError(t, pool.QueryRow(ctx, `
		INSERT INTO giki_wallet.users (name, email, phone_number, password_hash, user_type, is_active, is_verified)
		VALUES ('Reject Test', $1, $2, 'x', $3, $4, $5) RETURNING id`,
		f.email, f.phone, userType, active, verified).Scan(&f.id))
	f.exec(`INSERT INTO giki_wallet.employee_profiles (user_id) VALUES ($1)`, f.id)
	return f
}

func (f *rejectFixture) exec(sql string, args ...any) {
	f.t.Helper()
	_, err := f.pool.Exec(f.ctx, sql, args...)
	require.NoError(f.t, err)
}

func (f *rejectFixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	require.NoError(f.t, f.pool.QueryRow(f.ctx, sql, args...).Scan(&n))
	return n
}

func (f *rejectFixture) reject() error {
	return f.svc.RejectEmployee(f.ctx, f.id, func(pgx.Tx, string, string) error { return nil })
}

func (f *rejectFixture) users() int {
	return f.count(`SELECT count(*) FROM giki_wallet.users WHERE id = $1`, f.id)
}

func (f *rejectFixture) jobs() int {
	return f.count(`SELECT count(*) FROM giki_wallet.jobs WHERE job_type = $1 AND status = 'PENDING' AND payload->>'email' = $2`, rejectionJob, f.email)
}

func (f *rejectFixture) audits() int {
	return f.count(`SELECT count(*) FROM giki_wallet.system_audit_logs WHERE action = $1 AND target_id = $2`, audit.ActionAdminRejectEmployee, f.id)
}

// viaHandler rejects through the HTTP handler, which also writes the audit record.
func (f *rejectFixture) viaHandler(admin uuid.UUID) *httptest.ResponseRecorder {
	route := chi.NewRouteContext()
	route.URLParams.Add("user_id", f.id.String())
	ctx := auth.WithUser(context.WithValue(f.ctx, chi.RouteCtxKey, route), admin, "SUPER_ADMIN")
	recorder := httptest.NewRecorder()
	NewHandler(f.svc, audit.NewService(f.pool), nil).HandlerRejectEmployee(recorder, httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx))
	return recorder
}

func TestRejectEmployeeDeletesAccountAndAllowsNewRegistration(t *testing.T) {
	f := newRejectFixture(t, "employee", false, false)
	f.exec(`INSERT INTO giki_wallet.access_tokens (token_hash, user_id, type, expires_at) VALUES ($1, $2, 'EMAIL_VERIFICATION', now() + interval '1 day')`, uuid.NewString(), f.id)
	f.exec(`INSERT INTO giki_wallet.refresh_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, now() + interval '1 day')`, uuid.NewString(), f.id)
	// An earlier email that failed for good must not get in the way.
	f.exec(`INSERT INTO giki_wallet.jobs (job_type, payload, status, retry_count) VALUES ($1, jsonb_build_object('email', $2::text), 'FAILED', 4)`, rejectionJob, f.email)

	admin := uuid.New()
	recorder := f.viaHandler(admin)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	require.Zero(t, f.users())
	require.Equal(t, 1, f.jobs())
	for _, table := range []string{"employee_profiles", "access_tokens", "refresh_tokens"} {
		require.Zero(t, f.count(`SELECT count(*) FROM giki_wallet.`+table+` WHERE user_id = $1`, f.id), table)
	}
	require.Equal(t, 1, f.count(`SELECT count(*) FROM giki_wallet.system_audit_logs
		WHERE action = $1 AND target_id = $2 AND actor_id = $3 AND details->>'email' = $4 AND details->>'name' = 'Reject Test'`,
		audit.ActionAdminRejectEmployee, f.id, admin, f.email))

	// Rejecting again reports a missing account and sends nothing.
	require.Equal(t, http.StatusNotFound, f.viaHandler(admin).Code)
	require.Equal(t, 1, f.jobs())

	_, err := f.svc.CreateUser(f.ctx, RegisterRequest{Name: "Second Try", Email: f.email, PhoneNumber: f.phone, Password: "Password-123", UserType: "EMPLOYEE"})
	require.NoError(t, err)
	require.Equal(t, 1, f.count(`SELECT count(*) FROM giki_wallet.users WHERE email = $1 AND phone_number = $2 AND NOT is_active`, f.email, f.phone))
}

func TestRejectEmployeeProtectsOtherAccounts(t *testing.T) {
	for _, tt := range []struct {
		name             string
		userType         string
		active, verified bool
		want             error
	}{
		{"verified", "EMPLOYEE", true, true, ErrAlreadyVerified},
		{"verified but deactivated", "EMPLOYEE", false, true, ErrAlreadyVerified},
		{"approved, not verified yet", "EMPLOYEE", true, false, ErrAlreadyApproved},
		{"not an employee", "STUDENT", false, false, ErrNotAnEmployee},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRejectFixture(t, tt.userType, tt.active, tt.verified)
			require.ErrorIs(t, f.reject(), tt.want)
			require.Equal(t, 1, f.users())
			require.Zero(t, f.jobs())
		})
	}
}

func TestRejectEmployeeKeepsAccountsWithLinkedRecords(t *testing.T) {
	const trip = `WITH a AS (INSERT INTO giki_transport.stops (address) VALUES ('reject ' || gen_random_uuid()) RETURNING id),
		r AS (INSERT INTO giki_transport.routes (name, origin_stop_id, destination_stop_id) SELECT 'reject ' || gen_random_uuid(), id, id FROM a RETURNING id),
		t AS (INSERT INTO giki_transport.trip (route_id, departure_time, booking_open_offset_minutes, booking_close_offset_minutes, direction, bus_type, total_capacity, available_seats)
			SELECT id, now() + interval '3 days', 1440, 30, 'OUTBOUND', 'EMPLOYEE', 40, 40 FROM r RETURNING id) `
	for table, insert := range map[string]string{
		"giki_wallet.gateway_transactions": `INSERT INTO giki_wallet.gateway_transactions (user_id, idempotency_key, bill_ref_id, txn_ref_no, payment_method, amount)
			VALUES ($1, gen_random_uuid(), 'B', 'R' || gen_random_uuid(), 'MWALLET', 100)`,
		"giki_wallet.wallets":                 `INSERT INTO giki_wallet.wallets (user_id) VALUES ($1)`,
		"giki_wallet.feedback":                `INSERT INTO giki_wallet.feedback (user_id, rating) VALUES ($1, 5)`,
		"giki_transport.user_quota_overrides": `INSERT INTO giki_transport.user_quota_overrides (user_id, direction, week_start, expires_at) VALUES ($1, 'OUTBOUND', current_date, now())`,
		"giki_transport.tickets": trip + `INSERT INTO giki_transport.tickets (trip_id, user_id, serial_no, ticket_code, pickup_stop_id, dropoff_stop_id, passenger_name, passenger_relation)
			SELECT t.id, $1, 1, '1234', a.id, a.id, 'P', 'SELF' FROM t, a`,
		"giki_transport.trip_holds": trip + `INSERT INTO giki_transport.trip_holds (trip_id, user_id, pickup_stop_id, dropoff_stop_id, expires_at)
			SELECT t.id, $1, a.id, a.id, now() FROM t, a`,
	} {
		t.Run(table, func(t *testing.T) {
			f := newRejectFixture(t, "EMPLOYEE", false, false)
			f.exec(insert, f.id)
			recorder := f.viaHandler(uuid.New())
			require.Equal(t, http.StatusConflict, recorder.Code)
			require.Contains(t, recorder.Body.String(), "separate review")
			require.Equal(t, 1, f.users())
			require.Equal(t, 1, f.count(`SELECT count(*) FROM `+table+` WHERE user_id = $1`, f.id))
			require.Zero(t, f.jobs())
			require.Zero(t, f.audits())
		})
	}
}

func TestRejectEmployeeRollsBackWhenAnyStepFails(t *testing.T) {
	for _, tt := range []struct{ name, event, table, condition string }{
		{"email job", "INSERT", "giki_wallet.jobs", "NEW.payload->>'email' = '$email'"},
		{"audit record", "INSERT", "giki_wallet.system_audit_logs", "NEW.target_id = '$id'"},
		{"deletion", "DELETE", "giki_wallet.users", "OLD.id = '$id'"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRejectFixture(t, "EMPLOYEE", false, false)
			name := "test_block_" + f.phone
			f.exec(fmt.Sprintf(`CREATE FUNCTION giki_wallet.%s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'simulated'; END $$`, name))
			t.Cleanup(func() {
				_, _ = f.pool.Exec(context.Background(), `DROP FUNCTION giki_wallet.`+name+`() CASCADE`)
			})
			condition := strings.NewReplacer("$email", f.email, "$id", f.id.String()).Replace(tt.condition)
			f.exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON %s FOR EACH ROW WHEN (%s) EXECUTE FUNCTION giki_wallet.%s()`, name, tt.event, tt.table, condition, name))

			require.Equal(t, http.StatusInternalServerError, f.viaHandler(uuid.New()).Code)
			require.Equal(t, 1, f.users())
			require.Zero(t, f.jobs())
			require.Zero(t, f.audits())
		})
	}
}

// Both requests queue behind a lock, so they run in a known order.
func TestApproveAndRejectAtTheSameTime(t *testing.T) {
	for _, rejectFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("reject first %t", rejectFirst), func(t *testing.T) {
			f := newRejectFixture(t, "EMPLOYEE", false, false)
			blocker, err := f.pool.Begin(f.ctx)
			require.NoError(t, err)
			defer func() { _ = blocker.Rollback(context.Background()) }()
			_, err = blocker.Exec(f.ctx, `SELECT 1 FROM giki_wallet.users WHERE id = $1 FOR UPDATE`, f.id)
			require.NoError(t, err)

			rejected, approved := make(chan error, 1), make(chan error, 1)
			reject := func() { rejected <- f.reject() }
			approve := func() { _, err := f.svc.ApproveEmployee(f.ctx, f.id); approved <- err }
			order := []func(){approve, reject}
			if rejectFirst {
				order = []func(){reject, approve}
			}
			for i, run := range order {
				go run()
				require.Eventually(t, func() bool {
					return f.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == i+1
				}, 10*time.Second, 10*time.Millisecond)
			}
			require.NoError(t, blocker.Rollback(f.ctx))

			rejectErr, approveErr := <-rejected, <-approved
			if rejectFirst {
				require.NoError(t, rejectErr)
				var appErr *commonerrors.AppError
				require.ErrorAs(t, approveErr, &appErr)
				require.Equal(t, auth.ErrUserNotFound.Code, appErr.Code)
				require.Zero(t, f.users())
				require.Equal(t, 1, f.jobs())
				return
			}
			require.NoError(t, approveErr)
			require.ErrorIs(t, rejectErr, ErrAlreadyApproved)
			require.Equal(t, 1, f.count(`SELECT count(*) FROM giki_wallet.users WHERE id = $1 AND is_active`, f.id))
			require.Zero(t, f.jobs())
		})
	}
}

type fakeMail struct {
	fail bool
	sent []string
}

func (m *fakeMail) RoundTrip(r *http.Request) (*http.Response, error) {
	if m.fail {
		return nil, errors.New("simulated mail outage")
	}
	status, body := http.StatusOK, `{"access_token":"t","expires_in":3600}`
	if strings.HasSuffix(r.URL.Path, "/sendMail") {
		payload, _ := io.ReadAll(r.Body)
		m.sent = append(m.sent, string(payload))
		status, body = http.StatusAccepted, ""
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestRejectionEmailRetriesInTheWorker(t *testing.T) {
	f := newRejectFixture(t, "EMPLOYEE", false, false)
	require.NoError(t, f.reject())

	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	run := func(mail *fakeMail, status string, retries int) {
		t.Helper()
		http.DefaultTransport = mail
		f.exec(`UPDATE giki_wallet.jobs SET run_at = 'epoch' WHERE payload->>'email' = $1`, f.email)
		ctx, stop := context.WithCancel(f.ctx)
		worker.NewWorker(f.pool, mailer.NewGraphSender("id", "tenant", "secret", "from@example.test")).StartJobTicker(ctx, 1)
		require.Eventually(t, func() bool {
			return f.count(`SELECT count(*) FROM giki_wallet.jobs WHERE payload->>'email' = $1 AND status = $2 AND retry_count = $3`, f.email, status, retries) == 1
		}, 10*time.Second, 20*time.Millisecond)
		stop()
		time.Sleep(300 * time.Millisecond) // let the stopped ticker finish
	}

	run(&fakeMail{fail: true}, "PENDING", 1)
	mail := &fakeMail{}
	run(mail, "COMPLETED", 1)
	require.NotEmpty(t, mail.sent)
	require.Contains(t, mail.sent[0], f.email)
}
