package main

// Rapport quotidien des recompenses, pousse sur le canal d'alerte (Telegram via
// CLAWD_ALERT_URL, meme mecanisme que watchStalls). Pas de tableau de bord : le
// rapport vient a soi, on ne va pas le chercher.
//
// Une fois par jour UTC, on resume la veille (jour complet, tous les claims
// tombes): par compte la rarete gagnee, ou "non reclame". L'etat "deja rapporte"
// tient dans un fichier pour survivre aux redemarrages sans repousser.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func lastReportPath() string {
	return filepath.Join(filepath.Dir(accountsPath()), ".last_report")
}

func readLastReport() string {
	b, err := os.ReadFile(lastReportPath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeLastReport(date string) {
	os.WriteFile(lastReportPath(), []byte(date+"\n"), 0600)
}

// claimsForDate lit le journal et rend, pour la date donnee, compte -> rarete.
func claimsForDate(date string) map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile(claimLedgerPath())
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		if line == "" {
			continue
		}
		var r claimRecord
		if json.Unmarshal([]byte(line), &r) == nil && r.Date == date {
			out[r.Account] = r.Rarity
		}
	}
	return out
}

// buildReport formate le rapport de la date pour tous les comptes connus.
func buildReport(date string) string {
	got := claimsForDate(date)
	accs, _ := loadAccounts()

	var names []string
	for _, a := range accs {
		names = append(names, a.Name)
	}
	sort.Strings(names)

	tally := map[string]int{}
	claimed := 0
	var lines []string
	for _, n := range names {
		if r, ok := got[n]; ok {
			claimed++
			tally[r]++
			lines = append(lines, fmt.Sprintf("- %s : %s", n, r))
		} else {
			lines = append(lines, fmt.Sprintf("- %s : non reclame", n))
		}
	}

	// ordre de rarete du plus rare au plus commun pour le resume
	order := []string{"mythic", "legendary", "epic", "rare", "uncommon", "common"}
	var rar []string
	for _, r := range order {
		if tally[r] > 0 {
			rar = append(rar, fmt.Sprintf("%s x%d", r, tally[r]))
		}
	}
	summary := "aucune"
	if len(rar) > 0 {
		summary = strings.Join(rar, ", ")
	}

	return fmt.Sprintf("Recompenses %s\n%s\nTotal: %d/%d reclames | %s",
		date, strings.Join(lines, "\n"), claimed, len(names), summary)
}

// reportLoop pousse le rapport de la veille une fois par jour UTC.
func reportLoop() {
	for {
		yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
		if readLastReport() != yesterday {
			postAlert(buildReport(yesterday))
			writeLastReport(yesterday)
		}
		time.Sleep(30 * time.Minute)
	}
}
