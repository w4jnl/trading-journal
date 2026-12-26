package handlers

import (
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// Free-text search in the journal: ?q= on the feed, its exports and the API.
// A note matches when it contains every word (or "quoted phrase") somewhere
// in its text, strategy, symbol or account name, whatever the case. The match
// is made here and not in SQL, whose LIKE knows no case beyond ASCII and
// would also find the machine comments no reader sees.

// journalSearchMax caps what a search box sends.
const journalSearchMax = 200

// The feed lists the newest entries only; a search reaches further back.
const (
	journalFeedLimit   = 100
	journalSearchLimit = 500
)

// searchTerms splits a query into lower-case words and quoted phrases.
func searchTerms(q string) []string {
	var terms []string
	for i, part := range strings.Split(lowerRunes(q), `"`) {
		if i%2 == 1 { // between quotes
			if p := strings.Join(strings.Fields(part), " "); p != "" {
				terms = append(terms, p)
			}
			continue
		}
		terms = append(terms, strings.Fields(part)...)
	}
	return terms
}

// lowerRunes lowers rune by rune, so an index into the result is one into
// the original's runes too.
func lowerRunes(s string) string { return strings.Map(unicode.ToLower, s) }

// matchesSearch reports whether the entry holds every term.
func (r feedRow) matchesSearch(terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	text := previewComment.ReplaceAllString(r.Body, " ")
	text = previewImage.ReplaceAllString(text, " ")
	parts := []string{text}
	for _, p := range []*string{r.StrategyName, r.TradeSymbol, r.AccountName} {
		if p != nil {
			parts = append(parts, *p)
		}
	}
	// Line breaks count as spaces, so a phrase may run over one.
	hay := lowerRunes(strings.Join(strings.Fields(strings.Join(parts, " \x00 ")), " "))
	for _, t := range terms {
		if !strings.Contains(hay, t) {
			return false
		}
	}
	return true
}

// searchSnippet is the feed's excerpt for a search: n runes of the readable
// text around the first match, with every match marked. Without a match in
// that text (it was the symbol, or inside a table) it is the usual excerpt.
func searchSnippet(body string, terms []string, n int) template.HTML {
	text := []rune(previewText(body, 0))
	low := []rune(lowerRunes(string(text)))
	hit := make([]bool, len(text))
	first := -1
	for _, t := range terms {
		term := []rune(t)
		for i := 0; i+len(term) <= len(low); i++ {
			if string(low[i:i+len(term)]) != t {
				continue
			}
			if first < 0 || i < first {
				first = i
			}
			for j := range term {
				hit[i+j] = true
			}
			i += len(term) - 1
		}
	}
	if first < 0 {
		return template.HTML(template.HTMLEscapeString(previewText(body, n)))
	}
	start := 0
	if first > n/3 {
		start = first - n/3
		for start < first && text[start-1] != ' ' {
			start++ // begin at a word
		}
	}
	end := min(start+n, len(text))
	var b strings.Builder
	if start > 0 {
		b.WriteString("…")
	}
	for i := start; i < end; {
		j := i
		for j < end && hit[j] == hit[i] {
			j++
		}
		part := template.HTMLEscapeString(string(text[i:j]))
		if hit[i] {
			part = "<mark>" + part + "</mark>"
		}
		b.WriteString(part)
		i = j
	}
	if end < len(text) {
		b.WriteString("…")
	}
	return template.HTML(b.String())
}

// setSearch takes the ?q= of a request.
func (f *journalFilters) setSearch(q string) {
	q = strings.TrimSpace(q)
	if r := []rune(q); len(r) > journalSearchMax {
		q = strings.TrimSpace(string(r[:journalSearchMax]))
	}
	f.q, f.terms = q, searchTerms(q)
}

// values re-emits the active filters as query values: what the exports, the
// chips and the pattern links carry on.
func (f journalFilters) values() url.Values {
	v := url.Values{}
	if f.q != "" {
		v.Set("q", f.q)
	}
	if f.fromStr != "" {
		v.Set("from", f.fromStr)
	}
	if f.toStr != "" {
		v.Set("to", f.toStr)
	}
	for _, s := range f.scopes {
		v.Add("scope", s)
	}
	for _, t := range f.tags {
		v.Add("tag", t)
	}
	for _, id := range f.strategies {
		v.Add("strategy", strconv.FormatInt(id, 10))
	}
	if f.strategyNone {
		v.Add("strategy", "none")
	}
	f.labelValues(v)
	return v
}
