package monitoring

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	stateReadInterval = time.Minute
	stateReadTimeout  = 15 * time.Second
)

// RunStateReader calls read every minute until ctx ends. Each call gets a connection of
// its own, so a slow query cannot take connections from requests. If a call fails, the
// metrics it sets keep their old values, so read must also record when it last worked.
func RunStateReader(ctx context.Context, databaseURL, name string, read func(context.Context, pgx.Tx) error) {
	prefix := strings.ToUpper(name) + " METRICS"
	// Not pgx.ParseConfig: it would send pool settings in the URL to the server.
	poolConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		log.Printf("%s: disabled, the database URL is invalid", prefix)
		return
	}
	config := poolConfig.ConnConfig
	config.RuntimeParams["application_name"] = "giki-" + name + "-metrics"
	ticker := time.NewTicker(stateReadInterval)
	defer ticker.Stop()
	for {
		if err := ReadState(ctx, config, read); err != nil {
			log.Printf("%s: refresh failed: %v", prefix, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ReadState calls read once, in a read-only transaction with short time limits.
func ReadState(ctx context.Context, config *pgx.ConnConfig, read func(context.Context, pgx.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, stateReadTimeout)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// Limits a query on the server too, in case this process stops waiting for it.
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '5s'; SET LOCAL lock_timeout = '1s'`); err != nil {
		return err
	}
	return read(ctx, tx)
}
