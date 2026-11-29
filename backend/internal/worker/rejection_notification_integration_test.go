package worker

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/mailer"
	"github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/require"
)

type graphTestTransport struct{}

func (graphTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Host, "login.microsoftonline.com") {
		payload := `{"access_token":"test-token","expires_in":3600}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(payload)),
			Request:    req,
		}, nil
	}
	if strings.Contains(req.URL.Path, "/sendMail") {
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(nil)),
			Request:    req,
		}, nil
	}
	return nil, fmt.Errorf("unexpected request: %s", req.URL.String())
}

func newIntegrationMailer() *mailer.GraphSender {
	sender := mailer.NewGraphSender("client", "tenant", "secret", "noreply@example.com")
	sender.UseHTTPClient(&http.Client{Transport: graphTestTransport{}})
	return sender
}

func TestRejectionNotificationWorkerLedgerTransitions(t *testing.T) {
	pool := openWorkerIntegrationPool(t)
	ctx := context.Background()
	rejectedUserID := uuid.New()
	email := "worker-ledger-" + uuid.NewString() + "@giki.edu.pk"
	name := "Worker Ledger"

	payload, err := json.Marshal(EmployeeWaitPayload{
		Email:          email,
		Name:           name,
		RejectedUserID: rejectedUserID.String(),
	})
	require.NoError(t, err)

	q := worker_db.New(pool)
	jobID, err := q.CreateJob(ctx, worker_db.CreateJobParams{
		JobType: "SEND_EMPLOYEE_REJECTED_EMAIL",
		Payload: payload,
		RunAt:   time.Now().UTC(),
	})
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `
		INSERT INTO giki_wallet.employee_rejection_notifications (
			rejected_user_id, email, name, delivery_status, active_job_id
		) VALUES ($1, $2, $3, 'PENDING', $4)
	`, rejectedUserID, email, name, jobID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.employee_rejection_notifications WHERE rejected_user_id = $1`, rejectedUserID)
		_, _ = pool.Exec(ctx, `DELETE FROM giki_wallet.jobs WHERE id = $1`, jobID)
	})

	w := NewWorker(pool, newIntegrationMailer())
	job, err := q.GetJobByID(ctx, jobID)
	require.NoError(t, err)
	w.processJob(ctx, job)

	var deliveryStatus string
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT delivery_status FROM giki_wallet.employee_rejection_notifications WHERE rejected_user_id = $1
	`, rejectedUserID).Scan(&deliveryStatus))
	require.Equal(t, "SENT", deliveryStatus)

	var jobStatus string
	require.NoError(t, pool.QueryRow(ctx, `SELECT status FROM giki_wallet.jobs WHERE id = $1`, jobID).Scan(&jobStatus))
	require.Equal(t, "COMPLETED", jobStatus)
}

func openWorkerIntegrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	lower := strings.ToLower(databaseURL)
	if !strings.Contains(lower, "localhost") &&
		!strings.Contains(lower, "127.0.0.1") &&
		!strings.Contains(lower, "test") {
		t.Fatalf("TEST_DATABASE_URL must target a local or test database")
	}

	_, file, _, ok := runtime.Caller(0)
	require.True(t, ok)
	backendDir := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	schemaDir := filepath.Join(backendDir, "sql", "schema")
	cmd := exec.Command(
		"go", "run", "github.com/pressly/goose/v3/cmd/goose@v3.24.1",
		"-dir", schemaDir, "postgres", databaseURL, "up",
	)
	cmd.Dir = backendDir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "goose up failed: %s", string(out))

	pool, err := pgxpool.New(context.Background(), databaseURL)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	pingCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, pool.Ping(pingCtx))

	var version int64
	db, err := sql.Open("pgx", databaseURL)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.QueryRow(`SELECT COALESCE(MAX(version_id), 0) FROM goose_db_version`).Scan(&version))
	require.GreaterOrEqual(t, version, int64(28))
	return pool
}
