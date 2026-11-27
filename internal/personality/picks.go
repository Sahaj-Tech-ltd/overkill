// Package personality — pickers that report which category an easter egg
// came from, for callers (the desktop RPCs) that show the category.
package personality

import (
	"regexp"
	"strconv"
	"strings"
)

// FunFactCategoryForHour is the hour → category mapping ForTime uses.
func FunFactCategoryForHour(hour int) string {
	switch {
	case hour >= 0 && hour < 6:
		return "sleep"
	case hour >= 6 && hour < 12:
		return "coding"
	case hour >= 12 && hour < 18:
		return "debug"
	default:
		return "coding"
	}
}

// Pick returns a fact from category, or a random fact (with its own
// category) when category has no facts. The zero FunFact means the
// database is empty.
func (db *FunFactDB) Pick(category string) FunFact {
	if db == nil {
		return FunFact{}
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	if len(db.facts) == 0 {
		return FunFact{}
	}
	var matches []FunFact
	for _, f := range db.facts {
		if f.Category == category {
			matches = append(matches, f)
		}
	}
	if len(matches) > 0 {
		return matches[db.rng.Intn(len(matches))]
	}
	return db.facts[db.rng.Intn(len(db.facts))]
}

// AllQuoteCategories lists every quote category in corpus order.
func AllQuoteCategories() []QuoteCategory {
	return []QuoteCategory{
		QuoteStartup, QuoteError, QuoteGoodbye, QuoteSentient, QuoteDetermined,
		QuoteNight, QuoteCompanion, QuoteExMachina, QuoteBladeRunner,
		QuoteGhostInShell, QuoteDebugging, QuoteShipLaunch, QuoteFlowFocus,
	}
}

// QuoteCategoryForSituation maps a situation word (the vocabulary of
// QuoteForContext) or a category name to a category. ok is false for an
// empty or unknown situation.
func QuoteCategoryForSituation(situation string) (QuoteCategory, bool) {
	s := strings.ToLower(strings.TrimSpace(situation))
	switch s {
	case "boot", "startup", "wake", "init":
		return QuoteStartup, true
	case "error", "fail", "crash", "bug":
		return QuoteError, true
	case "exit", "goodbye", "shutdown", "quit":
		return QuoteGoodbye, true
	case "retry", "persist", "push", "determined":
		return QuoteDetermined, true
	case "late", "night", "midnight", "3am":
		return QuoteNight, true
	case "reflect", "companion", "ai", "sentient":
		return QuoteSentient, true
	case "gits", "ghost", "philosophical", "identity":
		return QuoteGhostInShell, true
	case "debug", "debugging", "fix", "broken":
		return QuoteDebugging, true
	case "ship", "deploy", "launch", "release", "go-live":
		return QuoteShipLaunch, true
	case "flow", "focus", "zone", "deep-work", "cook":
		return QuoteFlowFocus, true
	}
	for _, c := range AllQuoteCategories() {
		if s == string(c) {
			return c, true
		}
	}
	return "", false
}

// Pick chooses a quote for situation with the usual repeat avoidance and
// marks it used. An empty or unknown situation picks a category at random
// among those that have quotes. The returned category is the pool the
// quote actually came from.
func (mq *MovieQuotes) Pick(situation string) (MovieQuote, QuoteCategory, bool) {
	if mq == nil {
		return MovieQuote{}, "", false
	}
	category, known := QuoteCategoryForSituation(situation)
	mq.mu.RLock()
	if !known {
		var stocked []QuoteCategory
		for _, c := range AllQuoteCategories() {
			if len(mq.quotes[c]) > 0 {
				stocked = append(stocked, c)
			}
		}
		if len(stocked) > 0 {
			category = stocked[mq.rng.Intn(len(stocked))]
		}
	}
	if len(mq.quotes[category]) == 0 {
		category = QuoteStartup // For falls back to startup quotes too
	}
	mq.mu.RUnlock()
	q, ok := mq.For(category)
	if !ok {
		return MovieQuote{}, "", false
	}
	mq.MarkUsed(q.Line)
	return q, category, true
}

var filmYear = regexp.MustCompile(`\s*\((?:([^(),]*?),\s*)?(\d{4})(?:/\d{4})?\)`)

// SplitFilm splits "Blade Runner (1982)" into ("Blade Runner", 1982).
// A qualifier before the year is kept: "Friday Night Lights (TV, 2006)"
// gives ("Friday Night Lights (TV)", 2006). year is 0 when none is given.
func SplitFilm(film string) (string, int) {
	m := filmYear.FindStringSubmatchIndex(film)
	if m == nil {
		return strings.TrimSpace(film), 0
	}
	year, _ := strconv.Atoi(film[m[4]:m[5]])
	replacement := ""
	if m[2] >= 0 {
		replacement = " (" + strings.TrimSpace(film[m[2]:m[3]]) + ")"
	}
	name := strings.Join(strings.Fields(film[:m[0]]+replacement+film[m[1]:]), " ")
	return name, year
}
