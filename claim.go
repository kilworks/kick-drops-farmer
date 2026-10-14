package main

// Reclamation de la recompense quotidienne (gamification challenges).
//
//	GET  web.kick.com/api/v1/gamification/challenges         -> liste, status "claimable"
//	POST web.kick.com/api/v1/gamification/challenges/{id}/claim
//
// Meme client TLS (Chrome_146) que le reste : passe la protection Cloudflare la
// ou un curl depuis le PC se fait jeter (cf_clearance lie au couple IP+UA+TLS).
// Idempotent : une fois reclame le status change, le POST n'est plus emis.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	http "github.com/bogdanfinn/fhttp"
)

// La recompense se debloque apres 60 min de watch_time et se reset a 00:00 UTC.
// Un tick regulier attrape la fenetre des que le watchtime est atteint. Pas de
// suivi "deja fait aujourd'hui" : le status renvoye par l'API fait foi.
const claimCheckInterval = 30 * time.Minute

// winner : l'item gagne, renvoye par l'API des que status=="claimed", aussi bien
// dans le GET challenges que (a priori) dans la reponse du POST claim. La rareté
// est un champ direct, pas a deduire du nom de fichier.
type winner struct {
	ID      string `json:"id"`
	CardURL string `json:"card_url"`
	Rarity  string `json:"rarity"`
}

type challenge struct {
	ID         string  `json:"id"`
	Status     string  `json:"status"`
	Recurrence string  `json:"recurrence"`
	Winner     *winner `json:"winner"`
}

// claimLedgerPath : journal append-only a cote de accounts.json.
func claimLedgerPath() string {
	return filepath.Join(filepath.Dir(accountsPath()), "claims.jsonl")
}

type claimRecord struct {
	Date      string `json:"date"`
	Account   string `json:"account"`
	Challenge string `json:"challenge"`
	ItemID    string `json:"item_id"`
	CardURL   string `json:"card_url"`
	Rarity    string `json:"rarity"`
}

// alreadyLogged evite les doublons de journal pour un meme (date, compte, challenge).
func alreadyLogged(date, account, challenge string) bool {
	b, err := os.ReadFile(claimLedgerPath())
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" {
			continue
		}
		var r claimRecord
		if json.Unmarshal([]byte(line), &r) == nil &&
			r.Date == date && r.Account == account && r.Challenge == challenge {
			return true
		}
	}
	return false
}

func appendLedger(rec claimRecord) {
	if alreadyLogged(rec.Date, rec.Account, rec.Challenge) {
		return
	}
	f, err := os.OpenFile(claimLedgerPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(rec)
	f.Write(append(b, '\n'))
}

func (a *acctRunner) listChallenges() ([]challenge, int, []byte) {
	code, body := a.do(http.MethodGet,
		"https://web.kick.com/api/v1/gamification/challenges", "",
		map[string]string{"x-app-platform": "web"})
	if code != 200 {
		return nil, code, body
	}
	var r struct {
		Data []challenge `json:"data"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil, code, body
	}
	return r.Data, code, body
}

func (a *acctRunner) logWinner(c challenge) {
	if c.Winner == nil {
		return
	}
	appendLedger(claimRecord{
		Date:    time.Now().UTC().Format("2006-01-02"),
		Account: a.name, Challenge: c.ID,
		ItemID: c.Winner.ID, CardURL: c.Winner.CardURL, Rarity: c.Winner.Rarity,
	})
}

// claimReady claim toute recompense "claimable" et journalise le gain. Idempotent :
// une fois "claimed", on ne re-POST pas, on relit juste le winner (utile si un
// autre canal a deja claim).
func (a *acctRunner) claimReady() {
	chs, code, _ := a.listChallenges()
	if code == 401 || code == 403 {
		return // bearer mort/session perime : deja signale par le flux XP
	}
	if code != 200 {
		a.logf("claim: liste challenges HTTP %d", code)
		return
	}
	claimed := false
	for _, c := range chs {
		if c.Status == "claimed" {
			a.logWinner(c) // deja gagne (par nous ou ailleurs) : on journalise
			continue
		}
		if c.Status != "claimable" {
			continue
		}
		cc, _ := a.do(http.MethodPost,
			"https://web.kick.com/api/v1/gamification/challenges/"+c.ID+"/claim", "",
			map[string]string{"x-app-platform": "web"})
		if cc != 200 {
			a.logf("claim %s HTTP %d", c.ID, cc)
			continue
		}
		claimed = true
	}
	if !claimed {
		return
	}
	// relit pour recuperer le winner attribue par le serveur.
	chs2, code2, _ := a.listChallenges()
	if code2 != 200 {
		return
	}
	for _, c := range chs2 {
		if c.Status == "claimed" && c.Winner != nil {
			a.logWinner(c)
			a.logf("recompense %s reclamee: %s (%s)", c.Recurrence, c.Winner.Rarity, c.Winner.ID)
		}
	}
}

// claimLoop verifie tout de suite puis a intervalle fixe.
func (a *acctRunner) claimLoop() {
	a.claimReady()
	t := time.NewTicker(claimCheckInterval)
	defer t.Stop()
	for range t.C {
		a.claimReady()
	}
}

// claimOneShot : mode manuel (-claim <compte>). Dump la reponse brute pour
// verrouiller le schema du gagnant, claim si claimable, puis sort.
func claimOneShot(name string) {
	acc, ok := loadAccount(name)
	if !ok || acc.Bearer == "" {
		fmt.Printf("compte %q introuvable ou bearer vide\n", name)
		return
	}
	a := &acctRunner{name: acc.Name, bearer: acc.Bearer, cookies: acc.cookieHeader()}
	c, err := newClient(a.profile())
	if err != nil {
		fmt.Printf("client tls: %v\n", err)
		return
	}
	a.client = c
	a.warmup()

	chs, code, raw := a.listChallenges()
	fmt.Printf("== challenges HTTP %d ==\n%s\n", code, string(raw))
	if code != 200 {
		return
	}
	for _, ch := range chs {
		fmt.Printf("challenge %s status=%s recurrence=%s\n", ch.ID, ch.Status, ch.Recurrence)
		if ch.Status == "claimed" {
			a.logWinner(ch)
			if ch.Winner != nil {
				fmt.Printf(">> deja claim: rarity=%s item=%s\n", ch.Winner.Rarity, ch.Winner.CardURL)
			}
			continue
		}
		if ch.Status != "claimable" {
			continue
		}
		cc, cbody := a.do(http.MethodPost,
			"https://web.kick.com/api/v1/gamification/challenges/"+ch.ID+"/claim", "",
			map[string]string{"x-app-platform": "web"})
		fmt.Printf("== claim HTTP %d ==\n%s\n", cc, string(cbody))
	}
	// relit pour le winner attribue.
	chs2, _, _ := a.listChallenges()
	for _, c := range chs2 {
		if c.Status == "claimed" && c.Winner != nil {
			a.logWinner(c)
			fmt.Printf(">> journalise %s: rarity=%s item=%s\n", c.ID, c.Winner.Rarity, c.Winner.CardURL)
		}
	}
}
