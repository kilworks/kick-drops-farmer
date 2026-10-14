package main

// Attribution : est-ce que l'XP monte PARCE QUE ce programme tourne.
//
// C'est l'erreur la plus chere de ce parc, et la seule dont la correction
// avait ete ecrite sans jamais etre construite. Pendant deux mois le farmer a
// ete cru fonctionnel parce que l'XP montait. L'XP montait pour une seconde
// raison, non controlee. La croyance a ete confirmee en continu, par des
// mesures reelles, et elle etait fausse.
//
// Verifier repond a "est-ce vrai". La question a laquelle cela ne repond pas
// est "est-ce vrai A CAUSE DE MOI", et celle-la demande une fenetre ou rien
// d'autre ne peut bouger le chiffre.
//
// Le reflexe evident est de sacrifier un compte temoin auquel le farmer ne
// touche jamais. Cela coute un compte, et personne ne le maintiendra. La
// fenetre existe deja, gratuitement : les periodes ou clawd ne tourne pas.
// Chaque redemarrage, chaque coupure, chaque deploiement en fournit une. Il
// suffit de noter l'XP en partant et de la relire en arrivant.
//
// Une hausse pendant l'arret ne dit pas que le farmer est inutile. Elle dit
// que l'attribution n'est pas exclusive, donc qu'aucune hausse observee
// pendant la marche ne prouve quoi que ce soit. C'est exactement l'information
// qui manquait pendant deux mois.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// seenXP est ce que le processus precedent a vu en dernier, par compte.
type seenXP struct {
	TotalXP int       `json:"total_xp"`
	At      time.Time `json:"at"`
}

func attributionPath() string {
	if p := os.Getenv("CLAWD_ATTRIBUTION"); p != "" {
		return p
	}
	return filepath.Join(filepath.Dir(accountsPath()), "attribution.json")
}

func loadSeen(path string) map[string]seenXP {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m map[string]seenXP
	if json.Unmarshal(b, &m) != nil {
		// Un fichier illisible n'est pas un fichier vide. On rend nil, et
		// l'appelant traite nil comme "pas de mesure precedente" plutot que
		// comme "l'XP n'a pas bouge", qui serait un faux negatif silencieux.
		return nil
	}
	return m
}

func saveSeen(path string, m map[string]seenXP) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	// Rename atomique : une coupure de courant pendant l'ecriture laisse
	// l'ancien fichier intact plutot qu'un JSON tronque, qui se relirait comme
	// "aucune mesure precedente" et effacerait la fenetre en silence.
	return os.Rename(tmp, path)
}

var (
	seenMu   sync.Mutex
	seenLast = map[string]seenXP{}
)

// noteSeen enregistre le total courant. Appele a chaque releve reussi, parce
// que l'arret dont on veut mesurer la fenetre est rarement propre : coupure de
// courant, OOM, carte debranchee. Un enregistrement seulement a la sortie ne
// couvrirait que les arrets polis, c'est-a-dire pas ceux qui arrivent.
func noteSeen(name string, total int) {
	seenMu.Lock()
	seenLast[name] = seenXP{TotalXP: total, At: time.Now()}
	snapshot := make(map[string]seenXP, len(seenLast))
	for k, v := range seenLast {
		snapshot[k] = v
	}
	seenMu.Unlock()
	if err := saveSeen(attributionPath(), snapshot); err != nil {
		// Une sonde ne doit pas pouvoir tuer ce qu'elle observe : on le dit et
		// on continue de farmer.
		log.Printf("[%s] attribution: ecriture impossible: %v", name, err)
	}
}

// checkAttribution lit l'XP de chaque compte AVANT le premier evenement envoye,
// et la compare a ce que le processus precedent avait vu en partant.
//
// C'est le seul moment ou la mesure a un sens : une fois la boucle lancee, ce
// programme redevient une cause parmi d'autres et plus rien ne distingue son
// effet de celui des autres.
func checkAttribution(runners []*acctRunner) {
	previous := loadSeen(attributionPath())
	now := time.Now()
	for _, r := range runners {
		// `do()` deferencait a.client sans le construire : le client TLS est
		// monte au debut de run(), et cette mesure a lieu AVANT run(). Le
		// premier demarrage sur la carte a donc panique sur un nil et emporte
		// le daemon. Une sonde qui tue ce qu'elle observe est pire que pas de
		// sonde : on la monte ici, et un echec de montage fait sauter le
		// compte, pas le programme.
		if r.client == nil {
			c, err := newClient(r.profile())
			if err != nil {
				log.Printf("[%s] attribution non mesurable: client tls: %v", r.name, err)
				continue
			}
			r.client = c
		}
		_, _, _, total, ok, authDead := r.getLevel()
		if !ok {
			// Pas de mesure : surtout ne pas ecrire "exclusif".
			log.Printf("[%s] attribution non mesurable au demarrage (authDead=%v)",
				r.name, authDead)
			continue
		}
		log.Print(compareSeen(r.name, previous, now, total))
		noteSeen(r.name, total)
	}
}

// verdict decrit ce qui s'est passe pendant l'arret pour un compte.
type verdict struct {
	Name     string
	Gap      time.Duration
	Gained   int
	Exclusif bool // true quand rien n'a bouge pendant l'arret
	Known    bool // false quand il n'y a rien a comparer

	// Incoherent separe "je n'ai jamais mesure" de "ma mesure ne tient pas
	// debout". Les deux rendent Known=false et les confondre effacerait le
	// second, qui est le plus interessant des deux : un cumul monotone qui
	// baisse veut dire qu'on interroge autre chose que ce qu'on croit. Ce
	// champ existe parce que sans lui les deux cas produisaient la meme
	// phrase, et le test l'a vu avant qu'il ne parte sur la carte.
	Incoherent bool
}

func (v verdict) String() string {
	if v.Incoherent {
		return fmt.Sprintf("[%s] attribution non mesurable: le total cumule a BAISSE "+
			"de %d en %s, ce n'est pas le meme compte ou pas la meme reponse",
			v.Name, -v.Gained, v.Gap.Round(time.Minute))
	}
	if !v.Known {
		return fmt.Sprintf("[%s] attribution: premiere mesure, rien a comparer", v.Name)
	}
	if v.Exclusif {
		return fmt.Sprintf("[%s] attribution exclusive: +0 XP pendant %s d'arret",
			v.Name, v.Gap.Round(time.Minute))
	}
	return fmt.Sprintf("[%s] ATTRIBUTION NON EXCLUSIVE: +%d XP pendant %s d'arret, "+
		"une autre cause credite ce compte", v.Name, v.Gained, v.Gap.Round(time.Minute))
}

// compareSeen confronte la derniere valeur connue au releve fait au demarrage.
//
// Pas de reseau, pas d'horloge implicite : tout entre par les parametres, pour
// que les quatre cas soient testables hors de la carte.
func compareSeen(name string, previous map[string]seenXP, now time.Time, total int) verdict {
	prev, ok := previous[name]
	if !ok || prev.At.IsZero() {
		return verdict{Name: name, Known: false}
	}
	gap := now.Sub(prev.At)
	gained := total - prev.TotalXP
	if gained < 0 {
		// L'XP cumule est monotone cote serveur. Une baisse veut dire qu'on ne
		// compare pas ce qu'on croit : compte renomme, reponse d'un autre
		// profil, remise a zero. Ne rien conclure vaut mieux que conclure.
		return verdict{Name: name, Gap: gap, Gained: gained,
			Known: false, Incoherent: true}
	}
	return verdict{Name: name, Gap: gap, Gained: gained,
		Exclusif: gained == 0, Known: true}
}
