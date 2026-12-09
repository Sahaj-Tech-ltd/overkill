package personality

import "testing"

func TestSplitFilm(t *testing.T) {
	cases := []struct {
		in   string
		name string
		year int
	}{
		{"Blade Runner (1982)", "Blade Runner", 1982},
		{"Friday Night Lights (TV, 2006)", "Friday Night Lights (TV)", 2006},
		{"Dune (1984/2021)", "Dune", 1984},
		{"Star Trek (2009) — Bones McCoy", "Star Trek — Bones McCoy", 2009},
		{"Apollo 11 — documented in For All Mankind", "Apollo 11 — documented in For All Mankind", 0},
	}
	for _, c := range cases {
		name, year := SplitFilm(c.in)
		if name != c.name || year != c.year {
			t.Errorf("SplitFilm(%q) = %q, %d; want %q, %d", c.in, name, year, c.name, c.year)
		}
	}
}

func TestFunFactPickReportsCategory(t *testing.T) {
	db := NewFunFactDB()
	if f := db.Pick("debug"); f.Category != "debug" || f.Fact == "" {
		t.Fatalf("Pick(debug) = %+v", f)
	}
	if f := db.Pick("nope"); f.Category == "nope" || f.Fact == "" {
		t.Fatalf("Pick(nope) should fall back to a real fact, got %+v", f)
	}
	for hour, want := range map[int]string{3: "sleep", 9: "coding", 15: "debug", 22: "coding"} {
		if got := FunFactCategoryForHour(hour); got != want {
			t.Errorf("FunFactCategoryForHour(%d) = %q, want %q", hour, got, want)
		}
	}
}

func TestMovieQuotesPick(t *testing.T) {
	mq := NewMovieQuotes()
	q, cat, ok := mq.Pick("deploy")
	if !ok || cat != QuoteShipLaunch || q.Line == "" {
		t.Fatalf("Pick(deploy) = %+v, %q, %v", q, cat, ok)
	}
	if _, cat, ok := mq.Pick("blade_runner"); !ok || cat != QuoteBladeRunner {
		t.Fatalf("category names are accepted, got %q", cat)
	}
	if _, cat, ok := mq.Pick(""); !ok || cat == "" {
		t.Fatalf("empty situation picks some category, got %q", cat)
	}
	// The two most recent quotes are avoided.
	var recent []string
	for i := 0; i < 30; i++ {
		q, _, _ := mq.Pick("debug")
		for _, r := range recent {
			if r == q.Line {
				t.Fatalf("quote %q repeated within two picks", q.Line)
			}
		}
		recent = append(recent, q.Line)
		if len(recent) > 2 {
			recent = recent[1:]
		}
	}
}
