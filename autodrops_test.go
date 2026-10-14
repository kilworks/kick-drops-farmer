package main

import (
	"encoding/json"
	"testing"
	"time"
)

// Fortnite reclame, Crypto a 252/300, Warzone hors delai, ED'S DROP expire :
// seule Crypto reste, avec ses chaines et sa categorie.
func TestBuildAutoTargets(t *testing.T) {
	now := time.Date(2026, 10, 14, 15, 40, 0, 0, time.UTC)
	var camps []dropCampaign
	err := json.Unmarshal([]byte(`[
	 {"id":"fn","name":"Fortnite","status":"active","starts_at":"2026-10-09T00:00:00Z","ends_at":"2026-10-23T00:00:00Z",
	  "category":{"id":3},"channels":[],"rewards":[{"id":"llama","name":"Llama Emote","required_units":600}]},
	 {"id":"moon","name":"Crypto Trading","status":"active","starts_at":"2026-10-13T13:30:00Z","ends_at":"2026-10-27T12:30:00Z",
	  "category":{"id":320},"channels":[{"slug":"chan-a"},{"slug":"chan-b"}],
	  "rewards":[{"id":"m1","name":"1000X","required_units":60},{"id":"m3","name":"Moon Emote","required_units":300}]},
	 {"id":"wz","name":"Warzone","status":"active","starts_at":"2026-10-09T00:00:00Z","ends_at":"2026-10-14T16:00:00Z",
	  "rewards":[{"id":"crate","name":"Crate","required_units":180,"category_id":754}]},
	 {"id":"ed","name":"ED'S DROP","status":"expired","starts_at":"2026-04-29T00:00:00Z","ends_at":"2026-05-06T00:00:00Z",
	  "rewards":[{"id":"e","name":"entry","required_units":60}]}]`), &camps)
	if err != nil {
		t.Fatal(err)
	}
	prog := map[string]dropProgress{
		"fn":   {Units: 600, Claimed: map[string]bool{"llama": true}},
		"moon": {Units: 252, Claimed: map[string]bool{"m1": true}},
		"wz":   {Units: 28, Claimed: map[string]bool{}},
	}
	got, rows := buildAutoPlan(camps, prog, now, dropPrefs{})
	if len(got) != 1 || got[0].Name != "Crypto Trading" || got[0].Left != 48 || got[0].CategoryID != 320 || got[0].Channels[0] != "chan-a" {
		t.Fatalf("cibles auto: %+v", got)
	}
	// Categorie absente de la campagne : reprise sur la recompense.
	prog["wz"] = dropProgress{Units: 170}
	// Fortnite reste visible a l'ecran comme terminee, Warzone hors delai.
	if len(rows) != 3 || rows[0].Name != "Crypto Trading" || rows[0].Rank != 0 || rows[1].State != "hors delai" || rows[2].State != "terminee" {
		t.Fatalf("lignes ecran: %+v", rows)
	}
	if got, _ = buildAutoPlan(camps, prog, now, dropPrefs{}); len(got) != 2 || got[0].Name != "Warzone" || got[0].CategoryID != 754 {
		t.Fatalf("tri ou categorie: %+v", got)
	}
	// Priorite nommee : Crypto passe devant Warzone malgre plus de minutes.
	if got, _ = buildAutoPlan(camps, prog, now, dropPrefs{Priority: []string{"crypto", "warcraft"}}); got[0].Name != "Crypto Trading" {
		t.Fatalf("priorite ignoree: %+v", got)
	}
	// Refusee : plus une cible, mais toujours listee pour pouvoir la reautoriser.
	got, rows = buildAutoPlan(camps, prog, now, dropPrefs{Exclude: []string{"Crypto Trading"}})
	if len(got) != 1 || got[0].Name != "Warzone" || rows[len(rows)-1].State == "" {
		t.Fatalf("refus ignore: %+v", got)
	}
	refused := false
	for _, r := range rows {
		refused = refused || (r.Name == "Crypto Trading" && r.State == "refusee" && r.Rank == -1)
	}
	if !refused {
		t.Fatalf("campagne refusee absente de l'ecran: %+v", rows)
	}
}
