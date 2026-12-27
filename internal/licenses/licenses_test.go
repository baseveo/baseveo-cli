package licenses

import (
	"flag"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "rewrite modules.txt from the modules of go.mod")

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)`)

// vendorFolder is what go mod vendor writes for the modules of go.mod, in a temporary folder.
func vendorFolder(t *testing.T) fs.FS {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "vendor")
	output, err := exec.CommandContext(t.Context(), "go", "mod", "vendor", "-o", folder).CombinedOutput() //nolint:gosec // the folder is under t.TempDir
	require.NoError(t, err, string(output))
	return os.DirFS(folder)
}

// collect joins the license files of a vendor folder, in the order of their paths.
func collect(vendor fs.FS) (string, error) {
	var text strings.Builder
	err := fs.WalkDir(vendor, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !licenseFile.MatchString(entry.Name()) || path.Ext(name) == ".go" {
			return err
		}
		contents, err := fs.ReadFile(vendor, name)
		if err != nil {
			return err
		}
		text.WriteString(section(name, strings.TrimRight(string(contents), "\n")+"\n"))
		return nil
	})
	return text.String(), err
}

func TestModulesMatchGoMod(t *testing.T) {
	// Arrange
	expected, err := collect(vendorFolder(t))
	require.NoError(t, err)
	if *update {
		require.NoError(t, os.WriteFile("modules.txt", []byte(expected), 0o600))
		return
	}

	// Assert
	assert.Equal(t, expected, modules, "modules.txt does not match the modules of go.mod: run make licenses")
}

func TestEveryModuleHasItsLicense(t *testing.T) {
	// Arrange
	vendor := vendorFolder(t)
	list, err := fs.ReadFile(vendor, "modules.txt")
	require.NoError(t, err)

	for line := range strings.Lines(string(list)) {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "#" {
			continue
		}
		// A module of which no package is used is listed without being vendored.
		if _, err := fs.Stat(vendor, fields[1]); err != nil {
			continue
		}

		// Assert
		assert.Regexp(t, `(?mi)^==== `+regexp.QuoteMeta(fields[1])+`/(licen[cs]e|copying)`, Text())
	}
}

func TestTextNamesTheStandardLibrary(t *testing.T) {
	assert.Contains(t, Text(), "==== Go standard library ====\n\nCopyright 2009 The Go Authors.")
}
