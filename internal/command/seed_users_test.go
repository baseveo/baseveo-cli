package command

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/migration"
	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

const seedPassword = "a-test-only-value"

// createWith runs the step of db reset against a stand-in for the gateway, which refuses the
// second user when refuse is true.
func createWith(t *testing.T, refuse bool, emails ...string) ([]migration.SeedUser, string, int, error) {
	t.Helper()
	requests := 0
	gateway := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests++
		if refuse && requests == 2 {
			writer.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(writer, `{"error":"weak_password"}`)
			return
		}
		var sent struct {
			Email string `json:"email"`
		}
		assert.NoError(t, json.NewDecoder(request.Body).Decode(&sent))
		writer.WriteHeader(http.StatusCreated)
		// Auth keeps addresses in lower case.
		_, _ = io.WriteString(writer, `{"id":"id-`+strconv.Itoa(requests)+`","email":"`+strings.ToLower(sent.Email)+`"}`)
	}))
	t.Cleanup(gateway.Close)
	config := project.NewConfig("notes")
	config.API.Port = gateway.Listener.Addr().(*net.TCPAddr).Port
	for _, email := range emails {
		config.Seed.Users = append(config.Seed.Users, project.SeedUser{Email: email})
	}
	var output bytes.Buffer
	cli := &cli{environment: Environment{Stdout: &output}}

	users, err := cli.createSeedUsers(t.Context(), config, project.Secrets{SeedUsersPassword: seedPassword})

	return users, output.String(), requests, err
}

func TestSeedUsersAreCreatedInTheirOrder(t *testing.T) {
	users, output, _, err := createWith(t, false, "bruno@example.test", "alice@example.test")

	require.NoError(t, err)
	assert.Equal(t, []migration.SeedUser{{Email: "bruno@example.test", ID: "id-1"}, {Email: "alice@example.test", ID: "id-2"}}, users)
	assert.Equal(t, "seed: created 2 users\n", output)
}

func TestSeedUsersHaveTheAddressThatAuthKeeps(t *testing.T) {
	users, _, _, err := createWith(t, false, "Alice@Example.test")

	require.NoError(t, err)
	assert.Equal(t, []migration.SeedUser{{Email: "alice@example.test", ID: "id-1"}}, users)
}

func TestARefusedSeedUserStopsTheOthers(t *testing.T) {
	_, output, requests, err := createWith(t, true, "alice@example.test", "Bruno@example.test", "chloe@example.test")

	require.ErrorContains(t, err, "Bruno@example.test: weak_password")
	assert.Equal(t, 2, requests)
	assert.NotContains(t, err.Error()+output, seedPassword)
}

func TestAProjectWithoutSeedUsersCallsNothing(t *testing.T) {
	users, output, requests, err := createWith(t, false)

	require.NoError(t, err)
	assert.Empty(t, users)
	assert.Empty(t, output)
	assert.Zero(t, requests)
}

func TestTheSeedPasswordIsShownOnlyWithSeedUsers(t *testing.T) {
	for _, profile := range []stack.Profile{stack.ProfileAuth, stack.ProfileFull} {
		var output bytes.Buffer
		cli := &cli{environment: Environment{Stdout: &output}}
		config := project.NewConfig("notes")
		secrets := project.Secrets{SeedUsersPassword: seedPassword}

		cli.printConnection(config, secrets, profile)
		assert.NotContains(t, output.String(), seedPassword)

		config.Seed.Users = []project.SeedUser{{Email: "alice@example.test"}}
		cli.printConnection(config, secrets, profile)
		assert.Equal(t, 1, strings.Count(output.String(), seedPassword))
		assert.Contains(t, output.String(), "Seed users password:")
	}
}
