// Package inspect runs one SQL statement on the local database without leaving a change behind,
// for the tools of baseveo mcp.
package inspect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/baseveo/baseveo-go/callerrole"
)

const (
	statementTimeout = 10 * time.Second
	// requestTimeout also covers what statement_timeout does not, such as a COPY waiting for rows.
	requestTimeout = 15 * time.Second
)

// Limits bound the rows kept from a result.
type Limits struct {
	Rows int
	// Bytes counts the text of the values.
	Bytes int
}

// Result is what a statement returned. Values are text, as Postgres displays them, or nil.
type Result struct {
	// Command is the tag of Postgres, such as SELECT 2 or UPDATE 0. It counts every row, also
	// those left out of a truncated result.
	Command   string      `json:"command"`
	Columns   []string    `json:"columns"`
	Rows      [][]*string `json:"rows"`
	Truncated bool        `json:"truncated" jsonschema:"true when rows were left out: add a LIMIT or select fewer columns"`
}

// errRollback ends the transaction of a statement that succeeded.
var errRollback = errors.New("roll back")

// ReadOnly runs one statement in a read-only transaction: Postgres refuses the writes, whatever
// the statement is, so its text needs no filter.
func ReadOnly(ctx context.Context, pool *pgxpool.Pool, statement string, limits Limits) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var result Result
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(transaction pgx.Tx) error {
		// This query also comes first so that the transaction can no longer be made read-write:
		// Postgres only allows that before the first query.
		if _, err := transaction.Exec(ctx, "SELECT set_config('statement_timeout', $1, true)",
			fmt.Sprintf("%dms", statementTimeout.Milliseconds())); err != nil {
			return fmt.Errorf("set the statement timeout: %w", err)
		}
		return run(ctx, transaction, statement, limits, &result)
	})
	return finish(result, err)
}

// AsCaller runs one statement as the API would for caller, under row level security, then rolls
// it back. Only what Postgres never rolls back remains, such as the values a sequence gave.
func AsCaller(ctx context.Context, pool *pgxpool.Pool, caller callerrole.Caller, statement string, limits Limits) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var result Result
	err := callerrole.Run(ctx, pool, caller, statementTimeout, func(transaction pgx.Tx) error {
		return run(ctx, transaction, statement, limits, &result)
	})
	return finish(result, err)
}

// run always returns an error, so that the transaction is rolled back.
func run(ctx context.Context, transaction pgx.Tx, statement string, limits Limits, result *Result) error {
	// Prepared, as pgx does by default: Postgres then refuses several statements in one text, which
	// could otherwise end the transaction and go on outside it.
	rows, err := transaction.Query(ctx, statement, pgx.QueryExecModeDescribeExec, pgx.QueryResultFormats{pgx.TextFormatCode})
	if err != nil {
		return err
	}
	defer rows.Close()
	*result = Result{Columns: []string{}, Rows: [][]*string{}}
	for _, field := range rows.FieldDescriptions() {
		result.Columns = append(result.Columns, field.Name)
	}
	size := 0
	for rows.Next() {
		row := make([]*string, 0, len(result.Columns))
		for _, raw := range rows.RawValues() {
			size += len(raw)
			if raw == nil {
				row = append(row, nil)
				continue
			}
			value := string(raw)
			row = append(row, &value)
		}
		if len(result.Rows) == limits.Rows || size > limits.Bytes {
			result.Truncated = true
			break
		}
		result.Rows = append(result.Rows, row)
	}
	rows.Close()
	// The rows left out may take longer than the timeout to arrive: those kept are still right.
	if err := rows.Err(); err != nil && !result.Truncated {
		return err
	}
	result.Command = rows.CommandTag().String()
	return errRollback
}

func finish(result Result, err error) (Result, error) {
	if errors.Is(err, errRollback) {
		return result, nil
	}
	return Result{}, explain(err)
}

// explain adds the detail and the hint of a Postgres error, which its message leaves out.
func explain(err error) error {
	var postgresError *pgconn.PgError
	if !errors.As(err, &postgresError) {
		return err
	}
	var text strings.Builder
	text.WriteString(postgresError.Error())
	if postgresError.Detail != "" {
		text.WriteString("\nDetail: " + postgresError.Detail)
	}
	if postgresError.Hint != "" {
		text.WriteString("\nHint: " + postgresError.Hint)
	}
	return errors.New(text.String())
}
