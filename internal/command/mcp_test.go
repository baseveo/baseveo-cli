package command

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/baseveo/baseveo-go/callerrole"

	"github.com/baseveo/baseveo-cli/internal/project"
	"github.com/baseveo/baseveo-cli/internal/stack"
)

// openMCP connects a client to the server of a project that was never started.
func openMCP(t *testing.T) (*mcp.ClientSession, project.Secrets) {
	t.Helper()
	return openMCPOn(t, t.TempDir(), project.NewConfig("shop"), nil)
}

func openMCPOn(t *testing.T, root string, config project.Config, docker stack.Docker) (*mcp.ClientSession, project.Secrets) {
	t.Helper()
	secrets, err := project.NewSecrets(rand.Reader)
	require.NoError(t, err)
	files, err := project.Scaffold(config, secrets)
	require.NoError(t, err)
	require.NoError(t, project.Write(root, files))
	cli := &cli{root: root, environment: Environment{Version: "1.2.3", Random: rand.Reader, Docker: docker, Stderr: io.Discard, WorkingDirectory: root}}
	serverSide, clientSide := mcp.NewInMemoryTransports()
	_, err = cli.mcpServer().Connect(t.Context(), serverSide, nil)
	require.NoError(t, err)
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), clientSide, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, session.Close()) })
	return session, secrets
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, arguments map[string]any) (string, bool) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	require.NoError(t, err)
	content, err := json.Marshal(result)
	require.NoError(t, err)
	return string(content), result.IsError
}

func TestMCPToolsAreAllReadOnly(t *testing.T) {
	session, _ := openMCP(t)

	list, err := session.ListTools(t.Context(), nil)

	require.NoError(t, err)
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
	}
	assert.ElementsMatch(t, []string{"status", "schema", "migrations", "query", "test_access", "check", "docs", "function_logs"}, names)
	assert.Contains(t, session.InitializeResult().Instructions, "baseveo.user_id()")
}

func TestMCPStatusGivesNoSecret(t *testing.T) {
	session, secrets := openMCP(t)

	content, isError := callTool(t, session, "status", nil)

	assert.False(t, isError, content)
	assert.Contains(t, content, secrets.AnonKey)
	assert.Contains(t, content, "http://127.0.0.1:54400")
	for _, line := range strings.Split(string(project.EncodeSecrets(secrets)), "\n") {
		name, value, found := strings.Cut(line, "=")
		if found && !strings.HasPrefix(line, "#") && len(value) > 8 && value != secrets.AnonKey {
			assert.NotContains(t, content, value, name)
		}
	}
}

func TestMCPToolsExplainAStoppedStack(t *testing.T) {
	session, _ := openMCP(t)

	for name, arguments := range map[string]map[string]any{
		"schema":        {"schema": "public"},
		"function_logs": {"function": "hello"},
	} {
		content, isError := callTool(t, session, name, arguments)

		assert.True(t, isError, name)
		assert.Contains(t, content, "run baseveo start", name)
	}
}

// runningFunctions answers as docker does when the service of edge functions runs.
type runningFunctions struct{}

func (runningFunctions) Run(context.Context, ...string) error { return nil }

func (runningFunctions) Capture(context.Context, ...string) ([]byte, error) {
	return []byte(`{"ID":"1","Service":"functions","State":"running","Image":"functions:dev"}`), nil
}

func TestMCPFunctionLogs(t *testing.T) {
	var asked string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		const call = `{"id":"e1","function":"hello","trigger":"http","status":"failed","output":"boom","created_at":"2026-12-30T09:00:00Z","finished_at":"2026-12-30T09:00:01Z"}`
		if strings.HasSuffix(request.URL.Path, "/e1") {
			_, _ = io.WriteString(writer, call)
			return
		}
		asked = request.URL.RawQuery
		_, _ = io.WriteString(writer, `{"executions":[`+call+`]}`)
	}))
	defer server.Close()
	root := t.TempDir()
	config := project.NewConfig("shop")
	config.API.Port = server.Listener.Addr().(*net.TCPAddr).Port
	session, secrets := openMCPOn(t, root, config, runningFunctions{})
	composePath := stack.New(root, config, nil).ComposePath()
	require.NoError(t, os.MkdirAll(filepath.Dir(composePath), 0o700))
	require.NoError(t, os.WriteFile(composePath, nil, 0o600))

	content, isError := callTool(t, session, "function_logs", map[string]any{"function": "hello", "failed": true})

	assert.False(t, isError, content)
	assert.Contains(t, content, "boom")
	assert.NotContains(t, content, secrets.ServiceRoleKey)
	assert.Equal(t, "function=hello&limit=20&status=failed", asked)
}

func TestMCPDocsNeedsNoStack(t *testing.T) {
	session, _ := openMCP(t)

	found, isError := callTool(t, session, "docs", map[string]any{"query": "upload a file from the browser"})
	assert.False(t, isError, found)
	assert.Contains(t, found, "guides/files/upload-from-the-browser")
	assert.Contains(t, found, `"more"`)

	missing, isError := callTool(t, session, "docs", map[string]any{"page": "guides/unknown"})
	assert.True(t, isError)
	assert.Contains(t, missing, "search with query")
}

func TestMCPArgumentsAreNeverFlags(t *testing.T) {
	session, _ := openMCP(t)

	content, isError := callTool(t, session, "function_logs", map[string]any{"function": "--remote"})

	assert.True(t, isError)
	assert.Contains(t, content, "--remote")
	assert.NotContains(t, content, serverURLVariable)
}

func TestMCPCaller(t *testing.T) {
	tests := map[string]struct {
		input accessCase
		want  callerrole.Caller
		err   error
	}{
		"anon": {input: accessCase{Role: "anon"}, want: callerrole.Caller{Role: "anon"}},
		"user": {
			input: accessCase{Role: "authenticated", UserID: "a", AppMetadata: map[string]any{"plan": "pro"}, Claims: map[string]any{"aal": "aal2"}},
			want:  callerrole.Caller{Role: "authenticated", UserID: "a", AppMetadata: `{"plan":"pro"}`, Claims: `{"aal":"aal2"}`},
		},
		"anon with a user":    {input: accessCase{Role: "anon", UserID: "a"}, err: errAnonUser},
		"user without an ID":  {input: accessCase{Role: "authenticated"}, err: callerrole.ErrUnknownRole},
		"owner of the tables": {input: accessCase{Role: "baseveo_api"}, err: callerrole.ErrUnknownRole},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			caller, err := test.input.caller()

			require.ErrorIs(t, err, test.err)
			if test.err == nil {
				assert.Equal(t, test.want, caller)
			}
		})
	}
}

func TestMCPOnlyWritesTheProtocolToStandardOutput(t *testing.T) {
	var output bytes.Buffer
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}` + "\n"

	err := Run(t.Context(), Environment{
		Version: "1.2.3", Stdin: strings.NewReader(input), Stdout: &output, Stderr: io.Discard, WorkingDirectory: t.TempDir(),
	}, []string{"mcp"})

	require.NoError(t, err)
	for line := range strings.Lines(output.String()) {
		assert.True(t, json.Valid([]byte(line)), line)
	}
}
