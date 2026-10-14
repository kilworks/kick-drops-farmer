package main

import "testing"

// chaine-a en Slots & Casino (28) ne doit pas compter pour une campagne Crypto (320).
func TestEligible(t *testing.T) {
	if eligible(watchInfo{Categories: []int{28}}, 320) {
		t.Fatal("live hors categorie accepte")
	}
	if !eligible(watchInfo{Categories: []int{28, 320}}, 320) {
		t.Fatal("live dans la categorie refuse")
	}
	if !eligible(watchInfo{Categories: []int{28}}, 0) {
		t.Fatal("sans category_id, tout live doit passer")
	}
}

// targets > ancien couple channels/category_id > rien.
func TestAccountTargets(t *testing.T) {
	multi := account{Channels: []string{"x"}, Targets: []target{{CategoryID: 320}, {CategoryID: 3}}}
	if got := multi.targets(); len(got) != 2 || got[1].CategoryID != 3 {
		t.Fatalf("targets ignores: %+v", got)
	}
	single := account{Channels: []string{"chaine-a"}, CategoryID: 320}
	if got := single.targets(); len(got) != 1 || got[0].Channels[0] != "chaine-a" || got[0].CategoryID != 320 {
		t.Fatalf("ancien format perdu: %+v", got)
	}
	if (account{}).targets() != nil {
		t.Fatal("compte XP sans cible doit garder le comportement d'origine")
	}
}
