//go:build integration

package inspect_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-go/callerrole"

	"github.com/baseveo/baseveo-cli/internal/inspect"
)

var (
	asAlice = callerrole.Caller{Role: "authenticated", UserID: alice}
	asBob   = callerrole.Caller{Role: "authenticated", UserID: bob}
)

func TestAccessTriesEachCaseOnTheRowsOfSetup(t *testing.T) {
	pool := connect(t)
	const (
		setup  = "DELETE FROM inspect_tests.notes; INSERT INTO inspect_tests.notes VALUES ('" + alice + "', 'tea')"
		change = "UPDATE inspect_tests.notes SET title = 'x'"
		verify = "SELECT title FROM inspect_tests.notes"
	)

	outcomes, err := inspect.Access(t.Context(), pool, setup, []inspect.Case{
		{Caller: asAlice, SQL: change, Verify: verify},
		{Caller: asBob, SQL: change, Verify: verify},
		{Caller: asAlice, SQL: "INSERT INTO inspect_tests.notes VALUES ('" + bob + "', 'forged')", Verify: verify},
		{Caller: callerrole.Caller{Role: "anon"}, SQL: verify},
	}, limits)

	require.NoError(t, err)
	require.Len(t, outcomes, 4)
	assert.Equal(t, "UPDATE 1", outcomes[0].Result.Command)
	assert.Equal(t, [][]*string{{pointer("x")}}, outcomes[0].Verify.Rows)
	assert.Equal(t, "UPDATE 0", outcomes[1].Result.Command)
	assert.Equal(t, [][]*string{{pointer("tea")}}, outcomes[1].Verify.Rows)
	assert.Contains(t, outcomes[2].Error, "row-level security policy")
	assert.Equal(t, [][]*string{{pointer("tea")}}, outcomes[2].Verify.Rows)
	assert.Contains(t, outcomes[3].Error, "permission denied for table notes")
	assert.Equal(t, "milk,null", titles(t, pool))
}

func TestAccessKeepsNothing(t *testing.T) {
	const insert = "INSERT INTO inspect_tests.notes VALUES ('" + alice + "', 'kept')"
	tests := map[string]struct {
		setup, statement, verify string
		refused                  error
	}{
		"commit in setup":              {setup: insert + "; COMMIT", statement: "SELECT 1"},
		"commit in a block of setup":   {setup: insert + "; DO $x$ BEGIN COMMIT; END $x$", statement: "SELECT 1"},
		"commit in a case":             {setup: insert, statement: "COMMIT", refused: inspect.ErrStatement},
		"commit after a semicolon":     {setup: insert, statement: "; COMMIT", refused: inspect.ErrStatement},
		"commit after nested comments": {setup: insert, statement: "/* /* */ SELECT */ COMMIT", refused: inspect.ErrStatement},
		"commit after a line comment":  {setup: insert, statement: "-- SELECT\rCOMMIT", refused: inspect.ErrStatement},
		"commit in verify":             {setup: insert, statement: "SELECT 1", verify: "END", refused: inspect.ErrStatement},
		"commit in a block of a case":  {setup: insert, statement: "DO $x$ BEGIN COMMIT; END $x$"},
		"commit after a statement":     {setup: insert, statement: "SELECT 1; COMMIT"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			pool := connect(t)

			outcomes, err := inspect.Access(t.Context(), pool, test.setup,
				[]inspect.Case{{Caller: asAlice, SQL: test.statement, Verify: test.verify}}, limits)

			if test.refused != nil {
				require.ErrorIs(t, err, test.refused)
			} else if err == nil {
				assert.NotEmpty(t, outcomes[0].Error)
			}
			assert.Equal(t, "milk,null", titles(t, pool))
		})
	}
}

func TestAccessAcceptsCommentsBeforeAStatement(t *testing.T) {
	pool := connect(t)

	outcomes, err := inspect.Access(t.Context(), pool, "", []inspect.Case{{Caller: asAlice, SQL: "-- Alice\n  select 1"}}, limits)

	require.NoError(t, err)
	assert.Equal(t, "SELECT 1", outcomes[0].Result.Command)
}

func TestAccessRefusesOtherRoles(t *testing.T) {
	pool := connect(t)

	_, err := inspect.Access(t.Context(), pool, "", []inspect.Case{{Caller: callerrole.Caller{Role: "baseveo_api"}, SQL: "SELECT 1"}}, limits)

	assert.ErrorIs(t, err, callerrole.ErrUnknownRole)
}
