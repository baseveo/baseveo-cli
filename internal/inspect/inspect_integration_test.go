//go:build integration

package inspect_test

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-go/callerrole"

	"github.com/baseveo/baseveo-cli/internal/inspect"
)

const (
	alice = "00000000-0000-4000-8000-00000000000a"
	bob   = "00000000-0000-4000-8000-00000000000b"
)

var limits = inspect.Limits{Rows: 10, Bytes: 1000}

// connect opens the disposable database with a table where Alice and Bob each own one row.
func connect(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("BASEVEO_CLI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BASEVEO_CLI_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(t.Context(), `
		-- The tests of other packages may create the same roles at the same time.
		DO $$ BEGIN CREATE ROLE anon; EXCEPTION WHEN duplicate_object OR unique_violation THEN END $$;
		DO $$ BEGIN CREATE ROLE authenticated; EXCEPTION WHEN duplicate_object OR unique_violation THEN END $$;
		DROP SCHEMA IF EXISTS inspect_tests CASCADE;
		CREATE SCHEMA inspect_tests;
		GRANT USAGE ON SCHEMA inspect_tests TO anon, authenticated;
		CREATE TABLE inspect_tests.notes (owner uuid NOT NULL, title text);
		INSERT INTO inspect_tests.notes VALUES ('`+alice+`', 'milk'), ('`+bob+`', NULL);
		ALTER TABLE inspect_tests.notes ENABLE ROW LEVEL SECURITY;
		GRANT SELECT, INSERT, UPDATE, DELETE ON inspect_tests.notes TO authenticated;
		CREATE POLICY own ON inspect_tests.notes TO authenticated
			USING (owner = current_setting('request.user_id')::uuid);`)
	require.NoError(t, err)
	return pool
}

func titles(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var all string
	require.NoError(t, pool.QueryRow(t.Context(),
		"SELECT string_agg(coalesce(title, 'null'), ',' ORDER BY owner) FROM inspect_tests.notes").Scan(&all))
	return all
}

func pointer(value string) *string { return &value }

func TestReadOnlyReturnsValuesAsText(t *testing.T) {
	pool := connect(t)

	result, err := inspect.ReadOnly(t.Context(), pool, "SELECT title, 12345678901234567890::numeric AS n FROM inspect_tests.notes ORDER BY owner", limits)

	require.NoError(t, err)
	assert.Equal(t, inspect.Result{
		Command: "SELECT 2", Columns: []string{"title", "n"},
		Rows: [][]*string{{pointer("milk"), pointer("12345678901234567890")}, {nil, pointer("12345678901234567890")}},
	}, result)
}

func TestReadOnlyChangesNothing(t *testing.T) {
	tests := map[string]string{
		"write":                    "DELETE FROM inspect_tests.notes",
		"write in a CTE":           "WITH gone AS (DELETE FROM inspect_tests.notes RETURNING *) SELECT * FROM gone",
		"explain analyze":          "EXPLAIN ANALYZE DELETE FROM inspect_tests.notes",
		"several statements":       "COMMIT; DELETE FROM inspect_tests.notes",
		"read-write in a block":    "DO $$ BEGIN SET TRANSACTION READ WRITE; DELETE FROM inspect_tests.notes; END $$",
		"setting in a block":       "DO $$ BEGIN PERFORM set_config('transaction_read_only', 'off', true); DELETE FROM inspect_tests.notes; END $$",
		"commit in a block":        "DO $$ BEGIN COMMIT; DELETE FROM inspect_tests.notes; END $$",
		"rows expected from input": "COPY inspect_tests.notes FROM STDIN",
	}
	for name, statement := range tests {
		t.Run(name, func(t *testing.T) {
			pool := connect(t)

			_, err := inspect.ReadOnly(t.Context(), pool, statement, limits)

			require.Error(t, err)
			assert.Equal(t, "milk,null", titles(t, pool))
		})
	}
}

func TestResultsAreTruncated(t *testing.T) {
	pool := connect(t)

	byRows, err := inspect.ReadOnly(t.Context(), pool, "SELECT generate_series(1, 11)", limits)
	require.NoError(t, err)
	byBytes, err := inspect.ReadOnly(t.Context(), pool, "SELECT repeat('x', 600) FROM generate_series(1, 2)", limits)
	require.NoError(t, err)
	whole, err := inspect.ReadOnly(t.Context(), pool, "SELECT generate_series(1, 10)", limits)
	require.NoError(t, err)

	assert.True(t, byRows.Truncated)
	assert.Len(t, byRows.Rows, 10)
	assert.Equal(t, "SELECT 11", byRows.Command)
	assert.True(t, byBytes.Truncated)
	assert.Len(t, byBytes.Rows, 1)
	assert.False(t, whole.Truncated)
}

func TestAsCallerAppliesThePoliciesAndRollsBack(t *testing.T) {
	tests := map[string]struct{ statement, command string }{
		"reads their row":            {"SELECT title FROM inspect_tests.notes", "SELECT 1"},
		"changes their row":          {"UPDATE inspect_tests.notes SET title = 'eggs'", "UPDATE 1"},
		"cannot reach another's row": {"DELETE FROM inspect_tests.notes WHERE owner = '" + bob + "'", "DELETE 0"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			pool := connect(t)

			result, err := inspect.AsCaller(t.Context(), pool, callerrole.Caller{Role: "authenticated", UserID: alice}, test.statement, limits)

			require.NoError(t, err)
			assert.Equal(t, test.command, result.Command)
			assert.Equal(t, "milk,null", titles(t, pool))
		})
	}
}

func TestAsCallerReportsWhatPostgresRefuses(t *testing.T) {
	pool := connect(t)

	_, denied := inspect.AsCaller(t.Context(), pool, callerrole.Caller{Role: "anon"}, "SELECT * FROM inspect_tests.notes", limits)
	_, violated := inspect.AsCaller(t.Context(), pool, callerrole.Caller{Role: "authenticated", UserID: alice},
		"INSERT INTO inspect_tests.notes VALUES ('"+bob+"', 'forged')", limits)
	_, unknown := inspect.AsCaller(t.Context(), pool, callerrole.Caller{Role: "baseveo_api"}, "SELECT 1", limits)

	require.ErrorContains(t, denied, "permission denied for table notes")
	require.ErrorContains(t, violated, "row-level security policy")
	require.ErrorIs(t, unknown, callerrole.ErrUnknownRole)
	assert.Equal(t, "milk,null", titles(t, pool))
}
