package docs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSectionsAreReadBack(t *testing.T) {
	first, err := Section("guides/a", "---\ntitle: \"Say \\\"hi\\\"\"\nprev: false\n---\n\nText\n\n---\n\nmore ====\n")
	require.NoError(t, err)
	second, err := Section("guides/b", "---\ntitle: Plain\n---\nEnd")
	require.NoError(t, err)

	assert.Equal(t, []Page{
		{Path: "guides/a", Title: `Say "hi"`, Text: "Text\n\n---\n\nmore ===="},
		{Path: "guides/b", Title: "Plain", Text: "End"},
	}, parse(first+second))

	_, err = Section("guides/c", "no header")
	assert.ErrorIs(t, err, errNoTitle)
}

func TestReadAcceptsTheAddressOfTheWebsite(t *testing.T) {
	for _, path := range []string{"guides/files", "/docs/guides/files/"} {
		page, found := Read(path)

		assert.True(t, found, path)
		assert.Equal(t, "guides/files", page.Path)
		assert.NotEmpty(t, page.Text)
	}
	_, found := Read("guides/unknown")
	assert.False(t, found)
}

func TestSearchFindsThePageThatAnswers(t *testing.T) {
	tests := map[string]string{
		"keep rows to their owner with a policy": "guides/row-level-security/keep-rows-to-their-owner",
		"signInWithOtp":                          "reference/js-sdk/email-links-and-codes",
		"upload a file from the browser":         "guides/files/upload-from-the-browser",
		"follow table changes in realtime":       "guides/realtime/follow-the-changes-of-a-table",
		"signed url of a private file":           "guides/files/show-a-private-file",
		"run a function on a schedule":           "guides/edge-functions/run-on-a-schedule-or-a-change",
	}
	for query, want := range tests {
		t.Run(query, func(t *testing.T) {
			var paths []string
			for _, page := range Search(query, 5) {
				paths = append(paths, page.Path)
			}
			assert.Contains(t, paths, want)
		})
	}
	assert.Empty(t, Search("zzzz", 5))
	assert.Empty(t, Search("", 5))
}
