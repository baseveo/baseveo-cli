//go:build integration

package command_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-cli/internal/command"
	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

const mcpMigration = `
CREATE TABLE public.notes (owner uuid NOT NULL, title text NOT NULL);
INSERT INTO public.notes VALUES
	('00000000-0000-4000-8000-00000000000a', 'milk'), ('00000000-0000-4000-8000-00000000000b', 'eggs');
ALTER TABLE public.notes ENABLE ROW LEVEL SECURITY;
GRANT SELECT, UPDATE ON public.notes TO authenticated;
CREATE POLICY own_notes ON public.notes TO authenticated USING (owner = current_setting('request.user_id')::uuid);
`

// TestMCPOnALocalDatabase talks to the command through pipes, as an assistant does, with the
// database user of a project.
func TestMCPOnALocalDatabase(t *testing.T) {
	if os.Getenv("BASEVEO_CLI_TEST_DUMP") != "1" {
		t.Skip("requires Docker Compose and postgres:18")
	}
	root := t.TempDir()
	config := project.NewConfig("mcp-" + strings.ToLower(rand.Text()[:12]))
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	config.Database.Port = listener.Addr().(*net.TCPAddr).Port
	require.NoError(t, listener.Close())
	secrets, err := project.NewSecrets(rand.Reader)
	require.NoError(t, err)
	files, err := project.Scaffold(config, secrets)
	require.NoError(t, err)
	require.NoError(t, project.Write(root, files))
	migrations := filepath.Join(root, filepath.FromSlash(project.MigrationsFolder))
	require.NoError(t, os.WriteFile(filepath.Join(migrations, "20261230090000_notes.sql"), []byte(mcpMigration), 0o600))
	docker := postgresOnly{stack.ExecDocker{Output: os.Stderr}}
	environment := command.Environment{WorkingDirectory: root, Version: "dev", Random: rand.Reader, Docker: docker, Stdout: io.Discard, Stderr: io.Discard}
	t.Cleanup(func() { require.NoError(t, stack.New(root, config, docker).Down(context.Background(), true)) })
	require.NoError(t, command.Run(t.Context(), environment, []string{"db", "reset", "--yes"}))
	require.NoError(t, os.WriteFile(filepath.Join(migrations, "20261230100000_later.sql"), []byte("SELECT 1"), 0o600))

	serverInput, clientOutput := io.Pipe()
	clientInput, serverOutput := io.Pipe()
	environment.Stdin, environment.Stdout = serverInput, serverOutput
	stopped := make(chan error, 1)
	go func() { stopped <- command.Run(t.Context(), environment, []string{"mcp"}) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).
		Connect(t.Context(), &mcp.IOTransport{Reader: clientInput, Writer: clientOutput}, nil)
	require.NoError(t, err)

	const alice = `"user_id":"00000000-0000-4000-8000-00000000000a"`
	tests := []struct {
		name, tool, arguments string
		want                  []string
		isError               bool
	}{
		{name: "status", tool: "status", arguments: `{}`, want: []string{`"running":true`, `"name":"postgres"`}},
		{name: "schema", tool: "schema", arguments: `{"schema":"public"}`, want: []string{"CREATE TABLE public.notes", "CREATE POLICY own_notes"}},
		{name: "another schema", tool: "schema", arguments: `{"schema":"auth"}`, want: []string{"is not an application schema"}, isError: true},
		{name: "migrations", tool: "migrations", arguments: `{}`, want: []string{`"file":"20261230090000_notes.sql","state":"applied"`, `"file":"20261230100000_later.sql","state":"pending"`}},
		{name: "query", tool: "query", arguments: `{"sql":"SELECT title FROM notes ORDER BY title"}`, want: []string{`[["eggs"],["milk"]]`}},
		{name: "query that writes", tool: "query", arguments: `{"sql":"DELETE FROM notes"}`, want: []string{"read-only transaction"}, isError: true},
		{name: "access", tool: "test_access", arguments: `{"setup":"DELETE FROM notes; INSERT INTO notes VALUES ('00000000-0000-4000-8000-00000000000a', 'tea')","cases":[
			{"name":"Alice reads","role":"authenticated",` + alice + `,"sql":"SELECT title FROM notes"},
			{"name":"Bob writes","role":"authenticated","user_id":"00000000-0000-4000-8000-00000000000b","sql":"UPDATE notes SET title = 'x'","verify":"SELECT title FROM notes"},
			{"name":"anon","role":"anon","sql":"SELECT title FROM notes"}]}`,
			want: []string{`"command":"UPDATE 0"`, `[["tea"]]`, "permission denied"}},
		{name: "nothing is kept", tool: "query", arguments: `{"sql":"SELECT title FROM notes ORDER BY title"}`, want: []string{`[["eggs"],["milk"]]`}},
		{name: "access without cases", tool: "test_access", arguments: `{"cases":[]}`, want: []string{"1 to 50 cases"}, isError: true},
		{name: "check", tool: "check", arguments: `{}`, want: []string{`"findings":[]`}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: test.tool, Arguments: json.RawMessage(test.arguments)})

			require.NoError(t, err)
			text := result.Content[0].(*mcp.TextContent).Text
			assert.Equal(t, test.isError, result.IsError, text)
			if result.StructuredContent != nil && !test.isError {
				structured, err := json.Marshal(result.StructuredContent)
				require.NoError(t, err)
				text += string(structured)
			}
			for _, want := range test.want {
				assert.Contains(t, text, want)
			}
			assert.NotContains(t, text, secrets.APIDatabasePassword)
			assert.NotContains(t, text, secrets.ServiceRoleKey)
		})
	}

	require.NoError(t, session.Close())
	require.NoError(t, <-stopped)
}
