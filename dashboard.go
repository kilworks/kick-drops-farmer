package main

// Petit tableau de bord servi par clawd lui-meme : pas de fichier a exporter,
// pas de second service a surveiller. Il montre ce qui compte vraiment, cad
// est-ce que l'XP monte, et depuis quand le dernier evenement a ete accepte.
// Un compte connecte qui ne gagne rien est exactement le piege qui a coute une
// soiree ici, donc l'ecran doit rendre ce cas visible au premier coup d'oeil.

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// samplesKept borne l'historique : 180 points a un par cycle XP de 2 min font
// six heures, ce qui suffit a voir une tendance sans faire grossir la memoire
// d'un processus qui tourne des semaines sur une carte a 128 Mo.
const samplesKept = 180

type sample struct {
	At    time.Time `json:"at"`
	Total int       `json:"total"`
}

type acctState struct {
	Name       string    `json:"name"`
	Level      int       `json:"level"`
	ProgressXP int       `json:"progress_xp"`
	ToNext     int       `json:"to_next"`
	TotalXP    int       `json:"total_xp"`
	Gained     int       `json:"gained"`
	Channel    string    `json:"channel"`
	Connected  bool      `json:"connected"`
	LastEvent  time.Time `json:"last_event"`
	LastXP     time.Time `json:"last_xp"`
	Error      string    `json:"error,omitempty"`
	// Disabled : compte present dans accounts.json mais volontairement en off.
	Disabled bool `json:"disabled"`
	// NeedsLogin est le mode d'echec le plus probable a terme : le bearer
	// expire et tout s'arrete en silence. Il merite sa propre alerte.
	NeedsLogin bool     `json:"needs_login"`
	History    []sample `json:"history"`
	// Campaigns : campagnes de drops actives (mode auto), Target celle regardee.
	Campaigns []campRow   `json:"campaigns"`
	Target    string      `json:"target"`
	Claims    []claimSeen `json:"claims"`
	// Derives, calcules a la lecture.
	XPPerHour  int    `json:"xp_per_hour"`
	ETANextLvl string `json:"eta_next_level"`
}

var (
	stateMu   sync.Mutex
	states    = map[string]*acctState{}
	startedAt = time.Now()
)

func stateOf(name string) *acctState {
	stateMu.Lock()
	defer stateMu.Unlock()
	s, ok := states[name]
	if !ok {
		s = &acctState{Name: name}
		states[name] = s
	}
	return s
}

func updateState(name string, fn func(*acctState)) {
	s := stateOf(name)
	stateMu.Lock()
	defer stateMu.Unlock()
	fn(s)
}

// recordSample ajoute un point d'historique, borne.
func recordSample(name string, total int) {
	updateState(name, func(st *acctState) {
		st.History = append(st.History, sample{At: time.Now(), Total: total})
		if len(st.History) > samplesKept {
			st.History = st.History[len(st.History)-samplesKept:]
		}
	})
}

// rate deduit un debit horaire de l'historique. Il prend le point le plus
// ancien qui laisse au moins dix minutes d'ecart : sur une fenetre plus courte
// un seul palier de 4 XP donne un debit fantaisiste.
func rate(h []sample) int {
	if len(h) < 2 {
		return 0
	}
	last := h[len(h)-1]
	for _, s := range h {
		gap := last.At.Sub(s.At)
		if gap >= 10*time.Minute {
			if d := last.Total - s.Total; d > 0 {
				return int(float64(d) / gap.Hours())
			}
			return 0
		}
	}
	// Fenetre trop courte : on extrapole sur ce qu'on a plutot que de mentir
	// avec un zero, mais seulement au-dela d'une minute.
	first := h[0]
	gap := last.At.Sub(first.At)
	if gap < time.Minute {
		return 0
	}
	if d := last.Total - first.Total; d > 0 {
		return int(float64(d) / gap.Hours())
	}
	return 0
}

// eta estime le temps restant avant le prochain niveau.
func eta(toNext, perHour int) string {
	if toNext <= 0 {
		return "palier atteint"
	}
	if perHour <= 0 {
		return "-"
	}
	mins := int(float64(toNext) / float64(perHour) * 60)
	if mins < 60 {
		return fmt.Sprintf("%d min", mins)
	}
	return fmt.Sprintf("%dh%02d", mins/60, mins%60)
}

func snapshot() []acctState {
	stateMu.Lock()
	defer stateMu.Unlock()
	out := make([]acctState, 0, len(states))
	for _, s := range states {
		c := *s
		c.History = append([]sample(nil), s.History...)
		c.XPPerHour = rate(c.History)
		c.ETANextLvl = eta(c.ToNext, c.XPPerHour)
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// board decrit la carte elle-meme : 128 Mo partages avec l'ecran, une derive
// memoire est le genre de chose qu'on veut voir avant qu'elle ne tue le farmer.
type board struct {
	MemFreeMB int     `json:"mem_free_mb"`
	Load      float64 `json:"load"`
	UptimeH   int     `json:"uptime_hours"`
}

func readBoard() board {
	var b board
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "MemAvailable:") {
				if f := strings.Fields(line); len(f) >= 2 {
					if kb, err := strconv.Atoi(f[1]); err == nil {
						b.MemFreeMB = kb / 1024
					}
				}
			}
		}
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(data)); len(f) > 0 {
			b.Load, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(data)); len(f) > 0 {
			if s, err := strconv.ParseFloat(f[0], 64); err == nil {
				b.UptimeH = int(s / 3600)
			}
		}
	}
	return b
}

// claimSeen : un claim de drop vu depuis le demarrage (les 10 derniers).
type claimSeen struct {
	At     time.Time `json:"at"`
	Reward string    `json:"reward"`
	OK     bool      `json:"ok"`
}

func recordClaim(name, reward string, ok bool) {
	updateState(name, func(st *acctState) {
		st.Claims = append(st.Claims, claimSeen{time.Now(), reward, ok})
		if len(st.Claims) > 10 {
			st.Claims = st.Claims[len(st.Claims)-10:]
		}
	})
}

// logTail garde les dernieres lignes du journal pour /api, sans le bruit
// "pusher coupee" qui revient toutes les 11 s. L'ecran n'a ainsi besoin que de
// l'API, pas d'un acces au fichier de log.
var logTail = &tailWriter{max: 80}

type tailWriter struct {
	mu    sync.Mutex
	max   int
	lines []string
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, l := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if l == "" || strings.Contains(l, "pusher coupee") {
			continue
		}
		t.lines = append(t.lines, l)
	}
	if len(t.lines) > t.max {
		t.lines = t.lines[len(t.lines)-t.max:]
	}
	return len(p), nil
}

func (t *tailWriter) snapshot() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.lines...)
}

const dashboardHTML = `<!doctype html><meta charset=utf-8>
<meta name=viewport content="width=device-width,initial-scale=1">
<title>clawd</title>
<style>
:root{color-scheme:dark}
body{font:15px/1.5 system-ui,sans-serif;background:#0e0e12;color:#e6e6ea;margin:0;padding:1.5rem;max-width:52rem}
h1{font-size:1.1rem;font-weight:600;margin:0 0 .25rem}
.sub{color:#8a8a96;font-size:.85rem;margin-bottom:1.4rem}
.card{background:#16161c;border:1px solid #26262f;border-radius:10px;padding:1rem 1.15rem;margin-bottom:.9rem}
.card.alert{border-color:#7a2f2f;background:#1b1416}
.top{display:flex;justify-content:space-between;align-items:baseline;gap:1rem}
.name{font-weight:600;font-size:1.05rem}
.lvl{color:#8a8a96;font-size:.85rem}
.bar{height:6px;background:#26262f;border-radius:3px;margin:.7rem 0 .55rem;overflow:hidden}
.fill{height:100%;background:#5ac88c;border-radius:3px;transition:width .4s}
.row{display:flex;gap:1.4rem;flex-wrap:wrap;color:#8a8a96;font-size:.85rem;align-items:baseline}
.row b{color:#e6e6ea;font-weight:600}
.ok{color:#5ac88c}.warn{color:#e6aa46}.bad{color:#e15a5a}
.spark{display:flex;align-items:flex-end;gap:2px;height:26px;margin-top:.7rem}
.spark i{flex:1;background:#2f6f4f;border-radius:1px;min-height:1px}
.spark i.n{background:#26262f}
.banner{background:#4a1f1f;border:1px solid #7a2f2f;color:#ffb4b4;padding:.6rem .9rem;border-radius:8px;margin-bottom:.9rem;font-size:.9rem}
.foot{color:#5a5a66;font-size:.8rem;margin-top:1.2rem}
.off{color:#e6aa46}
</style>
<h1>clawd</h1>
<div class=sub id=sub>chargement...</div>
<div id=banner></div>
<div id=list></div>
<div class=foot id=foot></div>
<script>
// Les seuils viennent de l'historique reel de la carte, pas d'une intuition.
// Un seul seuil servait aux deux mesures : trop laxiste pour l'evenement, qui
// part toutes les 30 s, et trop serre pour l'XP, dont les gains sont espaces de
// 121 s en mediane et 241 s au 90e centile. L'ambre s'allumait donc sur ~10 %
// des cycles d'un farm parfaitement sain, et une couleur d'alerte qui s'allume
// en fonctionnement normal apprend a ignorer la couleur.
const ago = (t, okS, warnS) => {
  if(!t || t.startsWith('0001')) return {txt:'jamais', cls:'bad'};
  const s = Math.floor((Date.now() - new Date(t)) / 1000);
  const txt = s < 60 ? s+' s' : Math.floor(s/60)+' min';
  return {txt, cls: s < okS ? 'ok' : s < warnS ? 'warn' : 'bad'};
};
// Une courbe des gains par intervalle, pas du total : un total qui monte
// ressemble a une droite meme quand le farming s'arrete a moitie.
const spark = h => {
  if(!h || h.length < 3) return '';
  const d = [];
  for(let i = 1; i < h.length; i++) d.push(Math.max(0, h[i].total - h[i-1].total));
  const tail = d.slice(-40), max = Math.max(...tail, 1);
  return '<div class=spark>' + tail.map(v =>
    '<i class="' + (v ? '' : 'n') + '" style="height:' + Math.max(4, Math.round(100*v/max)) + '%"></i>'
  ).join('') + '</div>';
};
async function tick(){
  let d;
  try { d = await (await fetch('/api', {cache:'no-store'})).json(); }
  catch(e){ document.getElementById('sub').textContent = 'injoignable'; return; }

  // Combien tournent et lesquels : un compte mis en off disparaissait de
  // l'ecran, ce qui se lit comme un compte perdu plutot que comme un choix.
  const on = d.accounts.filter(a => !a.disabled), off = d.accounts.filter(a => a.disabled);
  document.getElementById('sub').innerHTML =
    '<b>' + on.length + '/' + d.accounts.length + '</b> actif(s) : ' +
    (on.map(a => a.name).join(', ') || 'aucun') +
    (off.length ? ' · <span class=off>off : ' + off.map(a => a.name).join(', ') + '</span>' : '') +
    ' · actif depuis ' + d.uptime;

  const stale = on.filter(a => a.needs_login);
  document.getElementById('banner').innerHTML = stale.length
    ? '<div class=banner>Re-login PC requis pour ' + stale.map(a=>a.name).join(', ') +
      ' — le bearer est refuse, rien ne sera gagne tant qu\'accounts.json n\'est pas rafraichi.</div>'
    : '';

  document.getElementById('list').innerHTML = on.map(a => {
    const total = a.progress_xp + a.to_next;
    const pct = total > 0 ? Math.round(100 * a.progress_xp / total) : 0;
    // evenement toutes les 30 s : au-dela de 90 s quelque chose coince.
  // gain d'XP : 241 s observees au pire en marche normale, donc vert jusqu'a
  // 300 s, et rouge a 900 s bien avant l'alerte d'arret a 30 min.
  const ev = ago(a.last_event, 90, 300), xp = ago(a.last_xp, 300, 900);
    return '<div class="card' + (a.needs_login ? ' alert' : '') + '">' +
      '<div class=top><span class=name>' + a.name + '</span>' +
      '<span class=lvl>niveau ' + a.level + ' · ' + pct + '%</span></div>' +
      '<div class=bar><div class=fill style="width:' + pct + '%"></div></div>' +
      '<div class=row>' +
      '<span>' + a.progress_xp + ' / ' + total + ' XP</span>' +
      '<span><b>' + a.xp_per_hour + '</b> XP/h</span>' +
      '<span>niveau ' + (a.level+1) + ' dans <b>' + a.eta_next_level + '</b></span>' +
      '<span>+<b>' + a.gained + '</b> ici</span>' +
      '</div>' +
      '<div class=row style="margin-top:.35rem">' +
      '<span>regarde <b>' + (a.channel || '-') + '</b></span>' +
      '<span>evenement <b class=' + ev.cls + '>' + ev.txt + '</b></span>' +
      '<span>gain <b class=' + xp.cls + '>' + xp.txt + '</b></span>' +
      (a.error ? '<span class=bad>' + a.error + '</span>' : '') +
      '</div>' + spark(a.history) + '</div>';
  }).join('');

  const b = d.board;
  document.getElementById('foot').textContent = b && b.mem_free_mb
    ? 'carte : ' + b.mem_free_mb + ' Mo libres · charge ' + b.load + ' · allumee depuis ' + b.uptime_hours + ' h'
    : 'rafraichi toutes les 10 s';
}
tick(); setInterval(tick, 10000);
</script>`

func humanUptime(d time.Duration) string {
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh %02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

func serveDashboard(addr string) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, dashboardHTML)
	})
	mux.HandleFunc("/api/prefs", handlePrefs)
	mux.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		// charset explicite : sans lui PowerShell 5.1 decode en Latin-1.
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(map[string]any{
			"accounts": snapshot(),
			"uptime":   humanUptime(time.Since(startedAt)),
			"board":    readBoard(),
			"log":      logTail.snapshot(),
		})
	})
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("tableau de bord sur %s", addr)
	if err := srv.ListenAndServe(); err != nil {
		log.Printf("tableau de bord arrete: %v", err)
	}
}
