package server

import "testing"

func TestPasswordOKRejectsEmptyConfiguredPassword(t *testing.T) {
	s := &Server{}
	// TOML mode can leave the password empty; neither an empty nor a guessed
	// value may authenticate.
	for _, got := range []string{"", "guess"} {
		if s.passwordOK(got) {
			t.Fatalf("passwordOK(%q) = true with empty configured password", got)
		}
	}

	s.cfg.Auth.CommanderPassword = "secret"
	if !s.passwordOK("secret") {
		t.Fatal("correct password rejected")
	}
	if s.passwordOK("") || s.passwordOK("wrong") {
		t.Fatal("wrong password accepted")
	}
}
