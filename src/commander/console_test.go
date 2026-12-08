package commander

import "testing"

func TestConsoleIDIsStableWithinProcess(t *testing.T) {
	id := ConsoleID()
	if id == "" {
		t.Fatal("console id must not be empty")
	}
	if id != consoleID {
		t.Fatalf("ConsoleID() = %q, package id = %q", id, consoleID)
	}
	if len(id) < 8 {
		t.Fatalf("console id %q is too short to be unique", id)
	}
	if again := ConsoleID(); again != id {
		t.Fatalf("console id changed within a process: %q -> %q", id, again)
	}
}
