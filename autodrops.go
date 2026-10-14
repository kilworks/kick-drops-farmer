package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Mode auto_drops : les cibles ne sont plus ecrites a la main dans
// accounts.json, clawd les deduit des campagnes Kick en cours et de la
// progression du compte, et les recalcule toutes les autoEvery, ou des que
// les preferences (priorite, refus) changent.
const autoEvery = 10 * time.Minute

// ponytail: plafond de chaines par campagne, chaque slug coute un GET par
// recherche (DEDsafio en liste 106). Passer par les lives de la categorie si
// une campagne a liste longue doit etre farmee en entier.
const autoMaxChannels = 20

// prefsFile : priorite et refus par compte, ecrits par clawd-ui.ps1 via
// POST /api/prefs. Separe d'accounts.json pour ne jamais reecrire les cookies.
const prefsFile = "drops-prefs.json"

type dropCampaign struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Status   string    `json:"status"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
	Category struct {
		ID int `json:"id"`
	} `json:"category"`
	Channels []struct {
		Slug string `json:"slug"`
	} `json:"channels"`
	Rewards []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Required   int    `json:"required_units"`
		CategoryID int    `json:"category_id"`
	} `json:"rewards"`
}

// dropProgress : minutes regardees et recompenses deja reclamees d'une campagne.
type dropProgress struct {
	Units   int
	Claimed map[string]bool
}

type autoTarget struct {
	target // target.Name = nom de la campagne
	Reward string
	Left   int // minutes avant la prochaine recompense
}

// dropPrefs : choix de l'utilisateur. Les deux listes comparent un morceau du
// nom de campagne, sans casse ; clawd-ui.ps1 y ecrit les noms complets.
type dropPrefs struct {
	Priority []string `json:"priority"`
	Exclude  []string `json:"exclude"`
}

// campRow : une campagne active telle que l'ecran la montre, ciblee ou non.
type campRow struct {
	Name     string    `json:"name"`
	Reward   string    `json:"reward"`
	Units    int       `json:"units"`
	Required int       `json:"required"`
	Left     int       `json:"left"`
	EndsAt   time.Time `json:"ends_at"`
	// State : "cible" (farmee), "refusee", "terminee" (tout reclame),
	// "hors delai" (prochaine recompense impossible avant la fin).
	State    string `json:"state"`
	Rank     int    `json:"rank"`     // indice dans les cibles, -1 sinon
	Priority int    `json:"priority"` // indice dans la priorite, -1 sinon
}

func matchIndex(list []string, name string) int {
	for i, p := range list {
		if p != "" && strings.Contains(strings.ToLower(name), strings.ToLower(p)) {
			return i
		}
	}
	return -1
}

// buildAutoPlan garde comme cibles les campagnes actives, non refusees, qui ont
// encore une recompense non reclamee et atteignable avant la fin. Ordre : la
// priorite (dans son ordre), puis la plus proche. rows decrit toutes les
// campagnes actives, cibles d'abord, pour l'ecran.
// ponytail: tri par minutes restantes ; une campagne longue qui expire bientot
// peut passer derriere, trier par marge (fin - restant) si ca arrive.
func buildAutoPlan(camps []dropCampaign, prog map[string]dropProgress, now time.Time, prefs dropPrefs) ([]autoTarget, []campRow) {
	var out []autoTarget
	var rows []campRow
	for _, c := range camps {
		if c.Status != "active" || now.Before(c.StartsAt) || !now.Before(c.EndsAt) {
			continue
		}
		p := prog[c.ID]
		row := campRow{Name: c.Name, Units: p.Units, EndsAt: c.EndsAt, Rank: -1, Priority: matchIndex(prefs.Priority, c.Name)}
		for _, w := range c.Rewards {
			if !p.Claimed[w.ID] && (row.Required == 0 || w.Required < row.Required) {
				row.Required, row.Reward = w.Required, w.Name
			}
		}
		if row.Required == 0 {
			row.State = "terminee"
			if n := len(c.Rewards); n > 0 {
				row.Reward, row.Required = c.Rewards[n-1].Name, c.Rewards[n-1].Required
			}
			rows = append(rows, row)
			continue
		}
		row.Left = max(0, row.Required-p.Units) // 0 = atteint, pollDrops reclame
		switch {
		case matchIndex(prefs.Exclude, c.Name) >= 0:
			row.State = "refusee"
		case float64(row.Left) > c.EndsAt.Sub(now).Minutes():
			row.State = "hors delai"
		default:
			row.State = "cible"
			cat := c.Category.ID
			if cat == 0 && len(c.Rewards) > 0 {
				cat = c.Rewards[0].CategoryID
			}
			var slugs []string
			for _, ch := range c.Channels {
				if ch.Slug != "" && len(slugs) < autoMaxChannels {
					slugs = append(slugs, ch.Slug)
				}
			}
			out = append(out, autoTarget{target{Name: c.Name, Channels: slugs, CategoryID: cat}, row.Reward, row.Left})
		}
		rows = append(rows, row)
	}
	rank := func(name string) int {
		if i := matchIndex(prefs.Priority, name); i >= 0 {
			return i
		}
		return len(prefs.Priority)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := rank(out[i].Name), rank(out[j].Name); ri != rj {
			return ri < rj
		}
		return out[i].Left < out[j].Left
	})
	pos := map[string]int{}
	for i, t := range out {
		pos[t.Name] = i
	}
	for i := range rows {
		if r, ok := pos[rows[i].Name]; ok {
			rows[i].Rank = r
		}
	}
	// Cibles dans l'ordre de visionnage, puis le reste par fin la plus proche.
	sort.SliceStable(rows, func(i, j int) bool {
		ri, rj := rows[i].Rank, rows[j].Rank
		if (ri >= 0) != (rj >= 0) {
			return ri >= 0
		}
		if ri >= 0 {
			return ri < rj
		}
		return rows[i].EndsAt.Before(rows[j].EndsAt)
	})
	return out, rows
}

// fetchAutoPlan lit les campagnes (publiques) et la progression du compte.
func (a *acctRunner) fetchAutoPlan(prefs dropPrefs) ([]autoTarget, []campRow, bool) {
	code, body := a.do(http.MethodGet, "https://web.kick.com/api/v1/drops/campaigns", "", nil)
	var camps struct {
		Data []dropCampaign `json:"data"`
	}
	if code != 200 || json.Unmarshal(body, &camps) != nil {
		a.logf("drops auto: campagnes HTTP %d", code)
		return nil, nil, false
	}
	code, body = a.do(http.MethodGet, "https://web.kick.com/api/v1/drops/progress", "", nil)
	var pr struct {
		Data []struct {
			ID      string `json:"id"`
			Units   int    `json:"progress_units"`
			Rewards []struct {
				ID      string `json:"id"`
				Claimed bool   `json:"claimed"`
			} `json:"rewards"`
		} `json:"data"`
	}
	if code != 200 || json.Unmarshal(body, &pr) != nil {
		a.logf("drops auto: progression HTTP %d", code)
		return nil, nil, false
	}
	prog := map[string]dropProgress{}
	for _, c := range pr.Data {
		p := dropProgress{Units: c.Units, Claimed: map[string]bool{}}
		for _, w := range c.Rewards {
			p.Claimed[w.ID] = w.Claimed
		}
		prog[c.ID] = p
	}
	ts, rows := buildAutoPlan(camps.Data, prog, time.Now(), prefs)
	return ts, rows, true
}

var (
	liveRunners  sync.Map // nom -> *acctRunner, pour recalculer apres /api/prefs
	prefsMu      sync.Mutex
	prefsChanged atomic.Int64 // UnixNano de la derniere ecriture via l'API
)

// prefsPath : a cote d'accounts.json, quel que soit le dossier de lancement.
func prefsPath() string { return filepath.Join(filepath.Dir(accountsPath()), prefsFile) }

func loadAllPrefs() map[string]dropPrefs {
	m := map[string]dropPrefs{}
	if data, err := os.ReadFile(prefsPath()); err == nil {
		json.Unmarshal(data, &m)
	}
	return m
}

// prefsFor : drops-prefs.json si le compte y figure, sinon drops_priority
// d'accounts.json (config d'avant l'ecran).
func (a *acctRunner) prefsFor() dropPrefs {
	prefsMu.Lock()
	p, ok := loadAllPrefs()[a.name]
	prefsMu.Unlock()
	if !ok {
		p.Priority = a.priority
	}
	return p
}

// handlePrefs : POST {"account","priority","exclude"} remplace les choix du
// compte. ponytail: pas d'auth, le tableau de bord est deja ouvert au LAN ;
// ajouter un jeton si clawd est expose hors du reseau local.
func handlePrefs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST attendu", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		Account string `json:"account"`
		dropPrefs
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || in.Account == "" {
		http.Error(w, "corps invalide", http.StatusBadRequest)
		return
	}
	prefsMu.Lock()
	m := loadAllPrefs()
	m[in.Account] = in.dropPrefs
	data, _ := json.MarshalIndent(m, "", "  ")
	err := os.WriteFile(prefsPath()+".tmp", data, 0o600)
	if err == nil {
		err = os.Rename(prefsPath()+".tmp", prefsPath())
	}
	prefsMu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	prefsChanged.Store(time.Now().UnixNano())
	// Recalcul tout de suite pour que l'ecran voie le nouvel ordre ; la chaine
	// regardee bascule au controle suivant de la boucle (5 min au plus).
	if r, ok := liveRunners.Load(in.Account); ok {
		go r.(*acctRunner).currentTargets()
	}
	log.Printf("[%s] drops auto: preferences -> priorite %q, refus %q", in.Account, in.Priority, in.Exclude)
	w.WriteHeader(http.StatusNoContent)
}

// currentTargets renvoie les cibles du moment : celles d'accounts.json, ou en
// mode auto la liste recalculee au plus toutes les autoEvery (tout de suite
// apres un changement de preferences). Appelee par la boucle de visionnage et
// par holdPusher, d'ou le verrou.
func (a *acctRunner) currentTargets() []target {
	if !a.auto {
		return a.targets
	}
	a.autoMu.Lock()
	defer a.autoMu.Unlock()
	if time.Since(a.autoAt) >= autoEvery || a.autoAt.UnixNano() < prefsChanged.Load() {
		a.autoAt = time.Now()
		if ts, rows, ok := a.fetchAutoPlan(a.prefsFor()); ok {
			var desc []string
			a.autoTargets = a.autoTargets[:0]
			for _, t := range ts {
				a.autoTargets = append(a.autoTargets, t.target)
				desc = append(desc, fmt.Sprintf("%s / %s (%d min)", t.Name, t.Reward, t.Left))
			}
			updateState(a.name, func(st *acctState) { st.Campaigns = rows })
			if s := strings.Join(desc, " ; "); s != a.autoDesc {
				a.autoDesc = s
				a.logf("drops auto: %d campagnes : %s", len(ts), s)
			}
		}
	}
	return append([]target(nil), a.autoTargets...)
}

func hasTarget(ts []target, name string) bool {
	for _, t := range ts {
		if t.Name == name {
			return true
		}
	}
	return false
}

// dropMode : le compte farme des drops (cibles fixes ou auto) plutot que l'XP seule.
func (a *acctRunner) dropMode() bool { return a.auto || len(a.targets) > 0 }
