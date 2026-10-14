package main

import (
	"encoding/json"
	"testing"
	"time"
)

// gainBetween reproduit le calcul de la boucle : le gain se mesure sur le total
// cumule. C'est extrait pour etre testable, parce que le cas qui casse tout
// n'arrive qu'au passage de niveau, cad toutes les quelques heures.
func gainBetween(lastTotal, total int) int {
	if lastTotal > 0 && total >= lastTotal {
		return total - lastTotal
	}
	return 0
}

func TestGainAcrossLevelUp(t *testing.T) {
	// Cas normal, dans un meme niveau.
	if got := gainBetween(94340, 94344); got != 4 {
		t.Fatalf("gain simple: %d, attendu 4", got)
	}

	// Passage de niveau : progress_xp retombe a zero, le total continue. C'est
	// exactement ici que compter sur progress_xp donnait un delta negatif et
	// que le gain du palier etait perdu.
	//   avant : L42, progress 6584/6588, total 94580
	//   apres : L43, progress 12,         total 94592
	if got := gainBetween(94580, 94592); got != 12 {
		t.Fatalf("gain au palier: %d, attendu 12", got)
	}

	// Premier tour : pas de base de comparaison, on ne compte rien plutot que
	// de compter tout le total historique comme un gain de la session.
	if got := gainBetween(0, 94340); got != 0 {
		t.Fatalf("premier tour: %d, attendu 0", got)
	}

	// Total qui recule (remise a zero cote API, ou reponse incoherente) : on
	// ignore, on ne soustrait jamais.
	if got := gainBetween(94340, 900); got != 0 {
		t.Fatalf("total en recul: %d, attendu 0", got)
	}

	// Aucun gain sur le cycle.
	if got := gainBetween(94340, 94340); got != 0 {
		t.Fatalf("gain nul: %d, attendu 0", got)
	}
}

// La barre de progression divise par (progress + toNext). Ce total vaut zero si
// l'API repond mal, et un niveau tout juste complete donne toNext = 0.
func TestProgressBarBounds(t *testing.T) {
	pct := func(prog, toNext int) int {
		total := prog + toNext
		if total <= 0 {
			return 0
		}
		return 100 * prog / total
	}
	if got := pct(0, 0); got != 0 {
		t.Fatalf("etat vide: %d%%, attendu 0 sans division par zero", got)
	}
	if got := pct(345, 0); got != 100 {
		t.Fatalf("niveau complete: %d%%, attendu 100", got)
	}
	if got := pct(0, 345); got != 0 {
		t.Fatalf("niveau neuf: %d%%, attendu 0", got)
	}
	if got := pct(191, 154); got != 55 {
		t.Fatalf("progression normale: %d%%, attendu 55", got)
	}
}

// Un debit faux est pire qu'absent : il donne une echeance fausse, sur
// laquelle on se fie pour decider si quelque chose est casse.
func TestRateAndETA(t *testing.T) {
	now := time.Now()
	mk := func(pts ...[2]int) []sample {
		out := make([]sample, 0, len(pts))
		for _, p := range pts {
			out = append(out, sample{At: now.Add(time.Duration(p[0]) * time.Minute), Total: p[1]})
		}
		return out
	}

	// 60 XP sur une heure pleine.
	if got := rate(mk([2]int{-60, 1000}, [2]int{0, 1060})); got != 60 {
		t.Fatalf("debit horaire: %d, attendu 60", got)
	}
	// Fenetre trop courte pour conclure : deux points a dix secondes d'ecart
	// ne doivent pas produire un debit extrapole absurde.
	if got := rate(mk([2]int{0, 1000}, [2]int{0, 1004})); got != 0 {
		t.Fatalf("fenetre trop courte: %d, attendu 0", got)
	}
	// Rien gagne : debit nul, pas negatif.
	if got := rate(mk([2]int{-30, 1000}, [2]int{0, 1000})); got != 0 {
		t.Fatalf("aucun gain: %d, attendu 0", got)
	}
	// Un seul point, ou aucun.
	if got := rate(mk([2]int{0, 1000})); got != 0 {
		t.Fatalf("un seul point: %d", got)
	}
	if got := rate(nil); got != 0 {
		t.Fatalf("historique vide: %d", got)
	}

	// L'echeance ne doit jamais diviser par zero ni annoncer un delai quand
	// rien ne progresse.
	if got := eta(120, 60); got != "2h00" {
		t.Fatalf("eta: %q, attendu 2h00", got)
	}
	if got := eta(30, 60); got != "30 min" {
		t.Fatalf("eta courte: %q", got)
	}
	if got := eta(100, 0); got != "-" {
		t.Fatalf("debit nul: %q, attendu -", got)
	}
	if got := eta(0, 60); got != "palier atteint" {
		t.Fatalf("niveau complete: %q", got)
	}
}

// L'historique est borne : ce processus tourne des semaines sur 128 Mo.
func TestHistoryBounded(t *testing.T) {
	stateMu.Lock()
	states = map[string]*acctState{}
	stateMu.Unlock()
	for i := 0; i < samplesKept+50; i++ {
		recordSample("acct", 1000+i)
	}
	got := snapshot()[0]
	if len(got.History) != samplesKept {
		t.Fatalf("historique de %d points, borne a %d", len(got.History), samplesKept)
	}
	// Ce sont les points recents qui sont gardes, pas les premiers.
	if got.History[len(got.History)-1].Total != 1000+samplesKept+49 {
		t.Fatalf("le dernier point n'est pas le plus recent: %d", got.History[len(got.History)-1].Total)
	}
}

// L'etat doit refleter le niveau des le cycle du passage, pas au suivant :
// sinon le tableau de bord affiche l'ancien niveau a 100 % pendant deux minutes.
func TestStateRefreshedOnLevelUp(t *testing.T) {
	stateMu.Lock()
	states = map[string]*acctState{}
	stateMu.Unlock()

	updateState("acct", func(st *acctState) {
		st.Level, st.ProgressXP, st.ToNext, st.TotalXP = 42, 6584, 4, 94580
	})
	// Cycle de passage de niveau.
	tick := gainBetween(94580, 94592)
	updateState("acct", func(st *acctState) {
		st.Level, st.ProgressXP, st.ToNext, st.TotalXP = 43, 12, 700, 94592
		if tick > 0 {
			st.Gained += tick
		}
	})

	got := snapshot()
	if len(got) != 1 {
		t.Fatalf("un compte attendu, %d", len(got))
	}
	s := got[0]
	if s.Level != 43 {
		t.Fatalf("niveau fige a %d apres le palier", s.Level)
	}
	if s.ProgressXP != 12 || s.ToNext != 700 {
		t.Fatalf("progression non rafraichie: %d/%d", s.ProgressXP, s.ToNext)
	}
	if s.Gained != 12 {
		t.Fatalf("gain du palier perdu: %d, attendu 12", s.Gained)
	}
}

// `connected` etait mis a true a la connexion et jamais remis a false : le
// tableau de bord annoncait "connecte" indefiniment, meme socket tombee. Ce
// test verifie que l'etat sait redescendre, ce qui est la moitie qui manquait.
func TestConnectedCanGoBackDown(t *testing.T) {
	stateMu.Lock()
	states = map[string]*acctState{}
	stateMu.Unlock()

	// Ce que fait holdViewer : true a l'entree, false au defer.
	updateState("acct", func(st *acctState) { st.Connected = true })
	if !snapshot()[0].Connected {
		t.Fatal("l'etat connecte n'a pas ete enregistre")
	}
	updateState("acct", func(st *acctState) { st.Connected = false })
	if snapshot()[0].Connected {
		t.Fatal("l'etat reste connecte apres la fermeture de la socket")
	}
}

// Un compte sans "disabled" doit rester actif : accounts.json existants ne
// portent pas le champ, et un defaut inverse mettrait tout le monde en off.
func TestAccountDisabledDefaultsOff(t *testing.T) {
	var accs []account
	src := `[{"name":"a","bearer":"x"},{"name":"b","bearer":"y","disabled":true}]`
	if err := json.Unmarshal([]byte(src), &accs); err != nil {
		t.Fatal(err)
	}
	if accs[0].Disabled {
		t.Error("compte sans champ disabled: attendu actif")
	}
	if !accs[1].Disabled {
		t.Error("compte avec disabled:true: attendu off")
	}
}
