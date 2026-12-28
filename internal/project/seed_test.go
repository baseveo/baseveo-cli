package project_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/project"
)

func TestParseConfigReadsTheSeedUsers(t *testing.T) {
	config, err := project.ParseConfig([]byte(`project_id: notes
seed:
  users:
    - email: alice@example.test
      user_metadata: { name: Alice, tags: [a, b] }
    - email: bruno@example.test
      app_metadata: { plan: pro }
`))

	require.NoError(t, err)
	assert.Equal(t, []project.SeedUser{
		{Email: "alice@example.test", UserMetadata: map[string]any{"name": "Alice", "tags": []any{"a", "b"}}},
		{Email: "bruno@example.test", AppMetadata: map[string]any{"plan": "pro"}},
	}, config.Seed.Users)
}

func TestParseConfigRefusesUnusableSeedUsers(t *testing.T) {
	const alice = "    - email: alice@example.test\n"
	tests := []struct {
		name      string
		users     string
		wantError string
	}{
		{name: "no email", users: alice + "    - user_metadata: { name: Bruno }\n", wantError: "seed.users, entry 2: email is required"},
		{name: "not an email", users: "    - email: alice\n", wantError: `entry 1: "alice" is not an email address`},
		{name: "display name", users: "    - email: Alice <alice@example.test>\n", wantError: "is not an email address"},
		{name: "same email twice", users: alice + "    - email: Alice@example.test\n", wantError: "entry 2: Alice@example.test is already entry 1"},
		{name: "metadata that is not an object", users: alice + "      user_metadata: Alice\n", wantError: "line 5"},
		{name: "metadata that JSON cannot hold", users: alice + "      user_metadata: { score: .nan }\n", wantError: "entry 1: user_metadata cannot be written as JSON"},
		{name: "large user metadata", users: alice + "      user_metadata: { name: " + strings.Repeat("a", 1014) + " }\n", wantError: "entry 1: user_metadata takes 1025 bytes in JSON, over the limit of 1024"},
		{name: "large app metadata", users: alice + "      app_metadata: { plan: " + strings.Repeat("a", 461) + " }\n", wantError: "entry 1: app_metadata takes 513 bytes in JSON, over the limit of 512"},
		{name: "key kept by Auth", users: alice + "      app_metadata: { provider: google }\n", wantError: "entry 1: app_metadata cannot have the key provider"},
		{name: "unknown field", users: alice + "      password: secret\n", wantError: "field password not found"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := project.ParseConfig([]byte("project_id: notes\nseed:\n  users:\n" + test.users))

			require.ErrorIs(t, err, project.ErrInvalidConfig)
			assert.ErrorContains(t, err, test.wantError)
		})
	}
}

func TestASettingsFileWithoutSeedUsersDoesNotMentionThem(t *testing.T) {
	encoded, err := project.EncodeConfig(project.NewConfig("notes"))

	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "seed")
}

func TestAnOlderProjectGetsASeedUsersPassword(t *testing.T) {
	secrets, err := project.NewSecrets(predictable())
	require.NoError(t, err)
	secrets.SeedUsersPassword = ""

	completed, added, err := project.CompleteSecrets(secrets, predictable())

	require.NoError(t, err)
	assert.Equal(t, []string{"SEED_USERS_PASSWORD"}, added)
	// Auth asks for 15 characters by default.
	assert.Len(t, completed.SeedUsersPassword, 48)
}

func TestSeedUserMetadataKeepTheTextOfDates(t *testing.T) {
	tests := []struct {
		name     string
		metadata string
		want     string
	}{
		{name: "date", metadata: "{ birthday: 2000-01-31 }", want: `{"birthday":"2000-01-31"}`},
		{name: "date and time", metadata: "{ seen: 2026-12-28T07:55:00+01:00 }", want: `{"seen":"2026-12-28T07:55:00+01:00"}`},
		{name: "date and time with a space", metadata: "{ seen: 2026-12-28 07:55:00 }", want: `{"seen":"2026-12-28 07:55:00"}`},
		{name: "nested", metadata: "{ pet: { born: 2020-02-29 }, days: [2026-01-01, { off: 2026-05-01 }] }", want: `{"pet":{"born":"2020-02-29"},"days":["2026-01-01",{"off":"2026-05-01"}]}`},
		{name: "key", metadata: "{ days: { 2026-01-01: off } }", want: `{"days":{"2026-01-01":"off"}}`},
		{name: "alias", metadata: "{ first: &day 2026-01-01, last: *day }", want: `{"first":"2026-01-01","last":"2026-01-01"}`},
		{name: "quoted date", metadata: `{ birthday: "2000-01-31" }`, want: `{"birthday":"2000-01-31"}`},
		{name: "other values", metadata: "{ age: 26, score: 1.5, admin: true, team: null }", want: `{"age":26,"score":1.5,"admin":true,"team":null}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			config, err := project.ParseConfig([]byte("project_id: notes\nseed:\n  users:\n    - email: alice@example.test\n" +
				"      user_metadata: " + test.metadata + "\n      app_metadata: " + strings.ReplaceAll(strings.ReplaceAll(test.metadata, "&day", "&other"), "*day", "*other") + "\n"))

			require.NoError(t, err)
			for _, metadata := range []project.Metadata{config.Seed.Users[0].UserMetadata, config.Seed.Users[0].AppMetadata} {
				encoded, err := json.Marshal(metadata)
				require.NoError(t, err)
				assert.JSONEq(t, test.want, string(encoded))
			}
		})
	}
}

func TestSeedUserMetadataRefuseAnAliasOfThemselves(t *testing.T) {
	_, err := project.ParseConfig([]byte("project_id: notes\nseed:\n  users:\n    - email: alice@example.test\n      user_metadata: &loop { again: *loop }\n"))

	require.ErrorIs(t, err, project.ErrInvalidConfig)
}
