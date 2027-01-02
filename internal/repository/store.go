// Package repository is the MySQL data access layer. Every query is parameterized.
package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/golang-migrate/migrate/v4"
	migratemysql "github.com/golang-migrate/migrate/v4/database/mysql"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jmoiron/sqlx"
)

// Store runs queries on the pool, or on one transaction inside InTx.
type Store struct {
	db *sqlx.DB
	q  sqlx.ExtContext
}

func Open(ctx context.Context, dsn string) (*Store, error) {
	db, err := sqlx.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("parse the database address: %w", err)
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(5 * time.Minute)

	// MySQL needs a while on a first docker compose start.
	for attempt := 1; ; attempt++ {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = db.PingContext(pingCtx)
		cancel()
		if err == nil {
			return &Store{db: db, q: db}, nil
		}
		if attempt == 20 || ctx.Err() != nil {
			db.Close()
			return nil, fmt.Errorf("connect to MySQL: %w", err)
		}
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}

func (s *Store) Close() error                   { return s.db.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// InTx commits when fn returns nil and rolls back otherwise. Nested calls join
// the outer transaction.
func (s *Store) InTx(ctx context.Context, fn func(tx *Store) error) error {
	if _, nested := s.q.(*sqlx.Tx); nested {
		return fn(s)
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	if err := fn(&Store{db: s.db, q: tx}); err != nil {
		return err
	}
	return tx.Commit()
}

// Migrate applies every pending migration on a dedicated connection, because
// migration files hold several statements and the pool must not allow that.
func Migrate(dsn string, files fs.FS) error {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return err
	}
	cfg.MultiStatements = true
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return err
	}
	defer db.Close()
	driver, err := migratemysql.WithInstance(db, &migratemysql.Config{})
	if err != nil {
		return err
	}
	src, err := iofs.New(files, ".")
	if err != nil {
		return err
	}
	m, err := migrate.NewWithInstance("iofs", src, "mysql", driver)
	if err != nil {
		return err
	}
	defer m.Close()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return err
	}
	return nil
}

// Now is the single source of persisted timestamps.
func Now() int64 { return time.Now().UnixMilli() }

// IsDuplicate reports a unique key violation.
func IsDuplicate(err error) bool {
	var e *mysql.MySQLError
	return errors.As(err, &e) && e.Number == 1062
}

// IsReferenced reports a delete blocked by a foreign key.
func IsReferenced(err error) bool {
	var e *mysql.MySQLError
	return errors.As(err, &e) && e.Number == 1451
}

func (s *Store) get(ctx context.Context, dst any, query string, args ...any) error {
	return sqlx.GetContext(ctx, s.q, dst, query, args...)
}

func (s *Store) list(ctx context.Context, dst any, query string, args ...any) error {
	return sqlx.SelectContext(ctx, s.q, dst, query, args...)
}

// exec returns the number of rows changed.
func (s *Store) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := s.q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) insert(ctx context.Context, query string, arg any) (int64, error) {
	res, err := sqlx.NamedExecContext(ctx, s.q, query, arg)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// in expands a slice argument for an IN (?) clause.
func in(query string, args ...any) (string, []any, error) { return sqlx.In(query, args...) }
