package migration

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SeedUser is a test user that the seed file can refer to.
type SeedUser struct {
	Email string
	ID    string
}

// Seed runs the SQL of a seed file in one transaction: on an error, none of it stays. The file
// finds users in the temporary table seed_users, empty when there are none.
func Seed(ctx context.Context, pool *pgxpool.Pool, sql string, users []SeedUser) error {
	transaction, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	if err := createSeedUsers(ctx, transaction, users); err != nil {
		return errors.Join(fmt.Errorf("create the table seed_users: %w", err), transaction.Rollback(ctx))
	}
	// Without arguments, pgx sends the file as one simple query, so it may hold many statements.
	if _, err := transaction.Exec(ctx, sql); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Position > 0 {
			// PostgreSQL reports a one-based character offset, not a byte offset.
			chars := []rune(sql)
			line := 1 + strings.Count(string(chars[:min(len(chars), int(pgErr.Position)-1)]), "\n")
			err = fmt.Errorf("line %d: %w", line, err)
		}
		return errors.Join(err, transaction.Rollback(ctx))
	}
	if err := transaction.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func createSeedUsers(ctx context.Context, transaction pgx.Tx, users []SeedUser) error {
	if _, err := transaction.Exec(ctx, "CREATE TEMPORARY TABLE seed_users (email text PRIMARY KEY, id uuid NOT NULL) ON COMMIT DROP"); err != nil {
		return err
	}
	for _, user := range users {
		if _, err := transaction.Exec(ctx, "INSERT INTO pg_temp.seed_users (email, id) VALUES ($1, $2)", user.Email, user.ID); err != nil {
			return err
		}
	}
	return nil
}
