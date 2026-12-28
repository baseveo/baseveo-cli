package auth_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/auth"
)

const password = "a-test-only-value"

// server answers each request with the next answer, and records what it received.
func server(t *testing.T, answers ...func(http.ResponseWriter)) (auth.Client, *[]string) {
	t.Helper()
	var received []string
	fake := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		assert.NoError(t, err)
		assert.Equal(t, "service-key", request.Header.Get("apikey"))
		received = append(received, request.Method+" "+request.URL.Path+" "+string(body))
		if !assert.LessOrEqual(t, len(received), len(answers)) {
			return
		}
		answers[len(received)-1](writer)
	}))
	t.Cleanup(fake.Close)
	return auth.NewClient(fake.URL, "service-key"), &received
}

func answer(status int, body string) func(http.ResponseWriter) {
	return func(writer http.ResponseWriter) {
		writer.WriteHeader(status)
		_, _ = io.WriteString(writer, body)
	}
}

func TestCreateUserSendsTheMetadataOnceTheUserExists(t *testing.T) {
	client, received := server(t, answer(http.StatusCreated, `{"id":"42","email":"alice@example.test"}`), answer(http.StatusOK, `{"id":"42"}`))

	created, err := client.CreateUser(t.Context(), auth.User{
		Email: "Alice@Example.test", Password: password,
		UserMetadata: map[string]any{"name": "Alice"}, AppMetadata: map[string]any{"plan": "pro"},
	})

	require.NoError(t, err)
	assert.Equal(t, auth.CreatedUser{ID: "42", Email: "alice@example.test"}, created)
	assert.Equal(t, []string{
		`POST /auth/v1/admin/users {"email":"Alice@Example.test","password":"` + password + `"}`,
		`PUT /auth/v1/admin/users/42 {"app_metadata":{"plan":"pro"},"user_metadata":{"name":"Alice"}}`,
	}, *received)
}

func TestCreateUserWithoutMetadataTakesOneRequest(t *testing.T) {
	client, received := server(t, answer(http.StatusCreated, `{"id":"42","email":"alice@example.test"}`))

	_, err := client.CreateUser(t.Context(), auth.User{Email: "alice@example.test", Password: password})

	require.NoError(t, err)
	assert.Len(t, *received, 1)
}

func TestCreateUserReportsARefusalWithoutThePassword(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "code and reason", status: 422, body: `{"error":"weak_password","reason":"password_too_short","message":"use 15 characters"}`, want: "weak_password (password_too_short)"},
		{name: "code only", status: 409, body: `{"error":"email_taken"}`, want: "email_taken"},
		{name: "not JSON", status: 502, body: "<html>", want: "auth answered with status 502"},
		{name: "redirect", status: 302, body: "", want: "auth answered with status 302"},
		{name: "no ID", status: 201, body: `{"email":"alice@example.test"}`, want: "the answer of auth has no user ID or email"},
		{name: "no email", status: 201, body: `{"id":"42"}`, want: "the answer of auth has no user ID or email"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client, _ := server(t, answer(test.status, test.body))

			_, err := client.CreateUser(t.Context(), auth.User{Email: "alice@example.test", Password: password})

			require.EqualError(t, err, test.want)
		})
	}
}
