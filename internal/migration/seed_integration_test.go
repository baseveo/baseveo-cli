//go:build integration

package migration_test

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/migration"
	"github.com/baseveo/baseveo-cli/internal/project"
)

// seedPool opens the test database with a fresh public.seed_tests table.
func seedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("BASEVEO_CLI_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("BASEVEO_CLI_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(t.Context(), "DROP TABLE IF EXISTS public.seed_tests; CREATE TABLE public.seed_tests (title text NOT NULL)")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), "DROP TABLE public.seed_tests")
		assert.NoError(t, err)
	})
	return pool
}

func TestSeedRunsEveryStatementOfTheFile(t *testing.T) {
	pool := seedPool(t)

	err := migration.Seed(t.Context(), pool, "INSERT INTO public.seed_tests VALUES ('milk');\nINSERT INTO public.seed_tests VALUES ('bread');\n", nil)

	require.NoError(t, err)
	var rows int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM public.seed_tests").Scan(&rows))
	assert.Equal(t, 2, rows)
}

func TestSeedKeepsNothingWhenAStatementFails(t *testing.T) {
	pool := seedPool(t)

	err := migration.Seed(t.Context(), pool, "INSERT INTO public.seed_tests VALUES ('milk');\nINSERT INTO public.seed_tests VALUES (NULL);\n", nil)

	require.Error(t, err)
	var rows int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM public.seed_tests").Scan(&rows))
	assert.Zero(t, rows)
}

func TestTheSeedTemplateLoadsAsIs(t *testing.T) {
	pool := seedPool(t)

	assert.NoError(t, migration.Seed(t.Context(), pool, project.SeedTemplate, nil))
}

func TestSeedFindsTheIDsOfTheUsers(t *testing.T) {
	pool := seedPool(t)
	users := []migration.SeedUser{
		{Email: "alice@example.test", ID: "00000000-0000-0000-0000-00000000000a"},
		{Email: "bruno@example.test", ID: "00000000-0000-0000-0000-00000000000b"},
	}

	err := migration.Seed(t.Context(), pool, "INSERT INTO public.seed_tests SELECT id FROM seed_users WHERE email = 'bruno@example.test';", users)

	require.NoError(t, err)
	var title string
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT title FROM public.seed_tests").Scan(&title))
	assert.Equal(t, users[1].ID, title)
}

func TestSeedWithoutUsersFindsAnEmptyTableThatDoesNotStay(t *testing.T) {
	pool := seedPool(t)
	const sql = "INSERT INTO public.seed_tests SELECT email FROM seed_users;"

	// Twice: the table of the first run would make the second one fail.
	for range 2 {
		require.NoError(t, migration.Seed(t.Context(), pool, sql, nil))
	}

	var rows int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM public.seed_tests").Scan(&rows))
	assert.Zero(t, rows)
	var table *string
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT to_regclass('seed_users')::text").Scan(&table))
	assert.Nil(t, table)
}

func TestSeedReportsTheLineOfTheFile(t *testing.T) {
	pool := seedPool(t)

	err := migration.Seed(t.Context(), pool, "-- users\nSELECT id FROM seed_users;\nINVALID;\n", []migration.SeedUser{{Email: "alice@example.test", ID: "00000000-0000-0000-0000-00000000000a"}})

	assert.ErrorContains(t, err, "line 3")
}

// ownSeedUsers gives the project a table by the name of the temporary one.
func ownSeedUsers(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	_, err := pool.Exec(t.Context(), "CREATE TABLE public.seed_users (email text NOT NULL)")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := pool.Exec(context.Background(), "DROP TABLE public.seed_users")
		assert.NoError(t, err)
	})
}

func TestSeedWithoutUsersFillsTheTableOfTheProject(t *testing.T) {
	pool := seedPool(t)
	ownSeedUsers(t, pool)

	err := migration.Seed(t.Context(), pool, "INSERT INTO seed_users VALUES ('alice@example.test');", nil)

	require.NoError(t, err)
	var rows int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM public.seed_users").Scan(&rows))
	assert.Equal(t, 1, rows)
}

func TestSeedWithUsersRefusesTheTableOfTheProject(t *testing.T) {
	pool := seedPool(t)
	require.NoError(t, migration.CheckSeedUsers(t.Context(), pool))
	ownSeedUsers(t, pool)

	checkErr := migration.CheckSeedUsers(t.Context(), pool)
	err := migration.Seed(t.Context(), pool, "INSERT INTO public.seed_tests VALUES ('milk');", []migration.SeedUser{{Email: "alice@example.test", ID: "00000000-0000-0000-0000-00000000000a"}})

	require.ErrorIs(t, checkErr, migration.ErrSeedUsersTaken)
	require.ErrorIs(t, err, migration.ErrSeedUsersTaken)
	var rows int
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT count(*) FROM public.seed_tests").Scan(&rows))
	assert.Zero(t, rows)
}
