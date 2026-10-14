package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
)

// keptCookies : ce dont Kick a besoin pour un spectateur connecte. Le reste
// d'un export navigateur (Stripe, OneTrust, Mux, preferences d'affichage)
// n'apporte rien et n'a pas a trainer dans accounts.json.
var keptCookies = map[string]bool{
	"session_token": true, "kick_session": true, "XSRF-TOKEN": true,
	"__cf_bm": true, "_cfuvid": true, "_iidt": true,
	"KP_UIDz": true, "KP_UIDz-ssn": true, "kick:ip-country:v1": true,
}

type exportedCookie struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Value  string `json:"value"`
}

// sortCookies garde les cookies kick.com utiles d'un export EditThisCookie ou
// Cookie-Editor (tableau d'objets) et en tire le bearer : session_token
// url-decode.
func sortCookies(raw []byte) (bearer string, kept []cookie, dropped []string, err error) {
	var all []exportedCookie
	if err = json.Unmarshal(raw, &all); err != nil {
		return "", nil, nil, fmt.Errorf("not a cookie export (JSON array expected): %w", err)
	}
	for _, c := range all {
		if !strings.HasSuffix(strings.TrimPrefix(c.Domain, "."), "kick.com") || !keptCookies[c.Name] {
			dropped = append(dropped, c.Name)
			continue
		}
		kept = append(kept, cookie{Name: c.Name, Value: c.Value})
		if c.Name == "session_token" {
			bearer, _ = url.QueryUnescape(c.Value)
		}
	}
	if bearer == "" {
		return "", nil, dropped, errors.New("no session_token in the export: export the cookies while logged in on kick.com")
	}
	sort.Strings(dropped)
	return bearer, kept, dropped, nil
}

// importAccount ajoute ou met a jour le compte name dans accounts.json a partir
// d'un export de cookies. Les champs inconnus des autres comptes sont gardes
// tels quels (lecture en map, pas en struct).
func importAccount(exportPath, name string) error {
	raw, err := os.ReadFile(exportPath)
	if err != nil {
		return err
	}
	bearer, kept, dropped, err := sortCookies(raw)
	if err != nil {
		return err
	}
	var accs []map[string]any
	if b, err := os.ReadFile(accountsPath()); err == nil {
		if err := json.Unmarshal(b, &accs); err != nil {
			return fmt.Errorf("%s: %w", accountsPath(), err)
		}
	}
	var acc map[string]any
	for _, a := range accs {
		if a["name"] == name {
			acc = a
		}
	}
	if acc == nil {
		// Nouveau compte : drops en mode auto d'emblee, c'est l'usage attendu.
		acc = map[string]any{"name": name, "auto_drops": true}
		accs = append(accs, acc)
	}
	acc["bearer"] = bearer
	acc["cookies"] = kept
	out, _ := json.MarshalIndent(accs, "", "  ")
	if err := os.WriteFile(accountsPath(), out, 0o600); err != nil {
		return err
	}
	fmt.Printf("Account %q saved to %s\n", name, accountsPath())
	fmt.Printf("  kept %d cookies, dropped %d (%s)\n", len(kept), len(dropped), strings.Join(dropped, ", "))
	return nil
}
