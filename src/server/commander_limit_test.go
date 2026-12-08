package server

import "testing"

func limitServer(maxConsoles, maxConns int) *Server {
	s := &Server{consoles: map[string]int{}}
	s.cfg.Limits.MaxCommander = maxConsoles
	s.cfg.Limits.MaxCommanderConns = maxConns
	return s
}

func TestAcquireConsoleCountsConsolesNotSockets(t *testing.T) {
	s := limitServer(2, 0)

	releaseA1, ok := s.acquireConsole("webui-a")
	if !ok {
		t.Fatal("first console should fit")
	}
	releaseA2, ok := s.acquireConsole("webui-a")
	if !ok {
		t.Fatal("a second socket of the same console must fit")
	}
	releaseB, ok := s.acquireConsole("webui-b")
	if !ok {
		t.Fatal("a second distinct console should fit")
	}
	if _, ok := s.acquireConsole("webui-c"); ok {
		t.Fatal("a third distinct console must be rejected")
	}
	if len(s.consoles) != 2 {
		t.Fatalf("tracked consoles = %d, want 2", len(s.consoles))
	}

	releaseA1()
	releaseA2()
	if _, ok := s.acquireConsole("webui-c"); !ok {
		t.Fatal("releasing all sockets of a console must free its slot")
	}
	releaseB()
	releaseA1() // double release must not corrupt the count
}

func TestReleaseConsoleKeepsOtherSockets(t *testing.T) {
	s := limitServer(1, 0)
	release1, _ := s.acquireConsole("webui-a")
	release2, _ := s.acquireConsole("webui-a")
	release1()
	if got := s.consoles["webui-a"]; got != 1 {
		t.Fatalf("console sockets = %d, want 1", got)
	}
	release2()
	if _, ok := s.consoles["webui-a"]; ok {
		t.Fatal("console should be removed after its last socket closes")
	}
}

func TestReserveCommanderConnCap(t *testing.T) {
	s := limitServer(0, 2)
	if !s.reserveCommanderConn() || !s.reserveCommanderConn() {
		t.Fatal("first two sockets should fit")
	}
	if s.reserveCommanderConn() {
		t.Fatal("third socket must be rejected")
	}
	s.commanderConns.Add(-1)
	if !s.reserveCommanderConn() {
		t.Fatal("a freed socket slot should be reusable")
	}
}

func TestReserveCommanderConnUnlimited(t *testing.T) {
	s := limitServer(0, 0)
	for i := 0; i < 100; i++ {
		if !s.reserveCommanderConn() {
			t.Fatalf("unlimited cap rejected at %d", i)
		}
	}
}
