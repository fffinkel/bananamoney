package main

import (
	"strings"
	"unicode"
)

// suggestion is the category a transaction most likely belongs in, going by how
// transactions from the same merchant were categorized before.
type suggestion struct {
	CategoryID   int64
	CategoryName string
	Count, Total int    // Count of the Total earlier transactions from this merchant were in it
	Rule         string // the always-suggest rule it came from, if any; then Count and Total are 0
}

// suggester learns from categorized transactions. Build one per request: it is cheap.
type suggester struct {
	rules  []skipRule
	always []suggestRule
	// merchant key -> category ID -> times used, and the order categories were first seen
	counts map[string]map[int64]int
	order  map[string][]int64
	names  map[int64]string
}

func newSuggester(all []transaction, rules []skipRule, always []suggestRule) *suggester {
	s := &suggester{rules: rules, always: always, counts: map[string]map[int64]int{}, order: map[string][]int64{}, names: map[int64]string{}}
	// all is newest first, so on a tie the most recently used category wins.
	for _, t := range all {
		if t.CategoryID == 0 || s.skipped(t) != "" {
			continue
		}
		key := merchantKey(t)
		if key == "" {
			continue
		}
		if s.counts[key] == nil {
			s.counts[key] = map[int64]int{}
		}
		if s.counts[key][t.CategoryID] == 0 {
			s.order[key] = append(s.order[key], t.CategoryID)
		}
		s.counts[key][t.CategoryID]++
		s.names[t.CategoryID] = t.CategoryName
	}
	return s
}

// suggest returns the category of the first always-suggest rule t matches, or else
// the most used category for t's merchant, if there is one.
func (s *suggester) suggest(t transaction) (suggestion, bool) {
	text := matchText(t)
	for _, r := range s.always {
		if strings.Contains(text, strings.ToLower(r.Pattern)) {
			return suggestion{CategoryID: r.CategoryID, CategoryName: r.CategoryName, Rule: r.Pattern}, true
		}
	}
	if s.skipped(t) != "" {
		return suggestion{}, false
	}
	key := merchantKey(t)
	counts := s.counts[key]
	if len(counts) == 0 {
		return suggestion{}, false
	}
	var best suggestion
	for _, id := range s.order[key] {
		best.Total += counts[id]
		if counts[id] > best.Count {
			best.CategoryID, best.Count = id, counts[id]
		}
	}
	best.CategoryName = s.names[best.CategoryID]
	return best, true
}

// skipped returns the skip rule t matches, or "".
func (s *suggester) skipped(t transaction) string {
	text := matchText(t)
	for _, r := range s.rules {
		if strings.Contains(text, strings.ToLower(r.Pattern)) {
			return r.Pattern
		}
	}
	return ""
}

// matchText is what rules match against: payee and description, lower case.
func matchText(t transaction) string {
	return strings.ToLower(t.Payee + " " + t.Description)
}

// merchantKey identifies who a transaction was with: the bank's cleaned-up name if
// it has one, otherwise the description without numbers and punctuation, which
// change from one purchase to the next. Money in and money out are kept apart, so
// a refund does not teach what a purchase is.
func merchantKey(t transaction) string {
	name := t.Payee
	if strings.TrimSpace(name) == "" {
		name = t.Description
	}
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.IsLetter(r) })
	if len(words) == 0 {
		return ""
	}
	dir := "out:"
	if t.AmountMinor > 0 {
		dir = "in:"
	}
	return dir + strings.Join(words, " ")
}
