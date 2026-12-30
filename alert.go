package main

// Surveillance du resultat nul.
//
// Ce daemon a tourne deux mois en creditant zero XP, en le loguant lui-meme a
// chaque cycle (`+0 XP`), sans que personne le voie. Le tableau de bord ne
// corrige pas ca : il faut aller le regarder, et on ne va regarder que quand on
// soupconne deja un probleme.
//
// Donc la machine surveille son propre resultat nul et pousse. Deux conditions,
// ce sont les deux facons dont ce daemon s'arrete en silence :
//   - le bearer est refuse (expire), tout s'arrete et rien ne le dit ;
//   - rien ne monte depuis longtemps alors qu'on se croit en train de farmer.
//
// Front montant uniquement, plus une notification de retour a la normale. Une
// alerte qui se repete devient du bruit, et du bruit ignore est exactement le
// point de depart de cette histoire.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// L'XP arrive par paliers de 4 toutes les ~4 min. Trente minutes sans rien
	// est bien au-dela du jeu normal, y compris un cycle rate ou deux, et reste
	// assez court pour agir le jour meme.
	stallAfter = 30 * time.Minute
	alertEvery = 5 * time.Minute
)

// alertURL est un point d'arrivee qui accepte un POST JSON {"text": "..."}.
// Une URL d'API Telegram sendMessage avec chat_id en query marche telle quelle,
// sans code specifique a Telegram ici. Il est lu dans l'environnement et jamais
// dans un fichier suivi par git : cette URL porte un jeton.
func alertURL() string { return strings.TrimSpace(os.Getenv("CLAWD_ALERT_URL")) }

func postAlert(text string) {
	u := alertURL()
	if u == "" {
		return
	}
	body, err := json.Marshal(map[string]string{"text": "clawd: " + text})
	if err != nil {
		return
	}
	// Client dedie et timeout court : une alerte qui bloque le watchdog
	// empecherait les alertes suivantes, cad exactement l'inverse du but.
	c := &http.Client{Timeout: 15 * time.Second}
	resp, err := c.Post(u, "application/json", bytes.NewReader(body))
	if err != nil {
		// *url.Error recopie l'URL, donc le jeton : on ne logue que la cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		log.Printf("[alerte] envoi echoue: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		// L'echec est logue et non silencieux : un canal d'alerte casse qui se
		// tait est le meme piege un cran plus haut.
		log.Printf("[alerte] point d'arrivee HTTP %d", resp.StatusCode)
	}
}

// alertState suit ce qui a deja ete signale, par compte, pour ne pas repeter.
type alertState struct {
	stalled bool
	noLogin bool
}

// decideAlerts est la decision seule, sans horloge ni reseau, parce que c'est
// la partie qui peut etre fausse : un front mal detecte donne soit du spam,
// soit un silence qui ressemble a "tout va bien". Elle mute s et rend les
// messages a envoyer. `started` sert de repli quand aucun XP n'est encore tombe.
func decideAlerts(st acctState, s *alertState, now, started time.Time) []string {
	var out []string

	if st.NeedsLogin != s.noLogin {
		s.noLogin = st.NeedsLogin
		if st.NeedsLogin {
			out = append(out, fmt.Sprintf("%s : bearer refuse, re-login PC requis. Rien ne monte tant que ce n'est pas fait.", st.Name))
		} else {
			out = append(out, fmt.Sprintf("%s : bearer de nouveau accepte.", st.Name))
		}
	}

	// Un compte qui vient de demarrer n'a pas encore de LastXP : on compte
	// alors depuis le lancement, sinon un demarrage qui n'a jamais rien credite
	// ne declenche jamais rien, ce qui est precisement le cas a attraper.
	since := st.LastXP
	if since.IsZero() {
		since = started
	}
	stalled := now.Sub(since) > stallAfter

	// NeedsLogin a deja son alerte, plus precise : on ne signale pas deux fois
	// la meme panne. Mais l'etat est quand meme suivi, sinon la sortie du mode
	// re-login enverrait un "l'XP remonte" qui n'a jamais ete annonce arrete.
	if stalled != s.stalled {
		s.stalled = stalled
		if st.NeedsLogin {
			return out
		}
		if stalled {
			out = append(out, fmt.Sprintf("%s : aucun XP depuis %s (L%d, chaine %q, connecte=%v). Le farming a l'air arrete.",
				st.Name, now.Sub(since).Round(time.Minute), st.Level, st.Channel, st.Connected))
		} else {
			out = append(out, fmt.Sprintf("%s : l'XP remonte (L%d, %d XP/h).", st.Name, st.Level, st.XPPerHour))
		}
	}
	return out
}

// watchStalls tourne tant que le daemon vit. Il ne lit que l'instantane public,
// donc il ne peut pas fausser ce qu'il mesure.
func watchStalls() {
	seen := map[string]*alertState{}
	if alertURL() == "" {
		log.Printf("[alerte] CLAWD_ALERT_URL non defini, surveillance silencieuse (le tableau de bord reste la)")
	}
	for {
		time.Sleep(alertEvery)
		for _, st := range snapshot() {
			s, ok := seen[st.Name]
			if !ok {
				s = &alertState{}
				seen[st.Name] = s
			}
			for _, msg := range decideAlerts(st, s, time.Now(), startedAt) {
				log.Printf("[alerte] %s", msg)
				postAlert(msg)
			}
		}
	}
}
