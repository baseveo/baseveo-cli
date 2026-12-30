// Command generate writes pages.txt, the documentation inside the CLI, from a checkout of
// baseveo-site: make docs.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/baseveo/baseveo-cli/internal/docs"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: generate <baseveo-site folder> <output file>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "generate:", err)
		os.Exit(1)
	}
}

func run(site, output string) error {
	source := os.DirFS(filepath.Join(site, "src", "content", "docs", "docs"))
	var text strings.Builder
	err := fs.WalkDir(source, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Ext(name) != ".md" {
			return err
		}
		content, err := fs.ReadFile(source, name)
		if err != nil {
			return err
		}
		section, err := docs.Section(strings.TrimSuffix(name, ".md"), string(content))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		text.WriteString(section)
		return nil
	})
	if err != nil {
		return err
	}
	return os.WriteFile(output, []byte(text.String()), 0o600) //nolint:gosec // the developer picks the file
}
