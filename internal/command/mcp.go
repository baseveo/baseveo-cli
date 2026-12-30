package command

import (
	"bytes"
	"context"
	_ "embed" // for the instructions
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/baseveo/baseveo-go/callerrole"
	"github.com/baseveo/baseveo-go/migrate"

	"github.com/baseveo/baseveo-cli/internal/docs"
	"github.com/baseveo/baseveo-cli/internal/inspect"
	"github.com/baseveo/baseveo-cli/internal/migration"
	"github.com/baseveo/baseveo-cli/internal/project"
)

// What a tool returns at most: it ends up in the context of an assistant.
const (
	mcpDefaultRows = 100
	mcpMaxRows     = 1000
	mcpMaxBytes    = 100_000
	mcpDefaultLogs = 20
	mcpMaxCases    = 50
	mcpCaseRows    = 20
	mcpDocsMatches = 10
	mcpDocsBytes   = 8_000
)

//go:embed mcp_instructions.md
var mcpInstructions string

func (cli *cli) mcpCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Serve the local stack to a coding assistant, over the Model Context Protocol",
		Long: "Serve the local stack to a coding assistant, over the Model Context Protocol on standard input and output.\n" +
			"The assistant starts this command itself. Its tools read the local stack only and change nothing.",
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			err := cli.mcpServer().Run(command.Context(), &mcp.IOTransport{
				Reader: io.NopCloser(cli.environment.Stdin),
				Writer: unclosed{cli.environment.Stdout},
			})
			if command.Context().Err() != nil {
				// Stopped by a signal, the usual end of a server.
				return nil
			}
			return err
		},
	}
}

// unclosed leaves standard output open when the session ends.
type unclosed struct{ io.Writer }

func (unclosed) Close() error { return nil }

// mcpTools are the tools of baseveo mcp.
type mcpTools struct {
	// cli prints nothing: standard output only carries the protocol.
	cli *cli
	// mutex runs one tool at a time: they may complete baseveo/.env.
	mutex sync.Mutex
}

func (cli *cli) mcpServer() *mcp.Server {
	quiet := *cli
	quiet.environment.Stdin = strings.NewReader("")
	quiet.environment.Stdout = io.Discard
	tools := &mcpTools{cli: &quiet}

	server := mcp.NewServer(&mcp.Implementation{Name: "baseveo", Version: cli.environment.Version},
		&mcp.ServerOptions{Instructions: mcpInstructions, Capabilities: &mcp.ServerCapabilities{}})
	addTool(server, tools, "status", "State of the local stack: services, URLs, and the anon key an application connects with.", tools.status)
	addTool(server, tools, "schema", "SQL definition of the application's schemas: tables, constraints, indexes, functions, grants and row level security policies.", tools.schema)
	addTool(server, tools, "migrations", "The project's migrations and whether the local database applied them: applied, pending, changed (edited after it was applied), missing (applied, without a file) or unverified (applied before digests were recorded).", tools.migrations)
	addTool(server, tools, "query", "Run one SQL statement in a read-only transaction, as the owner of the tables: it bypasses row level security. Use test_access to see what a user of the API sees.", tools.query)
	addTool(server, tools, "test_access", "Test row level security: insert sample rows as the owner of the tables (setup), then try statements, writes included, as different callers of the API (cases). Each case starts from the rows of setup, and everything is rolled back. Works on an empty database; no need for psql. Sequences keep the values they gave.", tools.testAccess)
	addTool(server, tools, "check", "Audit the exposed schema: tables, views and functions that bypass row level security, policies that trust what users write, missing grants and policies, foreign keys without an index. Run it after every schema change.", tools.check)
	addTool(server, tools, "docs", "Search the Baseveo documentation, at the version of this CLI: SDK, authentication, policies, storage, realtime, edge functions, framework guides. Use it before writing code for Baseveo: its API differs from Supabase's.", tools.docs)
	addTool(server, tools, "function_logs", "Last calls of the deployed edge functions that wrote something or failed, and those in the background, with their output.", tools.functionLogs)
	return server
}

// addTool registers a tool that runs alone and changes nothing.
func addTool[In, Out any](server *mcp.Server, tools *mcpTools, name, description string, run func(context.Context, In) (Out, error)) {
	closed := false
	mcp.AddTool(server, &mcp.Tool{
		Name: name, Description: description,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closed},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		tools.mutex.Lock()
		defer tools.mutex.Unlock()
		output, err := run(ctx, input)
		return nil, output, err
	})
}

type (
	noInput struct{}

	textOutput struct {
		Text      string `json:"text"`
		Truncated bool   `json:"truncated" jsonschema:"true when the end of the text was left out"`
	}

	statusOutput struct {
		ProjectID     string          `json:"project_id"`
		Running       bool            `json:"running" jsonschema:"false when the stack is stopped: baseveo start starts it"`
		Profile       string          `json:"profile,omitempty"`
		Services      []serviceOutput `json:"services"`
		APIURL        string          `json:"api_url"`
		StudioURL     string          `json:"studio_url,omitempty"`
		ExposedSchema string          `json:"exposed_schema"`
		AnonKey       string          `json:"anon_key"`
	}

	serviceOutput struct {
		Name   string `json:"name"`
		State  string `json:"state"`
		Health string `json:"health"`
	}

	schemaInput struct {
		Schema string `json:"schema,omitempty" jsonschema:"one schema, such as public; every schema of the application by default"`
	}

	migrationsOutput struct {
		Migrations []migrationOutput `json:"migrations"`
	}

	migrationOutput struct {
		File  string `json:"file"`
		State string `json:"state"`
	}

	queryInput struct {
		SQL     string `json:"sql" jsonschema:"one statement"`
		MaxRows int    `json:"max_rows,omitempty" jsonschema:"rows to return, 100 by default and 1000 at most"`
	}

	accessInput struct {
		Setup string       `json:"setup,omitempty" jsonschema:"SQL that adds the sample rows, several statements allowed, run as the owner of the tables: it bypasses row level security"`
		Cases []accessCase `json:"cases" jsonschema:"what to try, 50 at most"`
	}

	accessCase struct {
		Name         string         `json:"name,omitempty" jsonschema:"what the case proves, such as: a stranger cannot read the list"`
		Role         string         `json:"role" jsonschema:"anon (no user), authenticated (a signed-in user) or service_role (bypasses row level security)"`
		UserID       string         `json:"user_id,omitempty" jsonschema:"UUID that baseveo.user_id() returns, required for authenticated; it need not be an existing user"`
		UserMetadata map[string]any `json:"user_metadata,omitempty" jsonschema:"object that baseveo.user_metadata() returns"`
		AppMetadata  map[string]any `json:"app_metadata,omitempty" jsonschema:"object that baseveo.app_metadata() returns"`
		Claims       map[string]any `json:"claims,omitempty" jsonschema:"token claims that baseveo.jwt(), baseveo.aal() and baseveo.is_anonymous() read, such as {\"aal\": \"aal2\"}"`
		SQL          string         `json:"sql" jsonschema:"one statement, run as this caller"`
		Verify       string         `json:"verify,omitempty" jsonschema:"one query, run after sql as the owner of the tables, to see what really changed"`
	}

	accessOutput struct {
		Cases []accessOutcome `json:"cases"`
	}

	accessOutcome struct {
		Name string `json:"name,omitempty"`
		inspect.Outcome
	}

	checkOutput struct {
		Findings []inspect.Finding `json:"findings"`
	}

	docsInput struct {
		Query string `json:"query,omitempty" jsonschema:"what to look for, in English, such as: upload a file from the browser"`
		Page  string `json:"page,omitempty" jsonschema:"instead of query, one page to read, such as guides/files or a /docs/ link found in another page"`
	}

	docsOutput struct {
		Pages []docs.Page `json:"pages"`
		More  []string    `json:"more,omitempty" jsonschema:"other pages that match, to read with page"`
	}

	logsInput struct {
		Function string `json:"function,omitempty" jsonschema:"one function; all of them by default"`
		Failed   bool   `json:"failed,omitempty" jsonschema:"only the calls that failed"`
		Limit    int    `json:"limit,omitempty" jsonschema:"calls to return, 20 by default"`
	}
)

// status leaves out the service_role key and the passwords, which baseveo status prints.
func (tools *mcpTools) status(ctx context.Context, _ noInput) (statusOutput, error) {
	config, secrets, local, err := tools.cli.load()
	if err != nil {
		return statusOutput{}, err
	}
	output := statusOutput{
		ProjectID: config.ProjectID, Services: []serviceOutput{}, APIURL: project.LocalAPIURL(config),
		ExposedSchema: config.Database.Schema, AnonKey: secrets.AnonKey,
	}
	never, err := neverStarted(local)
	if err != nil || never {
		return output, err
	}
	states, err := local.Status(ctx)
	if err != nil {
		return statusOutput{}, err
	}
	for _, state := range states {
		output.Running = output.Running || state.State == "running"
		output.Services = append(output.Services, serviceOutput{Name: state.Service, State: state.State, Health: state.Health})
	}
	profile, err := local.Profile()
	if err != nil {
		return statusOutput{}, err
	}
	output.Profile = string(profile)
	if profile.Runs("studio") {
		output.StudioURL = project.LocalStudioURL(config)
	}
	return output, nil
}

func (tools *mcpTools) schema(ctx context.Context, input schemaInput) (textOutput, error) {
	arguments := []string{"db", "dump"}
	if input.Schema != "" {
		arguments = append(arguments, "--schema="+input.Schema)
	}
	return tools.capture(ctx, arguments...)
}

func (tools *mcpTools) functionLogs(ctx context.Context, input logsInput) (textOutput, error) {
	if input.Limit <= 0 {
		input.Limit = mcpDefaultLogs
	}
	arguments := []string{"functions", "logs", "--limit=" + strconv.Itoa(input.Limit)}
	if input.Failed {
		arguments = append(arguments, "--failed")
	}
	if input.Function != "" {
		// After --, a name such as --remote is not read as a flag.
		arguments = append(arguments, "--", input.Function)
	}
	return tools.capture(ctx, arguments...)
}

// capture runs a command of the CLI and returns what it prints. The arguments must not let the
// assistant add a flag: --remote reaches a server.
func (tools *mcpTools) capture(ctx context.Context, arguments ...string) (textOutput, error) {
	var output bytes.Buffer
	environment := tools.cli.environment
	environment.Stdout = &output
	if err := Run(ctx, environment, append([]string{"--workdir=" + tools.cli.root}, arguments...)); err != nil {
		return textOutput{}, err
	}
	text := output.Bytes()
	if len(text) <= mcpMaxBytes {
		return textOutput{Text: string(text)}, nil
	}
	return textOutput{Text: strings.ToValidUTF8(string(text[:mcpMaxBytes]), ""), Truncated: true}, nil
}

func (tools *mcpTools) migrations(ctx context.Context, _ noInput) (migrationsOutput, error) {
	pool, err := tools.connect(ctx)
	if err != nil {
		return migrationsOutput{}, err
	}
	defer pool.Close()
	files := os.DirFS(filepath.Join(tools.cli.root, filepath.FromSlash(project.MigrationsFolder)))
	entries, err := migrate.Status(ctx, pool, migrate.Plan{Schema: migration.Schema, Files: files})
	if err != nil {
		return migrationsOutput{}, err
	}
	output := migrationsOutput{Migrations: []migrationOutput{}}
	for _, entry := range entries {
		output.Migrations = append(output.Migrations, migrationOutput{File: entry.Version, State: string(entry.State)})
	}
	return output, nil
}

func (tools *mcpTools) check(ctx context.Context, _ noInput) (checkOutput, error) {
	config, err := project.LoadConfig(tools.cli.root)
	if err != nil {
		return checkOutput{}, err
	}
	pool, err := tools.connect(ctx)
	if err != nil {
		return checkOutput{}, err
	}
	defer pool.Close()
	findings, err := inspect.Check(ctx, pool, config.Database.Schema)
	if findings == nil {
		findings = []inspect.Finding{}
	}
	return checkOutput{Findings: findings}, err
}

// docs answers with whole pages, which are short: an excerpt would cost a second call.
func (tools *mcpTools) docs(_ context.Context, input docsInput) (docsOutput, error) {
	if input.Page != "" {
		page, found := docs.Read(input.Page)
		if !found {
			return docsOutput{}, fmt.Errorf("no page %q: search with query", input.Page)
		}
		return docsOutput{Pages: []docs.Page{page}}, nil
	}
	output := docsOutput{Pages: []docs.Page{}}
	size := 0
	for _, page := range docs.Search(input.Query, mcpDocsMatches) {
		size += len(page.Text)
		if len(output.Pages) == 0 || (len(output.More) == 0 && size <= mcpDocsBytes) {
			output.Pages = append(output.Pages, page)
		} else {
			output.More = append(output.More, page.Path)
		}
	}
	return output, nil
}

func (tools *mcpTools) query(ctx context.Context, input queryInput) (inspect.Result, error) {
	pool, err := tools.connect(ctx)
	if err != nil {
		return inspect.Result{}, err
	}
	defer pool.Close()
	return inspect.ReadOnly(ctx, pool, input.SQL, mcpLimits(input.MaxRows))
}

func (tools *mcpTools) testAccess(ctx context.Context, input accessInput) (accessOutput, error) {
	if len(input.Cases) == 0 || len(input.Cases) > mcpMaxCases {
		return accessOutput{}, errCases
	}
	cases := make([]inspect.Case, 0, len(input.Cases))
	for position, one := range input.Cases {
		caller, err := one.caller()
		if err != nil {
			return accessOutput{}, fmt.Errorf("case %d: %w", position+1, err)
		}
		cases = append(cases, inspect.Case{Caller: caller, SQL: one.SQL, Verify: one.Verify})
	}
	pool, err := tools.connect(ctx)
	if err != nil {
		return accessOutput{}, err
	}
	defer pool.Close()
	outcomes, err := inspect.Access(ctx, pool, input.Setup, cases, inspect.Limits{Rows: mcpCaseRows, Bytes: mcpMaxBytes / len(cases)})
	if err != nil {
		return accessOutput{}, err
	}
	output := accessOutput{Cases: make([]accessOutcome, 0, len(outcomes))}
	for position, outcome := range outcomes {
		output.Cases = append(output.Cases, accessOutcome{Name: input.Cases[position].Name, Outcome: outcome})
	}
	return output, nil
}

var errCases = fmt.Errorf("give 1 to %d cases", mcpMaxCases)

var errAnonUser = errors.New("anon has no user: leave user_id out, or use the role authenticated")

func (input accessCase) caller() (callerrole.Caller, error) {
	if input.Role == callerrole.Anonymous && input.UserID != "" {
		return callerrole.Caller{}, errAnonUser
	}
	caller := callerrole.Caller{Role: input.Role, UserID: input.UserID}
	for _, object := range []struct {
		value map[string]any
		text  *string
	}{{input.UserMetadata, &caller.UserMetadata}, {input.AppMetadata, &caller.AppMetadata}, {input.Claims, &caller.Claims}} {
		if object.value == nil {
			continue
		}
		encoded, err := json.Marshal(object.value)
		if err != nil {
			return callerrole.Caller{}, fmt.Errorf("encode the caller: %w", err)
		}
		*object.text = string(encoded)
	}
	return caller, caller.Check()
}

func (tools *mcpTools) connect(ctx context.Context) (*pgxpool.Pool, error) {
	config, secrets, _, err := tools.cli.load()
	if err != nil {
		return nil, err
	}
	return tools.cli.connect(ctx, config, secrets)
}

func mcpLimits(rows int) inspect.Limits {
	if rows <= 0 {
		rows = mcpDefaultRows
	}
	return inspect.Limits{Rows: min(rows, mcpMaxRows), Bytes: mcpMaxBytes}
}
