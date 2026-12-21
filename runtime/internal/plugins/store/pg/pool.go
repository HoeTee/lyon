package pg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const defaultPoolMaxConns = 8

func configuredPoolMaxConns() int {
	if raw := strings.TrimSpace(os.Getenv("PG_POOL_MAX_CONNS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return defaultPoolMaxConns
}

// Pool is a bounded, thread-safe PostgreSQL connection pool built directly on github.com/jackc/pgx/v5.
type Pool struct {
	cfg      *pgx.ConnConfig
	maxConns int
	sem      chan struct{}
	idle     chan *pgx.Conn
	closed   atomic.Bool
}

// NewPool parses dsn and returns a bounded pgx/v5 connection pool.
func NewPool(dsn string, maxConns int) (*Pool, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse pg dsn: %w", err)
	}
	if maxConns <= 0 {
		maxConns = configuredPoolMaxConns()
	}
	return &Pool{
		cfg:      cfg,
		maxConns: maxConns,
		sem:      make(chan struct{}, maxConns),
		idle:     make(chan *pgx.Conn, maxConns),
	}, nil
}

// Close closes all idle connections and prevents new acquisitions.
func (p *Pool) Close() {
	if p == nil || !p.closed.CompareAndSwap(false, true) {
		return
	}
	for {
		select {
		case c := <-p.idle:
			if c != nil {
				_ = c.Close(context.Background())
			}
		default:
			return
		}
	}
}

func (p *Pool) acquire(ctx context.Context) (*pgx.Conn, error) {
	if p == nil || p.closed.Load() {
		return nil, errors.New("pg pool closed")
	}
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.closed.Load() {
		<-p.sem
		return nil, errors.New("pg pool closed")
	}
	for {
		select {
		case c := <-p.idle:
			if c != nil && !c.IsClosed() {
				return c, nil
			}
		default:
			c, err := pgx.ConnectConfig(ctx, p.cfg.Copy())
			if err != nil {
				<-p.sem
				return nil, err
			}
			return c, nil
		}
	}
}

func (p *Pool) release(c *pgx.Conn, healthy bool) {
	defer func() { <-p.sem }()
	if c == nil {
		return
	}
	if !healthy || p.closed.Load() || c.IsClosed() {
		_ = c.Close(context.Background())
		return
	}
	select {
	case p.idle <- c:
	default:
		_ = c.Close(context.Background())
	}
}

// Ping verifies database connectivity.
func (p *Pool) Ping(ctx context.Context) error {
	c, err := p.acquire(ctx)
	if err != nil {
		return err
	}
	err = c.Ping(ctx)
	p.release(c, err == nil)
	return err
}

// Exec executes a single statement on a pooled connection.
func (p *Pool) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c, err := p.acquire(ctx)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := c.Exec(ctx, sql, args...)
	p.release(c, err == nil)
	return tag, err
}

type pooledRow struct {
	pool *Pool
	conn *pgx.Conn
	row  pgx.Row
	err  error
}

func (r *pooledRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	err := r.row.Scan(dest...)
	healthy := err == nil || errors.Is(err, pgx.ErrNoRows)
	r.pool.release(r.conn, healthy)
	return err
}

// QueryRow executes a single-row query on a pooled connection and releases the connection after Scan.
func (p *Pool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c, err := p.acquire(ctx)
	if err != nil {
		return &pooledRow{err: err}
	}
	return &pooledRow{pool: p, conn: c, row: c.QueryRow(ctx, sql, args...)}
}

// WithTx runs fn inside a transaction on a pooled connection and commits if fn returns nil.
func (p *Pool) WithTx(ctx context.Context, fn func(pgx.Tx) error) error {
	c, err := p.acquire(ctx)
	if err != nil {
		return err
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		p.release(c, false)
		return err
	}
	if err := fn(tx); err != nil {
		rbErr := tx.Rollback(ctx)
		p.release(c, rbErr == nil)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		p.release(c, false)
		return mapPGErr(err)
	}
	p.release(c, true)
	return nil
}
