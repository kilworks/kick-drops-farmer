package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// Une decision correcte qui n'arrive nulle part ne vaut rien, et un canal
// d'alerte casse se manifeste par du silence, cad exactement ce qu'on ne
// remarque pas. On envoie donc pour de vrai, contre un serveur local.
func TestPostAlertReachesEndpoint(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type %q, attendu application/json", ct)
		}
		b, _ := io.ReadAll(r.Body)
		var payload map[string]string
		if err := json.Unmarshal(b, &payload); err != nil {
			t.Errorf("corps illisible en JSON: %v (%s)", err, b)
		}
		got <- payload["text"]
	}))
	defer srv.Close()

	t.Setenv("CLAWD_ALERT_URL", srv.URL)
	postAlert("A : aucun XP depuis 45m0s")

	select {
	case txt := <-got:
		// Le prefixe compte : l'alerte arrive dans un fil partage avec d'autres
		// services, elle doit dire de qui elle vient.
		if !strings.HasPrefix(txt, "clawd: ") {
			t.Fatalf("message non prefixe: %q", txt)
		}
		if !strings.Contains(txt, "aucun XP") {
			t.Fatalf("message tronque: %q", txt)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("aucune requete recue")
	}
}

// L'URL d'alerte porte un jeton : une panne reseau ne doit pas l'ecrire dans le journal.
func TestPostAlertFailureHidesToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL + "/botSECRET/sendMessage"
	srv.Close()
	t.Setenv("CLAWD_ALERT_URL", u)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	postAlert("rien")
	if out := buf.String(); !strings.Contains(out, "envoi echoue: ") || strings.Contains(out, "SECRET") {
		t.Fatalf("journal inattendu: %q", out)
	}
}

// Sans URL configuree, l'envoi ne doit ni paniquer ni bloquer : c'est le mode
// par defaut sur la carte tant que l'operateur n'a pas fourni de point d'arrivee.
func TestPostAlertNoURLIsHarmless(t *testing.T) {
	t.Setenv("CLAWD_ALERT_URL", "")
	done := make(chan struct{})
	go func() { postAlert("rien"); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("postAlert a bloque sans URL")
	}
}

// Le mode d'echec de cette alerte n'est pas de planter, c'est de se taire quand
// il faut parler, ou de parler tout le temps jusqu'a etre ignoree. Les deux se
// testent au meme endroit.
func TestAlertEdgeTriggered(t *testing.T) {
	now := time.Now()
	started := now.Add(-2 * time.Hour)
	s := &alertState{}
	farming := acctState{Name: "A", Level: 11, LastXP: now.Add(-2 * time.Minute)}

	if got := decideAlerts(farming, s, now, started); len(got) != 0 {
		t.Fatalf("compte sain: %d message(s), attendu 0: %v", len(got), got)
	}

	// L'XP s'arrete.
	stalled := farming
	stalled.LastXP = now.Add(-45 * time.Minute)
	got := decideAlerts(stalled, s, now, started)
	if len(got) != 1 || !strings.Contains(got[0], "aucun XP") {
		t.Fatalf("arret non signale: %v", got)
	}

	// Toujours arrete au cycle suivant : silence. C'est ce qui distingue une
	// alerte d'un log, et une alerte repetee finit ignoree, ce qui est le bug
	// d'origine transpose.
	if got := decideAlerts(stalled, s, now, started); len(got) != 0 {
		t.Fatalf("arret repete: %d message(s), attendu 0: %v", len(got), got)
	}

	// Reprise : une seule notification de retour a la normale.
	if got := decideAlerts(farming, s, now, started); len(got) != 1 || !strings.Contains(got[0], "remonte") {
		t.Fatalf("reprise non signalee: %v", got)
	}
	if got := decideAlerts(farming, s, now, started); len(got) != 0 {
		t.Fatalf("reprise repetee: %v", got)
	}
}

// Un bearer mort dit deja pourquoi rien ne monte. Envoyer en plus "aucun XP"
// pour la meme panne apprend a l'operateur que ces messages sont redondants.
func TestNoDoubleAlertOnDeadBearer(t *testing.T) {
	now := time.Now()
	started := now.Add(-2 * time.Hour)
	s := &alertState{}
	dead := acctState{Name: "A", NeedsLogin: true, LastXP: now.Add(-90 * time.Minute)}

	got := decideAlerts(dead, s, now, started)
	if len(got) != 1 || !strings.Contains(got[0], "re-login") {
		t.Fatalf("attendu la seule alerte re-login: %v", got)
	}
	// L'etat "arrete" a quand meme ete enregistre, donc le retour a la normale
	// n'annonce pas une reprise qui n'a jamais ete annoncee interrompue.
	if !s.stalled {
		t.Fatal("l'arret n'a pas ete suivi pendant le mode re-login")
	}
	if got := decideAlerts(dead, s, now, started); len(got) != 0 {
		t.Fatalf("bearer mort repete: %v", got)
	}
}

// Le cas qui a coute deux mois : le daemon demarre et ne credite jamais rien.
// LastXP reste a zero, donc un calcul base uniquement dessus ne declenche
// jamais, et la panne la plus grave serait la seule a passer sous le radar.
func TestNeverEarnedAnythingSinceStart(t *testing.T) {
	now := time.Now()
	started := now.Add(-45 * time.Minute)
	s := &alertState{}
	fresh := acctState{Name: "A", Level: 11, Connected: true} // LastXP zero

	got := decideAlerts(fresh, s, now, started)
	if len(got) != 1 || !strings.Contains(got[0], "aucun XP") {
		t.Fatalf("demarrage sterile non signale: %v", got)
	}

	// Et juste apres le lancement, pas d'alerte : la fenetre n'est pas ecoulee.
	s2 := &alertState{}
	if got := decideAlerts(fresh, s2, now, now.Add(-5*time.Minute)); len(got) != 0 {
		t.Fatalf("alerte prematuree au demarrage: %v", got)
	}
}
