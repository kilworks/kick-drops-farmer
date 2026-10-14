package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Les quatre reponses doivent etre distinctes. Un controle qui ne rend qu'une
// seule valeur ne mesure rien, quel que soit le nombre de cas qu'on lui donne.
func TestCompareSeenSeparatesTheFourCases(t *testing.T) {
	now := time.Date(2026, 8, 2, 12, 0, 0, 0, time.UTC)
	stopped := now.Add(-90 * time.Minute)

	cases := []struct {
		label      string
		prev       map[string]seenXP
		total      int
		wantKnown  bool
		wantExcl   bool
		wantGained int
	}{
		{
			// Le cas qui valide le farmer : rien n'a bouge pendant l'arret.
			label:     "rien pendant l'arret",
			prev:      map[string]seenXP{"A": {TotalXP: 94592, At: stopped}},
			total:     94592,
			wantKnown: true, wantExcl: true, wantGained: 0,
		},
		{
			// Le cas E16 : l'XP monte sans nous. C'est la seule mesure qui
			// aurait pu contredire deux mois de fausse confirmation.
			label:     "l'XP a monte pendant l'arret",
			prev:      map[string]seenXP{"A": {TotalXP: 94592, At: stopped}},
			total:     94700,
			wantKnown: true, wantExcl: false, wantGained: 108,
		},
		{
			label: "aucune mesure precedente",
			prev:  map[string]seenXP{},
			total: 94592,
			// Ni exclusif ni non exclusif : on ne sait pas, et on le dit.
			wantKnown: false,
		},
		{
			// Une baisse d'un cumul monotone veut dire qu'on compare deux
			// choses differentes. Ne rien conclure.
			label:     "l'XP a baisse, donc ce n'est pas le meme compte",
			prev:      map[string]seenXP{"A": {TotalXP: 94592, At: stopped}},
			total:     10,
			wantKnown: false,
		},
	}

	seen := map[string]bool{}
	for _, c := range cases {
		got := compareSeen("A", c.prev, now, c.total)
		if got.Known != c.wantKnown || got.Exclusif != c.wantExcl {
			t.Errorf("%s: known=%v exclusif=%v, attendu known=%v exclusif=%v",
				c.label, got.Known, got.Exclusif, c.wantKnown, c.wantExcl)
		}
		if c.wantKnown && got.Gained != c.wantGained {
			t.Errorf("%s: gained=%d, attendu %d", c.label, got.Gained, c.wantGained)
		}
		if seen[got.String()] {
			t.Errorf("%s produit un message deja vu: %q", c.label, got.String())
		}
		seen[got.String()] = true
	}
	if len(seen) != 4 {
		t.Fatalf("les 4 cas donnent %d messages distincts, pas 4", len(seen))
	}
}

// Un fichier illisible doit se lire "je ne sais pas", jamais "rien n'a bouge".
// Confondre les deux rendrait ce controle silencieusement inoffensif, ce qui
// est precisement la panne qu'il existe pour detecter.
func TestUnreadableStateIsNotSilentSuccess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "attribution.json")
	if err := os.WriteFile(path, []byte("{ceci n'est pas du json"), 0600); err != nil {
		t.Fatal(err)
	}
	v := compareSeen("A", loadSeen(path), time.Now(), 94592)
	if v.Known {
		t.Fatal("un etat illisible a produit un verdict")
	}
	if v.Exclusif {
		t.Fatal("un etat illisible a ete lu comme une attribution exclusive")
	}
}

// checkAttribution ne doit jamais emporter le programme.
//
// Ce test manquait, et c'est le seul qui comptait. Les trois autres couvrent
// des fonctions pures ; celle-ci est la seule qui tourne au demarrage sur la
// carte, et elle a panique des le premier lancement reel parce qu'elle
// appelait getLevel sur un runner dont le client TLS n'existait pas encore.
// Le daemon est tombe. Une sonde qui tue ce qu'elle observe n'est pas une
// sonde. Tester ce qui est facile a tester n'est pas tester.
func TestCheckAttributionSurvivesARunnerWithNoClient(t *testing.T) {
	t.Setenv("CLAWD_ATTRIBUTION", filepath.Join(t.TempDir(), "attribution.json"))

	defer func() {
		if v := recover(); v != nil {
			t.Fatalf("checkAttribution a panique: %v", v)
		}
	}()
	// Exactement la construction que fait main() : ni client, ni warmup.
	checkAttribution([]*acctRunner{
		{name: "A", bearer: "x", cookies: ""},
	})
}

// Temoin : sans compte, la fonction ne fait rien et ne panique pas non plus.
func TestCheckAttributionWithNoRunners(t *testing.T) {
	t.Setenv("CLAWD_ATTRIBUTION", filepath.Join(t.TempDir(), "attribution.json"))
	defer func() {
		if v := recover(); v != nil {
			t.Fatalf("checkAttribution a panique sur une liste vide: %v", v)
		}
	}()
	checkAttribution(nil)
}

func TestSaveSeenRoundTripAndAtomicity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "attribution.json")
	at := time.Date(2026, 8, 2, 10, 30, 0, 0, time.UTC)

	if err := saveSeen(path, map[string]seenXP{"A": {TotalXP: 94592, At: at}}); err != nil {
		t.Fatal(err)
	}
	got := loadSeen(path)
	if got["A"].TotalXP != 94592 || !got["A"].At.Equal(at) {
		t.Fatalf("relecture %+v", got["A"])
	}
	// Le fichier temporaire ne doit pas survivre : sinon un lecteur naif finit
	// par ramasser une version a moitie ecrite.
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("le fichier .tmp a survecu au rename")
	}

	// Temoin : une seconde ecriture doit ecraser, pas fusionner en silence.
	if err := saveSeen(path, map[string]seenXP{"B": {TotalXP: 1, At: at}}); err != nil {
		t.Fatal(err)
	}
	if _, still := loadSeen(path)["A"]; still {
		t.Fatal("l'ancien compte survit a une reecriture complete")
	}
}
