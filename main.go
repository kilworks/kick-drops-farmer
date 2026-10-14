// clawd: Kick XP and drops farmer, single static binary (Windows, Linux, riscv64 boards).
//
// Mecanisme reel, mesure le 2026-07-31 : l'XP est credite par un evenement
// POSTE explicitement, pas par une connexion maintenue.
//
//	POST kick.com/api/v2/user/events
//	[{"name":"tracking.user.watch.livestream","channel_id":N,"livestream_id":M}]
//
// Le daemon tient aussi la socket viewer et s'abonne a private-livestream.<id>
// via Pusher, comme le navigateur, mais **ces deux-la seuls ne rapportent
// rien** : un compte connecte aux deux a gagne exactement 0 XP en une demi-heure.
//
// Le commentaire precedent affirmait ici que la connexion ouverte suffisait et
// que Pusher etait inutile. C'etait faux, ca n'avait jamais ete teste contre sa
// propre negation, et ca a coute deux mois. Voir HOW-IT-WAS-FIXED.md.
//
// Aucune dependance PC au runtime : le PC ne sert qu'a (re)creer le Bearer+cookies au login
// (accounts.json), rechargé a chaud. Bearer mort -> log "re-login PC requis" + backoff.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	stdhttp "net/http"

	http "github.com/bogdanfinn/fhttp"
	"github.com/gorilla/websocket"

	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

const (
	// Constante d'app statique (vue dans le bundle JS, identique pour tous les clients —
	// meme nature que pusherKey avant elle).
	xClientToken   = "e1393935a959b4020a4491574f6490129f678acdaa92760471263db43487f823"
	viewerTokenURL = "https://websockets.kick.com/viewer/v1/token"
	viewerWSBase   = "wss://websockets.kick.com/viewer/v1/connect?token="

	// Kick utilise TOUJOURS Pusher, avec cette cle. Mesure du 2026-07-31 : le
	// navigateur ouvre deux sockets, celui-ci en plus du viewer, et c'est
	// l'abonnement signe a private-livestream.<id> ici qui credite l'XP. Tenir
	// la socket viewer seule rapporte exactement 0. Meme cle que farmer.py.
	pusherKey = "32cbd69e4b950bf97679"
	pusherWS  = "wss://ws-us2.pusher.com/app/" + pusherKey +
		"?protocol=7&client=js&version=8.5.0&flash=false"
	pingEvery = 30 * time.Second
	// Le navigateur repete son message de watch pendant toute la lecture.
	watchEvery    = 30 * time.Second
	xpEvery       = 120 * time.Second
	reconnectWait = 10 * time.Second
	deadWait      = 5 * time.Minute
)

// ── accounts.json ────────────────────────────────────────────────────────────
// [{ "name": "...", "bearer": "eyJ...", "cookies": [{"name":"...","value":"..."}, ...] }]
// cookies = export Cookie-Editor (JSON array) OU objet simple {"name":"value"}.

type cookie struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type account struct {
	Name    string          `json:"name"`
	Bearer  string          `json:"bearer"`
	Cookies json.RawMessage `json:"cookies"`
	// Disabled met un compte en off sans perdre ses cookies : un bearer mort
	// brulait une requete toutes les 10 s pour un 403, et polluait le log.
	Disabled bool `json:"disabled"`
	// Channels restreint le visionnage a ces chaines (ordre = priorite), pour
	// les drops limites a une liste. Vide = chaines suivies puis classement global.
	Channels []string `json:"channels"`
	// CategoryID : categorie exigee par la campagne (ex. 320 Crypto, 754
	// Warzone). Avec Channels, filtre : une chaine listee qui stream ailleurs est
	// ignoree. Sans Channels : la chaine la plus regardee de la categorie.
	CategoryID int `json:"category_id"`
	// Targets : plusieurs campagnes par ordre de priorite. Prend le pas sur
	// Channels/CategoryID, qui restent comme cible unique.
	Targets []target `json:"targets"`
	// AutoDrops : cibles deduites des campagnes Kick en cours (autodrops.go),
	// prend le pas sur Targets.
	AutoDrops bool `json:"auto_drops"`
	// DropsPriority : campagnes a passer d'abord en mode auto (morceau du nom).
	DropsPriority []string `json:"drops_priority"`
}

// target : une campagne de drops a farmer (voir DROPS.md).
type target struct {
	Name       string   `json:"name"` // nom de campagne, rempli en mode auto
	Channels   []string `json:"channels"`
	CategoryID int      `json:"category_id"`
}

func (a account) targets() []target {
	if len(a.Targets) > 0 {
		return a.Targets
	}
	if len(a.Channels) > 0 || a.CategoryID > 0 {
		return []target{{Channels: a.Channels, CategoryID: a.CategoryID}}
	}
	return nil
}

func (a account) cookieHeader() string {
	// array-of-objects (Cookie-Editor)
	var arr []cookie
	if json.Unmarshal(a.Cookies, &arr) == nil && len(arr) > 0 {
		parts := make([]string, 0, len(arr))
		for _, c := range arr {
			if c.Name != "" {
				parts = append(parts, c.Name+"="+c.Value)
			}
		}
		return strings.Join(parts, "; ")
	}
	// objet simple {name: value}
	var m map[string]string
	if json.Unmarshal(a.Cookies, &m) == nil {
		parts := make([]string, 0, len(m))
		for k, v := range m {
			parts = append(parts, k+"="+v)
		}
		return strings.Join(parts, "; ")
	}
	return ""
}

func accountsPath() string {
	if p := os.Getenv("CLAWD_ACCOUNTS"); p != "" {
		return p
	}
	exe, _ := os.Executable()
	return filepath.Join(filepath.Dir(exe), "accounts.json")
}

func loadAccounts() ([]account, error) {
	b, err := os.ReadFile(accountsPath())
	if err != nil {
		return nil, err
	}
	var accs []account
	if err := json.Unmarshal(b, &accs); err != nil {
		return nil, err
	}
	return accs, nil
}

// loadAccount recharge la version disque d'UN compte (le PC a pu re-login -> Bearer/cookies frais).
func loadAccount(name string) (account, bool) {
	accs, err := loadAccounts()
	if err != nil {
		return account{}, false
	}
	for _, a := range accs {
		if a.Name == name {
			return a, true
		}
	}
	return account{}, false
}

// ── HTTP impersonation (tls-client, profil Chrome) ───────────────────────────

// fingerprint : profil TLS (JA3 + HTTP/2) et User-Agent coherents. Chaque compte
// en recoit un, derive de son nom de facon deterministe. Sans ca, tous les comptes
// sortaient de la meme IP domestique avec une empreinte TLS et un UA identiques —
// le signal "ferme de bots" le plus direct pour Kasada. Deterministe par le nom :
// un compte garde son empreinte d'un redemarrage a l'autre (une empreinte qui
// change a chaque reboot est elle-meme un signal). Les 4 profils sont ceux
// confirmes passer Kasada (probeProfiles historique).
// ponytail: 4 empreintes pour <=5 comptes -> au plus une collision de profil;
// ajouter un profil (ou un Firefox/Safari verifie) si on depasse 4 comptes actifs.
type fingerprint struct {
	profile profiles.ClientProfile
	ua      string
}

var fingerprints = []fingerprint{
	{profiles.Chrome_131, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"},
	{profiles.Chrome_133, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36"},
	{profiles.Chrome_144, "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36"},
	{profiles.Chrome_146, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/146.0.0.0 Safari/537.36"},
}

func fpFor(name string) fingerprint {
	h := fnv.New32a()
	h.Write([]byte(name))
	return fingerprints[h.Sum32()%uint32(len(fingerprints))]
}

func newClient(prof profiles.ClientProfile) (tls_client.HttpClient, error) {
	jar := tls_client.NewCookieJar()
	opts := []tls_client.HttpClientOption{
		tls_client.WithTimeoutSeconds(30),
		tls_client.WithClientProfile(prof),
		tls_client.WithCookieJar(jar),
	}
	return tls_client.NewHttpClient(tls_client.NewNoopLogger(), opts...)
}

func (a *acctRunner) do(method, url, body string, extraHeaders map[string]string) (int, []byte) {
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	} else {
		rdr = strings.NewReader("")
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil
	}
	order := []string{"user-agent", "accept", "referer", "origin", "authorization", "cookie"}
	hdr := http.Header{
		"User-Agent":    {a.agent()},
		"Accept":        {"application/json"},
		"Referer":       {"https://kick.com/"},
		"Origin":        {"https://kick.com"},
		"Authorization": {"Bearer " + a.bearer},
		"Cookie":        {a.cookies},
	}
	for k, v := range extraHeaders {
		hdr.Set(k, v)
		order = append(order, strings.ToLower(k))
	}
	hdr[http.HeaderOrderKey] = order
	req.Header = hdr
	if a.client == nil {
		// Un appelant qui n'a pas monte le client obtient "pas de reponse",
		// jamais un segfault. Le 2026-08-02 ce nil a fait tomber le daemon
		// entier depuis une sonde de demarrage, sur une carte de production.
		a.logf("do(): client tls absent, appel ignore")
		return 0, nil
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, e := resp.Body.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if e != nil {
			break
		}
	}
	return resp.StatusCode, buf
}

// ── Kick API ─────────────────────────────────────────────────────────────────

func (a *acctRunner) warmup() {
	a.do(http.MethodGet, "https://kick.com/", "", nil)
}

// getLevel renvoie aussi le total cumule : c'est la seule valeur monotone.
// progress_xp retombe a zero a chaque niveau, et compter les gains dessus fait
// perdre le palier et produit meme un delta negatif.
func (a *acctRunner) getLevel() (level int, prog int, toNext int, total int, ok bool, authDead bool) {
	code, body := a.do(http.MethodGet, "https://web.kick.com/api/v1/gamification/user/level", "", nil)
	if code != 200 {
		a.logf("getLevel HTTP %d (body %dB)", code, len(body))
	}
	if code == 401 || code == 403 {
		return 0, 0, 0, 0, false, true
	}
	if code != 200 {
		return 0, 0, 0, 0, false, false
	}
	var r struct {
		Data struct {
			Level       *int `json:"level"`
			ProgressXP  int  `json:"progress_xp"`
			XPToNextLvl int  `json:"xp_to_next_level"`
			TotalXP     int  `json:"total_xp"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &r) != nil || r.Data.Level == nil {
		return 0, 0, 0, 0, false, false
	}
	return *r.Data.Level, r.Data.ProgressXP, r.Data.XPToNextLvl, r.Data.TotalXP, true, false
}

// getViewerToken recupere le token de connexion WS "viewer" — seul mecanisme confirme
// crediter l'XP idle. Independant de tout stream suivi.
func (a *acctRunner) getViewerToken() (string, bool) {
	code, body := a.do(http.MethodGet, viewerTokenURL, "", map[string]string{
		"X-CLIENT-TOKEN": xClientToken,
		"x-app-platform": "web",
	})
	if code != 200 {
		a.logf("viewer token HTTP %d (body %dB)", code, len(body))
		return "", false
	}
	var r struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &r) != nil || r.Data.Token == "" {
		return "", false
	}
	return r.Data.Token, true
}

// ── Runner par compte ────────────────────────────────────────────────────────

type acctRunner struct {
	name        string
	bearer      string
	cookies     string
	targets     []target
	auto        bool
	priority    []string
	autoMu      sync.Mutex
	autoAt      time.Time
	autoTargets []target
	autoDesc    string
	client      tls_client.HttpClient
	startXP     int
}

func (a *acctRunner) logf(f string, v ...any) {
	log.Printf("[%s] "+f, append([]any{a.name}, v...)...)
}

// agent/profile : empreinte deterministe du compte (voir fingerprint).
func (a *acctRunner) agent() string                   { return fpFor(a.name).ua }
func (a *acctRunner) profile() profiles.ClientProfile { return fpFor(a.name).profile }

// refresh recharge Bearer/cookies depuis accounts.json (pris en compte apres re-login PC).
func (a *acctRunner) refresh() bool {
	acc, ok := loadAccount(a.name)
	if !ok {
		return false
	}
	a.bearer = acc.Bearer
	a.cookies = acc.cookieHeader()
	a.targets = acc.targets()
	a.auto = acc.AutoDrops
	a.priority = acc.DropsPriority
	return a.bearer != ""
}

func (a *acctRunner) run() {
	if c, err := newClient(a.profile()); err != nil {
		a.logf("client tls: %v", err)
		return
	} else {
		a.client = c
	}
	a.warmup()
	startLevel, startTotal := 0, 0
	if lvl, prog, toNext, total, ok, _ := a.getLevel(); ok {
		a.startXP = prog
		startLevel, startTotal = lvl, total
		a.logf("niveau initial L%d | %d XP | %d restants", lvl, prog, toNext)
		updateState(a.name, func(st *acctState) {
			st.Level, st.ProgressXP, st.ToNext, st.TotalXP = lvl, prog, toNext, total
		})
		recordSample(a.name, total)
	}
	go a.pollXP(startLevel, startTotal)
	go a.pollDrops()
	go a.claimLoop() // recompense quotidienne: claim + journal des que claimable

	for {
		if !a.holdViewer() {
			time.Sleep(reconnectWait)
		}
	}
}

// holdViewer ouvre la connexion WS viewer (seul mecanisme credite l'XP), garde-vivante par
// ping. Retourne false si la connexion n'a jamais pu s'etablir (backoff a l'appelant).
func (a *acctRunner) holdViewer() bool {
	token, ok := a.getViewerToken()
	if !ok {
		return false
	}
	// Le navigateur ouvre ce WS avec sa session. Sans cookies ici, la connexion
	// est anonyme cote serveur et l'XP n'est attribue a personne : mesure du
	// 2026-07-31, un compte connecte au WS sans cookies gagne exactement 0 XP
	// pendant que le meme compte ouvert dans un navigateur en gagne ~2/min.
	wsHeaders := stdhttp.Header{
		"Origin":     []string{"https://kick.com"},
		"User-Agent": []string{a.agent()},
	}
	if a.cookies != "" {
		wsHeaders.Set("Cookie", a.cookies)
	}
	conn, _, err := websocket.DefaultDialer.Dial(viewerWSBase+token, wsHeaders)
	if err != nil {
		a.logf("viewer WS dial: %v", err)
		return false
	}
	defer conn.Close()
	a.logf("viewer WS connecte")
	updateState(a.name, func(st *acctState) { st.Connected = true })
	// Sans ce defer, `connected` etait mis a true une fois et jamais remis :
	// le tableau de bord affichait "connecte" pour toujours, y compris apres
	// une coupure. Un indicateur qui ne sait dire que "tout va bien" n'en est
	// pas un.
	defer updateState(a.name, func(st *acctState) { st.Connected = false })

	done := make(chan struct{})
	var once sync.Once
	closeDone := func() { once.Do(func() { close(done) }) }

	go func() {
		t := time.NewTicker(pingEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				// WriteControl est le seul ecrit sur autorise en parallele de
				// trackWatch (gorilla : un seul ecrivain pour WriteMessage).
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)) != nil {
					closeDone()
					return
				}
			}
		}
	}()

	// Le socket viewer ne credite rien tant qu'on ne DIT rien dessus. Le bundle
	// JS de kick.com (useTrackWatchTime) envoie, quand le lecteur est ouvert :
	//   {"type":"user_event","message":{"name":"tracking.user.watch.livestream",
	//    "channel_id":…,"livestream_id":…,"vod_id":…}}
	// puis le repete tant que la lecture dure. C'est ce message, et pas la
	// simple presence de la connexion, qui declare un spectateur.
	go a.trackWatch(conn, done)

	// L'abonnement Pusher au canal prive du livestream, en parallele, comme le
	// fait le navigateur et comme farmer.py cote PC.
	go a.holdPusher(done)

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			closeDone()
			a.logf("viewer WS coupee: %v — reconnexion dans %s", err, reconnectWait)
			return true
		}
		if len(raw) > 0 {
			a.logf("viewer WS recv: %.120s", raw)
		}
	}
}

// watchInfo identifie ce que le compte est cense regarder.
type watchInfo struct {
	ChannelID    int
	LivestreamID int
	VodID        int
	Slug         string
	ChatroomID   int
	Categories   []int
}

// eligible : le live compte-t-il pour le drop vise ? Une campagne "regarder X
// pendant qu'il est en direct dans <categorie>" ne credite rien si X stream
// ailleurs (chaine listee en direct dans une autre categorie : zero credit).
func eligible(info watchInfo, category int) bool {
	if category == 0 {
		return true
	}
	for _, c := range info.Categories {
		if c == category {
			return true
		}
	}
	return false
}

// channelWatchInfo lit les identifiants dont le message de watch a besoin,
// et les categories du live pour eligible().
func (a *acctRunner) channelWatchInfo(slug string) (watchInfo, bool) {
	code, body := a.do(http.MethodGet, "https://kick.com/api/v2/channels/"+slug, "", nil)
	if code != 200 {
		return watchInfo{}, false
	}
	var ch struct {
		ID         int `json:"id"`
		Livestream struct {
			ID         int `json:"id"`
			VodID      any `json:"vod_id"`
			Categories []struct {
				ID int `json:"id"`
			} `json:"categories"`
		} `json:"livestream"`
		Chatroom struct {
			ID int `json:"id"`
		} `json:"chatroom"`
	}
	if json.Unmarshal(body, &ch) != nil || ch.Livestream.ID == 0 {
		return watchInfo{}, false
	}
	vod := 0
	switch v := ch.Livestream.VodID.(type) {
	case float64:
		vod = int(v)
	case string:
		fmt.Sscanf(v, "%d", &vod)
	}
	cats := make([]int, 0, len(ch.Livestream.Categories))
	for _, c := range ch.Livestream.Categories {
		cats = append(cats, c.ID)
	}
	return watchInfo{ChannelID: ch.ID, LivestreamID: ch.Livestream.ID, VodID: vod, Slug: slug,
		ChatroomID: ch.Chatroom.ID, Categories: cats}, true
}

// trackWatch declare que le compte regarde, et le repete. Sans ce message la
// connexion viewer ne credite rien : mesure du 2026-07-31, zero XP en une
// demi-heure de socket ouverte.
func (a *acctRunner) trackWatch(conn *websocket.Conn, done <-chan struct{}) {
	// Rien a regarder : on ferme la socket apres une pause, ce qui relance
	// holdViewer et donc une nouvelle recherche. Avant, la socket restait
	// ouverte pour rien jusqu'a une coupure cote serveur.
	retryLater := func() {
		select {
		case <-done:
		case <-time.After(deadWait):
			conn.Close()
		}
	}
	var info watchInfo
	idx := -1     // indice de la cible regardee, -1 hors mode drops
	var tg target // cible regardee : categorie exigee, nom de campagne
	if a.dropMode() {
		var ok bool
		if info, idx, tg, ok = a.pickTarget(); !ok {
			a.logf("watch: aucune cible en direct, nouvel essai dans %s", deadWait)
			retryLater()
			return
		}
	} else {
		_, _, slug, ok := a.findLiveStream()
		if !ok {
			a.logf("watch: aucune chaine en direct, nouvel essai dans %s", deadWait)
			retryLater()
			return
		}
		if info, ok = a.channelWatchInfo(slug); !ok {
			a.logf("watch: infos de chaine indisponibles pour %s", slug)
			retryLater()
			return
		}
	}
	a.logf("watch: %s cible=%d (channel=%d livestream=%d vod=%d)",
		info.Slug, idx, info.ChannelID, info.LivestreamID, info.VodID)
	updateState(a.name, func(st *acctState) { st.Target = tg.Name })
	ticks := 0

	msg := fmt.Sprintf(
		`{"type":"user_event","message":{"name":"tracking.user.watch.livestream","channel_id":%d,"livestream_id":%d,"vod_id":%d}}`,
		info.ChannelID, info.LivestreamID, info.VodID)
	// Le navigateur envoie channel_handshake toutes les ~15 s et un ping JSON
	// toutes les 30 s (capture du 2026-10-13). Ce mode n'a jamais ete vu
	// crediter un drop ; celui qui credite est sans handshake
	// (CLAWD_NO_HANDSHAKE=1). Voir DROPS.md.
	handshake := []byte(fmt.Sprintf(
		`{"type":"channel_handshake","data":{"message":{"channelId":"%d"}}}`, info.ChannelID))
	hsT := time.NewTicker(15 * time.Second)
	defer hsT.Stop()
	// ponytail: interrupteur d'A/B (drops figes depuis le build handshake),
	// a retirer une fois le mecanisme tranche.
	noHS := os.Getenv("CLAWD_NO_HANDSHAKE") != ""
	if noHS {
		hsT.Stop()
	} else if conn.WriteMessage(websocket.TextMessage, handshake) != nil {
		return
	}

	send := func() bool {
		// Le navigateur fait les deux : le message sur la socket, et un POST
		// vers /api/v2/user/events. Le POST est la piste la plus solide, c'est
		// une mutation explicite cote serveur (il repond 419 sans jeton CSRF et
		// 401 sans session, donc il regarde bien qui appelle).
		a.postUserEvent(info)
		if err := conn.WriteMessage(websocket.TextMessage, []byte(msg)); err != nil {
			a.logf("watch: envoi impossible: %v", err)
			return false
		}
		return true
	}
	if !send() {
		return
	}

	t := time.NewTicker(watchEvery)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-hsT.C:
			if conn.WriteMessage(websocket.TextMessage, handshake) != nil {
				return
			}
		case <-t.C:
			// Chaines imposees (drops) : si celle-ci a coupe ou change de
			// livestream, on reconnecte pour passer a la suivante en direct.
			// ponytail: un GET par tick (30 s), espacer si Kasada rale.
			// Un streamer change de categorie en plein live : le meme
			// livestream cesse alors de compter, il faut le revoir ici.
			if idx >= 0 {
				cat := tg.CategoryID
				if cur, live := a.channelWatchInfo(info.Slug); !live || cur.LivestreamID != info.LivestreamID || !eligible(cur, cat) {
					a.logf("watch: %s n'est plus en direct ou a quitte la categorie %d, changement de chaine", info.Slug, cat)
					conn.Close()
					return
				}
				// Toutes les 5 min : une cible prioritaire est-elle passee en
				// direct, et (mode auto) la campagne regardee est-elle finie ?
				ticks++
				if ticks%10 == 0 {
					if _, j, _, ok := a.pickTarget(); ok && j < idx {
						a.logf("watch: cible %d en direct, prioritaire sur %d", j, idx)
						conn.Close()
						return
					}
					if a.auto && !hasTarget(a.currentTargets(), tg.Name) {
						a.logf("watch: %s terminee ou hors liste, changement de chaine", tg.Name)
						conn.Close()
						return
					}
				}
			}
			if !send() {
				return
			}
			// Ping applicatif du navigateur, toutes les 30 s comme watchEvery.
			if !noHS && conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"ping"}`)) != nil {
				return
			}
		}
	}
}

// xsrfToken extrait le jeton anti-CSRF des cookies du compte. Laravel le pose
// url-encode dans le cookie et l'attend decode dans l'en-tete.
func (a *acctRunner) xsrfToken() string {
	for _, part := range strings.Split(a.cookies, "; ") {
		if strings.HasPrefix(part, "XSRF-TOKEN=") {
			raw := strings.TrimPrefix(part, "XSRF-TOKEN=")
			if dec, err := url.QueryUnescape(raw); err == nil {
				return dec
			}
			return raw
		}
	}
	// Les exports recents n'ont plus XSRF-TOKEN : Kick le repose sur la
	// reponse de warmup(), il est alors dans le jar du client.
	if a.client != nil {
		u, _ := url.Parse("https://kick.com/")
		for _, c := range a.client.GetCookies(u) {
			if c.Name == "XSRF-TOKEN" {
				if dec, err := url.QueryUnescape(c.Value); err == nil {
					return dec
				}
				return c.Value
			}
		}
	}
	return ""
}

// postUserEvent declare l'evenement de visionnage cote serveur.
func (a *acctRunner) postUserEvent(info watchInfo) {
	// Kick ne pose plus XSRF-TOKEN (constate le 2026-10-13, navigateur
	// compris) et le POST repond 200 avec le seul Bearer. L'en-tete n'est
	// envoye que si le cookie existe encore.
	hdr := map[string]string{"Content-Type": "application/json"}
	if tok := a.xsrfToken(); tok != "" {
		hdr["X-XSRF-TOKEN"] = tok
	}
	// Le corps est un TABLEAU d'evenements. Trouve en interrogeant le
	// validateur : un objet simple repond 422 "name.name is required", un objet
	// enveloppe repond 400, le tableau repond 200 et l'API renvoie l'evenement
	// enregistre avec ses metadonnees.
	body := fmt.Sprintf(
		`[{"name":"tracking.user.watch.livestream","channel_id":%d,"livestream_id":%d}]`,
		info.ChannelID, info.LivestreamID)
	code, resp := a.do(http.MethodPost, "https://kick.com/api/v2/user/events", body, hdr)
	if code < 200 || code >= 300 {
		a.logf("watch: user/events HTTP %d %.90s", code, resp)
		updateState(a.name, func(st *acctState) { st.Error = fmt.Sprintf("event HTTP %d", code) })
		return
	}
	updateState(a.name, func(st *acctState) {
		st.LastEvent = time.Now()
		st.Channel = info.Slug
		st.Error = ""
	})
}

// holdPusher ouvre le socket Pusher et s'abonne au canal prive d'un livestream.
// C'est ce que fait le navigateur, et c'est le seul mecanisme qui credite l'XP.
func (a *acctRunner) holdPusher(parentDone <-chan struct{}) {
	for {
		select {
		case <-parentDone:
			return
		default:
		}

		conn, _, err := websocket.DefaultDialer.Dial(pusherWS, stdhttp.Header{
			"Origin":     []string{"https://kick.com"},
			"User-Agent": []string{a.agent()},
		})
		if err != nil {
			a.logf("pusher dial: %v", err)
			time.Sleep(reconnectWait)
			continue
		}

		done := make(chan struct{})
		var once sync.Once
		closeDone := func() { once.Do(func() { close(done) }) }

		go func() {
			t := time.NewTicker(pingEvery)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-parentDone:
					conn.Close()
					return
				case <-t.C:
					if conn.WriteMessage(websocket.TextMessage,
						[]byte(`{"event":"pusher:ping","data":{}}`)) != nil {
						closeDone()
						return
					}
				}
			}
		}()

		subscribed := false
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				closeDone()
				conn.Close()
				a.logf("pusher coupee: %v", err)
				break
			}
			var frame struct {
				Event string `json:"event"`
				Data  string `json:"data"`
			}
			if json.Unmarshal(raw, &frame) != nil {
				continue
			}
			switch {
			case frame.Event == "pusher:connection_established" && !subscribed:
				var est struct {
					SocketID string `json:"socket_id"`
				}
				if json.Unmarshal([]byte(frame.Data), &est) == nil && est.SocketID != "" {
					subscribed = a.subscribeLivestream(conn, est.SocketID)
				}
			case frame.Event == "pusher_internal:subscription_succeeded":
				a.logf("abonnement confirme par Pusher")
			case frame.Event == "pusher:error":
				a.logf("pusher erreur: %.150s", frame.Data)
			}
		}
		time.Sleep(reconnectWait)
	}
}

// subscribeLivestream trouve un stream en direct et s'abonne a son canal prive.
// L'abonnement doit etre signe par Kick : la signature depend du socket_id et du
// nom du canal, et c'est elle qui prouve quel compte regarde.
func (a *acctRunner) subscribeLivestream(conn *websocket.Conn, socketID string) bool {
	id, chatroom, slug, ok := a.findLiveStream()
	if !ok {
		a.logf("aucun stream en direct trouve")
		return false
	}
	channel := fmt.Sprintf("private-livestream.%d", id)

	body := fmt.Sprintf(`{"socket_id":%q,"channel_name":%q}`, socketID, channel)
	code, resp := a.do(http.MethodPost, "https://kick.com/broadcasting/auth", body,
		map[string]string{"Content-Type": "application/json"})
	if code != 200 {
		a.logf("broadcasting/auth HTTP %d pour %s", code, channel)
		return false
	}
	var auth struct {
		Auth string `json:"auth"`
	}
	if json.Unmarshal(resp, &auth) != nil || auth.Auth == "" {
		a.logf("broadcasting/auth sans signature")
		return false
	}

	sub := fmt.Sprintf(`{"event":"pusher:subscribe","data":{"auth":%q,"channel":%q}}`, auth.Auth, channel)
	if err := conn.WriteMessage(websocket.TextMessage, []byte(sub)); err != nil {
		a.logf("subscribe write: %v", err)
		return false
	}
	// farmer.py, la version de reference cote PC, s'abonne aussi au chatroom
	// public. Aucune signature requise pour celui-la.
	if chatroom > 0 {
		pub := fmt.Sprintf(`{"event":"pusher:subscribe","data":{"channel":"chatroom.%d"}}`, chatroom)
		conn.WriteMessage(websocket.TextMessage, []byte(pub))
	}
	a.logf("abonne a %s (%s)", channel, slug)
	return true
}

// findLiveStream cherche d'abord parmi les chaines SUIVIES par le compte, comme
// farmer.py : une chaine suivie est le cas normal d'un vrai spectateur, et rien
// ne dit que Kick credite de la meme facon une chaine decouverte au hasard.
// Fallback sur le classement global si le compte ne suit rien en direct.
func (a *acctRunner) findLiveStream() (int, int, string, bool) {
	if a.dropMode() {
		info, _, _, ok := a.pickTarget()
		return info.LivestreamID, info.ChatroomID, info.Slug, ok
	}
	if id, chat, slug, ok := a.findFollowedLive(); ok {
		return id, chat, slug, true
	}
	return a.findAnyLive()
}

// findFollowedLive renvoie une chaine en direct parmi celles que le compte suit.
func (a *acctRunner) findFollowedLive() (int, int, string, bool) {
	code, body := a.do(http.MethodGet, "https://kick.com/api/v2/channels/followed-page", "", nil)
	if code != 200 {
		return 0, 0, "", false
	}
	var page struct {
		Channels []struct {
			Slug        string `json:"channel_slug"`
			IsLive      bool   `json:"is_live"`
			ViewerCount int    `json:"viewer_count"`
		} `json:"channels"`
	}
	if json.Unmarshal(body, &page) != nil {
		return 0, 0, "", false
	}
	best := ""
	bestViewers := -1
	for _, c := range page.Channels {
		if c.IsLive && c.ViewerCount > bestViewers {
			best, bestViewers = c.Slug, c.ViewerCount
		}
	}
	if best == "" {
		return 0, 0, "", false
	}
	// followed-page ne donne pas l'id du livestream, il faut le detail.
	code, body = a.do(http.MethodGet, "https://kick.com/api/v2/channels/"+best, "", nil)
	if code != 200 {
		return 0, 0, "", false
	}
	var ch struct {
		Livestream struct {
			ID int `json:"id"`
		} `json:"livestream"`
		Chatroom struct {
			ID int `json:"id"`
		} `json:"chatroom"`
	}
	if json.Unmarshal(body, &ch) != nil || ch.Livestream.ID == 0 {
		return 0, 0, "", false
	}
	a.logf("chaine suivie en direct: %s", best)
	return ch.Livestream.ID, ch.Chatroom.ID, best, true
}

// pickTarget renvoie le premier live eligible en suivant l'ordre des cibles :
// une chaine listee (ou, sans liste, une des plus regardees de la categorie)
// en direct ET dans la categorie exigee. Pas de repli hors cibles : regarder
// une chaine hors liste ou hors categorie ne fait pas avancer le drop.
func (a *acctRunner) pickTarget() (watchInfo, int, target, bool) {
	for i, t := range a.currentTargets() {
		slugs := t.Channels
		if len(slugs) == 0 && t.CategoryID > 0 {
			slugs = a.categoryTop(t.CategoryID)
		}
		for _, slug := range slugs {
			info, ok := a.channelWatchInfo(slug)
			if !ok {
				continue
			}
			if !eligible(info, t.CategoryID) {
				a.logf("watch: %s en direct mais hors categorie %d (%v), ignoree", slug, t.CategoryID, info.Categories)
				continue
			}
			return info, i, t, true
		}
	}
	return watchInfo{}, -1, target{}, false
}

// categoryTop liste les chaines en direct les plus regardees d'une categorie.
func (a *acctRunner) categoryTop(category int) []string {
	code, body := a.do(http.MethodGet, fmt.Sprintf(
		"https://web.kick.com/api/v1/livestreams?limit=5&sort=viewer_count_desc&category_id=%d", category), "", nil)
	if code != 200 {
		a.logf("livestreams categorie %d: HTTP %d", category, code)
		return nil
	}
	var r struct {
		Data struct {
			Livestreams []struct {
				Channel struct {
					Slug string `json:"slug"`
				} `json:"channel"`
			} `json:"livestreams"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	slugs := make([]string, 0, len(r.Data.Livestreams))
	for _, l := range r.Data.Livestreams {
		slugs = append(slugs, l.Channel.Slug)
	}
	return slugs
}

// pollDrops releve les drops chaque minute, logue quand une campagne bouge,
// et reclame les paliers atteints (Kick ne les attribue plus seul).
func (a *acctRunner) pollDrops() {
	last := map[string]int{}
	for {
		code, body := a.do(http.MethodGet, "https://web.kick.com/api/v1/drops/progress", "", nil)
		if code != 200 {
			a.logf("drops: progress HTTP %d", code)
		} else {
			var r struct {
				Data []struct {
					ID      string `json:"id"`
					Name    string `json:"name"`
					Units   int    `json:"progress_units"`
					Rewards []struct {
						ID       string `json:"id"`
						Name     string `json:"name"`
						Required int    `json:"required_units"`
						Claimed  bool   `json:"claimed"`
					} `json:"rewards"`
				} `json:"data"`
			}
			if json.Unmarshal(body, &r) != nil {
				a.logf("drops: reponse illisible %.150s", body)
			}
			// progress_units = minutes regardees ; l'API renvoie aussi les
			// campagnes finies, on ne logue que ce qui reste a obtenir.
			for _, c := range r.Data {
				changed := last[c.ID] != c.Units
				last[c.ID] = c.Units
				for _, w := range c.Rewards {
					if w.Claimed {
						continue
					}
					if changed {
						a.logf("drops: %s / %s : %d/%d min", c.Name, w.Name, c.Units, w.Required)
					}
					// Plus d'attribution automatique (2026-10-13) : la page a un
					// bouton Claim, sans lui le drop reste a 60/60 non obtenu.
					if c.Units >= w.Required {
						body := fmt.Sprintf(`{"reward_id":%q,"campaign_id":%q}`, w.ID, c.ID)
						code, resp := a.do(http.MethodPost, "https://web.kick.com/api/v1/drops/claim", body,
							map[string]string{"Content-Type": "application/json"})
						a.logf("drops: CLAIM %s -> HTTP %d %.80s", w.Name, code, resp)
						recordClaim(a.name, w.Name, code == 200)
					}
				}
			}
		}
		time.Sleep(time.Minute)
	}
}

// findAnyLive prend la chaine la plus regardee du classement global.
func (a *acctRunner) findAnyLive() (int, int, string, bool) {
	code, body := a.do(http.MethodGet,
		"https://kick.com/stream/livestreams/en?page=1&limit=8&sort=desc", "", nil)
	if code != 200 {
		a.logf("livestreams HTTP %d", code)
		return 0, 0, "", false
	}
	var list struct {
		Data []struct {
			ID          int `json:"id"`
			ViewerCount int `json:"viewer_count"`
			Channel     struct {
				Slug     string `json:"slug"`
				Chatroom struct {
					ID int `json:"id"`
				} `json:"chatroom"`
			} `json:"channel"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &list) != nil || len(list.Data) == 0 {
		return 0, 0, "", false
	}
	best := list.Data[0]
	for _, s := range list.Data {
		if s.ViewerCount > best.ViewerCount {
			best = s
		}
	}
	return best.ID, best.Channel.Chatroom.ID, best.Channel.Slug, best.ID != 0
}

// pollXP logue la progression. Au level-up, progress_xp repart de zero sur une echelle
// differente (xp_to_next_level saute a une nouvelle valeur) — un simple prog-last y calcule
// un delta absurde. On detecte le changement de niveau et on reinitialise la base au lieu
// de calculer un delta inter-echelle.
func (a *acctRunner) pollXP(startLevel, startTotal int) {
	lastLevel := startLevel
	lastTotal := startTotal
	deadStreak := 0
	for {
		time.Sleep(xpEvery)
		lvl, prog, toNext, total, ok, authDead := a.getLevel()
		if authDead {
			deadStreak++
			a.logf("Bearer refuse (401/403) — RE-LOGIN PC REQUIS. On retente apres re-login (%dx)", deadStreak)
			updateState(a.name, func(st *acctState) { st.NeedsLogin = true })
			if a.refresh() {
				a.logf("accounts.json rechargé, on continue")
			}
			time.Sleep(deadWait)
			continue
		}
		deadStreak = 0
		if !ok {
			continue
		}
		// Le gain se mesure sur le total cumule, pas sur la progression dans le
		// niveau : celle-ci retombe a zero au palier, ce qui donnait un delta
		// negatif et faisait perdre le gain du cycle de passage.
		tick := 0
		if lastTotal > 0 && total >= lastTotal {
			tick = total - lastTotal
		}
		lastTotal = total

		if lvl != lastLevel {
			a.logf("LEVEL UP -> L%d | %d XP | %d restants", lvl, prog, toNext)
			lastLevel = lvl
		} else {
			a.logf("L%d | +%d XP | %d restants", lvl, tick, toNext)
		}
		// L'etat est rafraichi dans les deux cas : sauter cette mise a jour au
		// palier laissait le tableau de bord fige deux minutes sur l'ancien
		// niveau affiche a 100 %.
		updateState(a.name, func(st *acctState) {
			st.Level, st.ProgressXP, st.ToNext, st.TotalXP = lvl, prog, toNext, total
			st.NeedsLogin = false
			if tick > 0 {
				st.Gained += tick
				st.LastXP = time.Now()
			}
		})
		recordSample(a.name, total)
		// Dernier total vu, pour que le prochain demarrage puisse dire ce qui
		// a bouge pendant l'arret. Voir attribution.go.
		noteSeen(a.name, total)
	}
}

// ── main ─────────────────────────────────────────────────────────────────────

// probe teste la validite des identifiants de CHAQUE compte (pas seulement le
// premier), chacun avec sa propre empreinte, contre getLevel. Sert a decider si
// un compte "disabled" peut etre reactive (creds vivants) ou exige un re-login.
func probe() {
	accs, err := loadAccounts()
	if err != nil || len(accs) == 0 {
		log.Fatal("accounts.json requis pour -probe")
	}
	for _, acc := range accs {
		r := &acctRunner{name: acc.Name, bearer: acc.Bearer, cookies: acc.cookieHeader()}
		c, e := newClient(r.profile())
		if e != nil {
			fmt.Printf("%-18s ERR client %v\n", acc.Name, e)
			continue
		}
		r.client = c
		r.warmup()
		code, body := r.do(http.MethodGet, "https://web.kick.com/api/v1/gamification/user/level", "", nil)
		state := "inconnu"
		switch {
		case code == 200:
			state = "OK creds valides"
		case code == 401 || code == 403:
			state = "MORT re-login requis"
		}
		flag := ""
		if acc.Disabled {
			flag = " [disabled]"
		}
		fmt.Printf("%-18s HTTP %-3d %-20s %dB%s\n", acc.Name, code, state, len(body), flag)
	}
}

// version est injecte au build par build.sh (hash court du commit). Sans ca,
// rien sur la carte ne dit quel binaire tourne : le projet voisin a laisse un
// correctif compile non deploye pendant onze jours sans que le log puisse le
// reveler.
var version = "dev"

func main() {
	dash := flag.String("dashboard", ":8099", "adresse du tableau de bord, vide pour le desactiver")
	check := flag.Bool("check", false, "valide accounts.json et sort")
	probeFlag := flag.Bool("probe", false, "teste tous les profils TLS contre getLevel")
	claimName := flag.String("claim", "", "claim one-shot de la recompense d'UN compte, dump la reponse, puis sort")
	reportDate := flag.String("report", "", "pousse le rapport recompenses d'une date (YYYY-MM-DD ou 'yesterday') et sort")
	showVersion := flag.Bool("version", false, "affiche le build et sort")
	addExport := flag.String("add", "", "importe un export de cookies (EditThisCookie, Cookie-Editor) dans accounts.json et sort")
	addName := flag.String("name", "main", "nom du compte pour -add")
	flag.Parse()
	if *addExport != "" {
		if err := importAccount(*addExport, *addName); err != nil {
			fmt.Fprintln(os.Stderr, "import:", err)
			os.Exit(1)
		}
		return
	}
	if *showVersion {
		fmt.Printf("clawd %s\n", version)
		return
	}
	if *claimName != "" {
		claimOneShot(*claimName)
		return
	}
	if *reportDate != "" {
		d := *reportDate
		if d == "yesterday" {
			d = time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
		}
		txt := buildReport(d)
		fmt.Println(txt)
		postAlert(txt)
		return
	}
	if *dash != "" {
		go serveDashboard(*dash)
	}
	if *probeFlag {
		probe()
		return
	}

	accs, err := loadAccounts()
	if err != nil {
		log.Fatalf("accounts.json: %v", err)
	}
	if len(accs) == 0 {
		log.Fatal("accounts.json vide")
	}
	if *check {
		for _, a := range accs {
			hdr := a.cookieHeader()
			nck := strings.Count(hdr, "=")
			if nck > 0 {
				nck = strings.Count(hdr, ";") + 1
			}
			fmt.Printf("OK  %-20s bearer=%dch cookies=%d\n", a.Name, len(a.Bearer), nck)
			if a.Bearer == "" {
				fmt.Printf("!!  %s : bearer vide\n", a.Name)
			}
		}
		return
	}

	log.SetFlags(log.LstdFlags)
	log.SetOutput(io.MultiWriter(log.Writer(), logTail))
	log.Printf("clawd %s — %d compte(s), autonome (viewer WS, PC requis seulement au re-login)", version, len(accs))
	go watchStalls()
	go reportLoop() // rapport recompenses quotidien pousse sur le canal d'alerte

	// Avant le premier evenement envoye : ce qui a bouge pendant l'arret n'est
	// pas de notre fait, et c'est la seule fenetre ou on peut le savoir.
	var pending []*acctRunner
	for _, acc := range accs {
		if acc.Bearer != "" && !acc.Disabled {
			pending = append(pending, &acctRunner{name: acc.Name,
				bearer: acc.Bearer, cookies: acc.cookieHeader()})
		}
	}
	checkAttribution(pending)

	var wg sync.WaitGroup
	for _, acc := range accs {
		if acc.Disabled {
			log.Printf("[%s] off (disabled dans accounts.json)", acc.Name)
			updateState(acc.Name, func(s *acctState) { s.Disabled = true })
			continue
		}
		if acc.Bearer == "" {
			log.Printf("[%s] skip: bearer vide", acc.Name)
			continue
		}
		r := &acctRunner{name: acc.Name, bearer: acc.Bearer, cookies: acc.cookieHeader(), targets: acc.targets(), auto: acc.AutoDrops, priority: acc.DropsPriority}
		liveRunners.Store(acc.Name, r)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				r.run() // ne rend la main que sur erreur fatale client; on relance
				time.Sleep(30 * time.Second)
				r.refresh()
			}
		}()
	}
	wg.Wait()
}
