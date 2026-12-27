package enrich

import "testing"

// TestMayBeOneArtistDoubtsBothWaysRound: two names that one artist can have get a
// yes, and two that nothing connects a no, whichever is given first.
func TestMayBeOneArtistDoubtsBothWaysRound(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"Herbert von Karajan", "Karajan", true},
		{"Karajan, Herbert von", "Herbert von Karajan", true},
		{"Simon & Garfunkel", "Garfunkel and Simon", true},
		{"The Carpenters", "Carpenters", true},
		{"The Who", "Who", true},
		{"Björk", "Bjork", true},
		{"Band feat. Guest", "Band", true},
		{"U2 feat. Guest", "U2", true},
		{"U2 feat. Guest", "U2 feat. Another", true},
		{"!!! feat. Guest", "!!!", true},
		// Two people, and still a yes: it is a doubt.
		{"Anna Karajan", "Karajan", true},

		{"Obscure Soprano", "Karajan", false},
		{"Obscure Soprano feat. Guest", "Karajan", false},
		{"Goldfinger", "Gold", false},
		{"Yes Minister", "Yes", false},
		{"U2", "UB40", false},
		{"The The", "The", false},
		{"The Who", "The Band", false},
		// Each folds to nothing, which is not the same name.
		{"!!!", "∆", false},
		{"!!!", "Karajan", false},
		{"", "Karajan", false},
		// One artist, and still a no: the comparison cannot tell.
		{"J.S. Bach", "Johann Sebastian Bach", false},
		{"R.E.M.", "REM", false},
		{"Berlin Philharmonic", "Berliner Philharmoniker", false},
	} {
		if got := MayBeOneArtist(tc.a, tc.b); got != tc.want {
			t.Errorf("MayBeOneArtist(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := MayBeOneArtist(tc.b, tc.a); got != tc.want {
			t.Errorf("MayBeOneArtist(%q, %q) = %v, want %v", tc.b, tc.a, got, tc.want)
		}
	}
}
