//go:build integration

package command_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/project"
)

// replace writes a file of the project, whose path starts at its root.
func (local *localStack) replace(path, content string) {
	local.t.Helper()
	require.NoError(local.t, os.WriteFile(filepath.Join(local.root, filepath.FromSlash(path)), []byte(content), 0o600))
}

func TestSeedUsersOwnRowsAndSignIn(t *testing.T) {
	t.Parallel()
	local := newLocalStack(t)
	key := local.secrets.ServiceRoleKey
	reset := func() (string, error) {
		return local.run("db", "reset", "--yes", "--profile", "api", "--source", local.source)
	}
	settings, err := project.EncodeConfig(local.config)
	require.NoError(t, err)
	withUsers := func(users string) { local.replace(project.ConfigFile, string(settings)+"seed:\n  users:\n"+users) }
	local.replace(project.MigrationsFolder+"/20261228000000_members.sql",
		"CREATE TABLE members (email text PRIMARY KEY, user_id uuid NOT NULL);\nGRANT ALL ON members TO service_role;\n")
	local.replace(project.SeedFile, "INSERT INTO members SELECT email, id FROM seed_users;\n")

	// Auth keeps the first address in lower case, and seed.sql gets it so.
	withUsers("    - email: Alice@Example.test\n      user_metadata: { name: Alice }\n    - email: bruno@example.test\n      app_metadata: { plan: pro }\n")
	output, err := reset()
	require.NoError(t, err)
	assert.Contains(t, output, "seed: created 2 users")
	for email, want := range map[string]string{"alice@example.test": `"name":"Alice"`, "bruno@example.test": `"plan":"pro"`} {
		credentials := fmt.Sprintf(`{"email":%q,"password":%q}`, email, local.secrets.SeedUsersPassword)
		status, body := local.call(http.MethodPost, "/auth/v1/token?grant_type=password", local.secrets.AnonKey, credentials)
		require.Equal(t, http.StatusOK, status, body)
		assert.Contains(t, body, want)
		status, rows := local.call(http.MethodGet, "/rest/v1/members?select=user_id&email=eq."+email, key, "")
		require.Equal(t, http.StatusOK, status, rows)
		var member []struct {
			UserID string `json:"user_id"`
		}
		require.NoError(t, json.Unmarshal([]byte(rows), &member))
		require.Len(t, member, 1)
		assert.Contains(t, body, member[0].UserID)
	}

	// db push creates no user: the one added to the settings stays out until the next reset.
	withUsers("    - email: chloe@example.test\n")
	_, err = local.run("db", "push", "--yes")
	require.NoError(t, err)
	status, body := local.call(http.MethodGet, "/auth/v1/admin/users", key, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, `"total":2`)

	// A user that Auth refuses: the seed file is not loaded.
	local.replace(project.SeedFile, "INSERT INTO members VALUES ('nobody@example.test', gen_random_uuid());\nINSERT INTO members SELECT email, id FROM seed_users;\n")
	secrets := local.secrets
	secrets.SeedUsersPassword = "short"
	local.replace(project.SecretsFile, string(project.EncodeSecrets(secrets)))
	_, err = reset()
	require.ErrorContains(t, err, "chloe@example.test: weak_password (password_too_short)")
	status, body = local.call(http.MethodGet, "/rest/v1/members", key, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `[]`, body)

	// A table of the project by the reserved name: no user is created.
	const taken = "/20261228000001_taken.sql"
	local.replace(project.MigrationsFolder+taken, "CREATE TABLE seed_users (email text);\nGRANT ALL ON seed_users TO service_role;\n")
	local.replace(project.SecretsFile, string(project.EncodeSecrets(local.secrets)))
	output, err = reset()
	require.ErrorContains(t, err, "already has a table named seed_users")
	assert.NotContains(t, output, "seed: created")
	require.NoError(t, os.Remove(filepath.Join(local.root, filepath.FromSlash(project.MigrationsFolder+taken))))

	// Without seed users, the table is there and empty.
	local.replace(project.ConfigFile, string(settings))
	output, err = reset()
	require.NoError(t, err)
	assert.NotContains(t, output, "created")
	status, body = local.call(http.MethodGet, "/rest/v1/members?select=email", key, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `[{"email":"nobody@example.test"}]`, body)
}
