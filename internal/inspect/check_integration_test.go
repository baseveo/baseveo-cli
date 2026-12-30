//go:build integration

package inspect_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/inspect"
)

func TestCheckFindsTheUsualMistakes(t *testing.T) {
	const sound = `
		CREATE TABLE inspect_tests.sound (id int PRIMARY KEY, owner uuid);
		ALTER TABLE inspect_tests.sound ENABLE ROW LEVEL SECURITY;
		GRANT SELECT, UPDATE ON inspect_tests.sound TO authenticated;
		CREATE POLICY own ON inspect_tests.sound TO authenticated USING (owner IS NOT NULL);`
	tests := map[string]struct {
		change string
		want   []string
	}{
		"sound":           {sound, nil},
		"server only":     {"CREATE TABLE inspect_tests.internal (id int)", nil},
		"no RLS":          {"CREATE TABLE inspect_tests.open (id int); GRANT SELECT ON inspect_tests.open TO anon", []string{"rls_disabled inspect_tests.open"}},
		"column grant":    {"CREATE TABLE inspect_tests.open (id int); GRANT SELECT (id) ON inspect_tests.open TO anon", []string{"rls_disabled inspect_tests.open"}},
		"view":            {"CREATE VIEW inspect_tests.v AS SELECT 1; GRANT SELECT ON inspect_tests.v TO anon", []string{"view_bypasses_rls inspect_tests.v"}},
		"invoker view":    {"CREATE VIEW inspect_tests.v WITH (security_invoker = on) AS SELECT 1; GRANT SELECT ON inspect_tests.v TO anon", nil},
		"materialized":    {"CREATE MATERIALIZED VIEW inspect_tests.m AS SELECT 1; GRANT SELECT ON inspect_tests.m TO anon", []string{"no_rls_possible inspect_tests.m"}},
		"user metadata":   {sound + "CREATE POLICY admin ON inspect_tests.sound FOR SELECT TO authenticated USING (current_setting('request.user_metadata') = 'x')", []string{"policy_trusts_user_metadata admin on inspect_tests.sound"}},
		"any write":       {sound + "CREATE POLICY anyone ON inspect_tests.sound FOR UPDATE TO authenticated USING (true)", []string{"policy_allows_every_write anyone on inspect_tests.sound"}},
		"any read":        {sound + "CREATE POLICY anyone ON inspect_tests.sound FOR SELECT TO authenticated USING (true)", nil},
		"missing grant":   {sound + "CREATE POLICY removal ON inspect_tests.sound FOR DELETE TO authenticated USING (owner IS NULL)", []string{"policy_without_grant removal on inspect_tests.sound"}},
		"missing policy":  {"CREATE TABLE inspect_tests.shut (id int); ALTER TABLE inspect_tests.shut ENABLE ROW LEVEL SECURITY; GRANT SELECT ON inspect_tests.shut TO authenticated", []string{"grant_without_policy inspect_tests.shut"}},
		"definer":         {"CREATE FUNCTION inspect_tests.f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'", []string{"definer_function inspect_tests.f()"}},
		"careful definer": {"CREATE FUNCTION inspect_tests.f() RETURNS uuid LANGUAGE plpgsql SECURITY DEFINER SET search_path = '' AS 'BEGIN RETURN baseveo.user_id(); END'", nil},
		"blind definer":   {"CREATE FUNCTION inspect_tests.f() RETURNS int LANGUAGE sql SECURITY DEFINER SET search_path = '' AS 'SELECT 1'", []string{"definer_function inspect_tests.f()"}},
		"closed definer":  {"CREATE FUNCTION inspect_tests.f() RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT 1'; REVOKE EXECUTE ON FUNCTION inspect_tests.f FROM PUBLIC", nil},
		"foreign key":     {sound + "CREATE TABLE inspect_tests.child (sound int CONSTRAINT parent REFERENCES inspect_tests.sound)", []string{"foreign_key_without_index parent on inspect_tests.child"}},
		"indexed key":     {sound + "CREATE TABLE inspect_tests.child (note text, sound int REFERENCES inspect_tests.sound); CREATE INDEX ON inspect_tests.child (sound, note)", nil},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			pool := connect(t)
			_, err := pool.Exec(t.Context(), "DROP TABLE inspect_tests.notes; "+test.change)
			require.NoError(t, err)

			findings, err := inspect.Check(t.Context(), pool, "inspect_tests")

			require.NoError(t, err)
			var got []string
			for _, finding := range findings {
				got = append(got, finding.Rule+" "+finding.Object)
				assert.NotEmpty(t, finding.Problem)
				assert.NotEmpty(t, finding.Fix)
			}
			assert.Equal(t, test.want, got)
		})
	}
}
