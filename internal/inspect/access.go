package inspect

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/baseveo/baseveo-go/callerrole"
)

// accessTimeout bounds a whole test, whose statements each have statementTimeout.
const accessTimeout = time.Minute

// Case is a statement to try as a caller of the API.
type Case struct {
	Caller callerrole.Caller
	SQL    string
	// Verify, if any, runs next as the owner of the tables, to see what SQL really changed.
	Verify string
}

// Outcome is what a case gave: a result, or the error of Postgres.
type Outcome struct {
	Result *Result `json:"result,omitempty"`
	Error  string  `json:"error,omitempty" jsonschema:"what Postgres refused"`
	Verify *Result `json:"verify,omitempty" jsonschema:"result of verify"`
}

// ErrStatement reports a statement of a case that Access does not run.
var ErrStatement = errors.New("a case runs one SELECT, INSERT, UPDATE, DELETE, MERGE, WITH, VALUES, CALL, DO or EXPLAIN statement")

// A single statement that starts with one of these words cannot end the transaction: COMMIT inside
// DO or CALL fails, because a transaction is open around them. Anything else is refused, comments
// between /* and */ included, which may be nested.
var allowedStatement = regexp.MustCompile(`(?i)^(\s|--[^\r\n]*[\r\n])*(SELECT|INSERT|UPDATE|DELETE|MERGE|WITH|VALUES|CALL|DO|EXPLAIN)\b`)

// Access runs setup as the owner of the tables, then each case on the rows that setup left, and
// rolls everything back. Only what Postgres never rolls back remains, such as the values a sequence
// gave.
func Access(ctx context.Context, pool *pgxpool.Pool, setup string, cases []Case, limits Limits) ([]Outcome, error) {
	for _, one := range cases {
		if err := one.Caller.Check(); err != nil {
			return nil, err
		}
		if !allowedStatement.MatchString(one.SQL) || (one.Verify != "" && !allowedStatement.MatchString(one.Verify)) {
			return nil, ErrStatement
		}
	}
	ctx, cancel := context.WithTimeout(ctx, accessTimeout)
	defer cancel()
	outcomes := make([]Outcome, 0, len(cases))
	err := pgx.BeginFunc(ctx, pool, func(transaction pgx.Tx) error {
		if err := prepare(ctx, transaction, setup); err != nil {
			return err
		}
		for _, one := range cases {
			outcome, err := try(ctx, transaction, one, limits)
			if err != nil {
				return err
			}
			outcomes = append(outcomes, outcome)
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		return nil, explain(err)
	}
	return outcomes, nil
}

// prepare runs setup, which may hold several statements. EXECUTE refuses those that end a
// transaction, which would keep the rows of the test.
func prepare(ctx context.Context, transaction pgx.Tx, setup string) error {
	if _, err := transaction.Exec(ctx, "SELECT set_config('statement_timeout', $1, true), set_config('baseveo_test.setup', $2, true)",
		fmt.Sprintf("%dms", statementTimeout.Milliseconds()), setup); err != nil {
		return fmt.Errorf("prepare the test: %w", err)
	}
	if strings.TrimSpace(setup) == "" {
		return nil
	}
	if _, err := transaction.Exec(ctx, "DO $$ BEGIN EXECUTE current_setting('baseveo_test.setup'); END $$"); err != nil {
		return fmt.Errorf("setup: %w", explain(err))
	}
	return nil
}

// try runs a case in a savepoint, so that the next one finds the rows of setup.
func try(ctx context.Context, transaction pgx.Tx, one Case, limits Limits) (Outcome, error) {
	var outcome Outcome
	savepoint, err := transaction.Begin(ctx)
	if err != nil {
		return outcome, fmt.Errorf("start a case: %w", err)
	}
	// The same settings as callerrole.Run, which opens a transaction of its own.
	caller := one.Caller
	if _, err := savepoint.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{caller.Role}.Sanitize()); err != nil {
		return outcome, fmt.Errorf("switch role: %w", err)
	}
	if _, err := savepoint.Exec(ctx, `SELECT set_config('request.role', $1, true), set_config('request.user_id', $2, true),
		set_config('request.user_metadata', $3, true), set_config('request.app_metadata', $4, true), set_config('request.claims', $5, true)`,
		caller.Role, caller.UserID, caller.UserMetadata, caller.AppMetadata, caller.Claims); err != nil {
		return outcome, fmt.Errorf("set the caller: %w", err)
	}
	result, err := run(ctx, savepoint, one.SQL, limits)
	if err != nil {
		outcome.Error = explain(err).Error()
		// Postgres undid the statement: verify sees the rows of setup.
		if err := savepoint.Rollback(ctx); err != nil {
			return outcome, fmt.Errorf("undo a case: %w", err)
		}
		if savepoint, err = transaction.Begin(ctx); err != nil {
			return outcome, fmt.Errorf("verify a case: %w", err)
		}
	} else {
		outcome.Result = &result
	}
	if one.Verify != "" {
		if _, err := savepoint.Exec(ctx, "RESET ROLE"); err != nil {
			return outcome, fmt.Errorf("verify a case: %w", err)
		}
		verified, err := run(ctx, savepoint, one.Verify, limits)
		if err != nil {
			return outcome, fmt.Errorf("verify: %w", explain(err))
		}
		outcome.Verify = &verified
	}
	if err := savepoint.Rollback(ctx); err != nil {
		return outcome, fmt.Errorf("undo a case: %w", err)
	}
	return outcome, nil
}
