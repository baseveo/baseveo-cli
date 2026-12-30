package inspect

import (
	"context"
	_ "embed" // for the query
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed check.sql
var checkQuery string

// Finding is a mistake in the rights or the indexes of the exposed schema.
type Finding struct {
	Level   string `json:"level" jsonschema:"error (rows are exposed), warning (likely a mistake) or info (performance)"`
	Rule    string `json:"rule"`
	Object  string `json:"object"`
	Problem string `json:"problem"`
	Fix     string `json:"fix"`
}

// Check looks for the usual mistakes in schema, the most serious first. It reads the catalog alone:
// a policy that compares the wrong column goes unseen.
func Check(ctx context.Context, pool *pgxpool.Pool, schema string) ([]Finding, error) {
	rows, err := pool.Query(ctx, checkQuery, schema)
	if err != nil {
		return nil, fmt.Errorf("check the schema: %w", err)
	}
	findings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Finding])
	if err != nil {
		return nil, fmt.Errorf("check the schema: %w", err)
	}
	return findings, nil
}
