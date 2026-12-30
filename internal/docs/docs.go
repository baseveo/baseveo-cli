// Package docs holds the documentation of baseveo.com, as it was when this CLI was released, and
// searches it.
package docs

import (
	"cmp"
	_ "embed" // for the pages
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// pagesFile is written by make docs.
//
//go:embed pages.txt
var pagesFile string

const (
	sectionStart = "==== "
	sectionEnd   = " ===="
	separator    = " | "
)

// Page is one page of the documentation.
type Page struct {
	// Path is the address under /docs, such as guides/files/go-live.
	Path  string `json:"page"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

var errNoTitle = errors.New("the page has no title")

// Section is the part of pages.txt for a page of the website, from its Markdown source.
func Section(path, source string) (string, error) {
	_, afterOpening, _ := strings.Cut(source, "---\n")
	header, text, _ := strings.Cut(afterOpening, "\n---\n")
	for line := range strings.Lines(header) {
		value, found := strings.CutPrefix(strings.TrimSpace(line), "title: ")
		if !found {
			continue
		}
		title := value
		if unquoted, err := strconv.Unquote(value); err == nil {
			title = unquoted
		}
		return sectionStart + path + separator + title + sectionEnd + "\n" + strings.TrimSpace(text) + "\n\n", nil
	}
	return "", errNoTitle
}

// parse reads the sections of a pages.txt.
func parse(file string) []Page {
	var pages []Page
	var text strings.Builder
	flush := func() {
		if len(pages) > 0 {
			pages[len(pages)-1].Text = strings.TrimSpace(text.String())
		}
		text.Reset()
	}
	for line := range strings.Lines(file) {
		heading, opened := strings.CutPrefix(line, sectionStart)
		heading, closed := strings.CutSuffix(heading, sectionEnd+"\n")
		path, title, named := strings.Cut(heading, separator)
		if !opened || !closed || !named {
			text.WriteString(line)
			continue
		}
		flush()
		pages = append(pages, Page{Path: path, Title: title})
	}
	flush()
	return pages
}

// Pages lists the pages of the documentation.
var Pages = sync.OnceValue(func() []Page { return parse(pagesFile) })

var allPages = sync.OnceValue(func() index { return newIndex(Pages()) })

// Search ranks the pages that answer query, the best first.
func Search(query string, limit int) []Page { return allPages().search(query, limit) }

// Read returns the page at path, also written as on the website: /docs/guides/files/.
func Read(path string) (Page, bool) {
	path = strings.TrimPrefix(strings.Trim(path, "/"), "docs/")
	pages := Pages()
	position := slices.IndexFunc(pages, func(page Page) bool { return page.Path == path })
	if position < 0 {
		return Page{}, false
	}
	return pages[position], true
}

var wordPattern = regexp.MustCompile(`[\pL\pN]+`)

// words splits a text into lowercase words, without a final s. An identifier such as user_id or
// signInWithOtp gives its parts, and also itself in one word.
func words(text string) []string {
	var found []string
	add := func(word string) {
		if len(word) > 3 {
			word = strings.TrimSuffix(word, "s")
		}
		found = append(found, word)
	}
	for _, word := range wordPattern.FindAllString(text, -1) {
		start := 0
		runes := []rune(word)
		for position := 1; position < len(runes); position++ {
			if unicode.IsUpper(runes[position]) && unicode.IsLower(runes[position-1]) {
				add(strings.ToLower(string(runes[start:position])))
				start = position
			}
		}
		add(strings.ToLower(string(runes[start:])))
		if start > 0 {
			add(strings.ToLower(word))
		}
	}
	return found
}

// index ranks pages with BM25: a word counts more when few pages have it.
type index struct {
	pages     []Page
	counts    []map[string]float64
	lengths   []float64
	average   float64
	frequency map[string]float64
}

// titleWeight counts a word of the title or the address as several of the text.
const titleWeight = 5

func newIndex(pages []Page) index {
	built := index{pages: pages, frequency: map[string]float64{}}
	for _, page := range pages {
		counts, length := map[string]float64{}, 0.0
		for _, word := range words(page.Text) {
			counts[word]++
			length++
		}
		for _, word := range words(page.Title + " " + page.Path) {
			counts[word] += titleWeight
		}
		for word := range counts {
			built.frequency[word]++
		}
		built.counts = append(built.counts, counts)
		built.lengths = append(built.lengths, length)
		built.average += length / float64(len(pages))
	}
	return built
}

func (built index) search(query string, limit int) []Page {
	const saturation, lengthWeight = 1.2, 0.75
	asked := words(query)
	slices.Sort(asked)
	asked = slices.Compact(asked)
	type match struct {
		page  Page
		score float64
	}
	var matches []match
	for position, page := range built.pages {
		score := 0.0
		for _, word := range asked {
			count := built.counts[position][word]
			if count == 0 {
				continue
			}
			rarity := math.Log(1 + (float64(len(built.pages))-built.frequency[word]+0.5)/(built.frequency[word]+0.5))
			score += rarity * count * (saturation + 1) /
				(count + saturation*(1-lengthWeight+lengthWeight*built.lengths[position]/built.average))
		}
		if score > 0 {
			matches = append(matches, match{page, score})
		}
	}
	slices.SortStableFunc(matches, func(a, b match) int { return cmp.Compare(b.score, a.score) })
	var found []Page
	for _, one := range matches[:min(limit, len(matches))] {
		found = append(found, one.page)
	}
	return found
}
