package main

import (
	"strings"
	"testing"
)

// Un export EditThisCookie complet : seuls les cookies kick.com utiles restent,
// et le bearer est session_token url-decode.
func TestSortCookies(t *testing.T) {
	raw := []byte(`[
	 {"domain":".kick.com","name":"__cf_bm","value":"cf"},
	 {"domain":".kick.com","name":"__stripe_mid","value":"x"},
	 {"domain":".kick.com","name":"OptanonConsent","value":"x"},
	 {"domain":".kick.com","name":"session_token","value":"123%7Cabc"},
	 {"domain":"kick.com","name":"KP_UIDz","value":"k"},
	 {"domain":"kick.com","name":"muxData","value":"x"},
	 {"domain":".example.com","name":"session_token","value":"999%7Cevil"}]`)
	bearer, kept, dropped, err := sortCookies(raw)
	if err != nil || bearer != "123|abc" {
		t.Fatalf("bearer %q err %v", bearer, err)
	}
	if len(kept) != 3 || len(dropped) != 4 || !strings.Contains(strings.Join(dropped, ","), "__stripe_mid") {
		t.Fatalf("tri: kept %+v dropped %v", kept, dropped)
	}
	if _, _, _, err := sortCookies([]byte(`[{"domain":".kick.com","name":"__cf_bm","value":"cf"}]`)); err == nil {
		t.Fatal("export sans session_token accepte")
	}
}
