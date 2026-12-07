package commander

import "testing"

func TestResolveServersByAlias(t *testing.T) {
	cfg := Config{}
	cfg.Servers = []ServerConf{
		{Name: "ghost", Addr: "ghost.example:3000", Password: "pw-ghost"},
		{Name: "cn-relay", Addr: "cn.example:3000", Password: "pw-cn"},
	}
	c := &Commander{cfg: cfg}

	t.Run("alias", func(t *testing.T) {
		got := c.ResolveServers([]string{"cn-relay"})
		if len(got) != 1 || got[0] != cfg.Servers[1] {
			t.Fatalf("ResolveServers(cn-relay) = %+v", got)
		}
	})

	t.Run("alias with whitespace", func(t *testing.T) {
		got := c.ResolveServers([]string{"  ghost  "})
		if len(got) != 1 || got[0] != cfg.Servers[0] {
			t.Fatalf("ResolveServers(ghost) = %+v", got)
		}
	})

	t.Run("legacy pass-addr", func(t *testing.T) {
		got := c.ResolveServers([]string{"Passw0rd:relay.example:3000"})
		want := ServerConf{Name: "s1", Addr: "relay.example:3000", Password: "Passw0rd"}
		if len(got) != 1 || got[0] != want {
			t.Fatalf("ResolveServers(PASS:ADDR) = %+v, want %+v", got, want)
		}
	})

	t.Run("mixed", func(t *testing.T) {
		got := c.ResolveServers([]string{"ghost", "pw:other.example:3000", "cn-relay"})
		if len(got) != 3 {
			t.Fatalf("mixed len = %d, want 3: %+v", len(got), got)
		}
		if got[0] != cfg.Servers[0] || got[1].Addr != "other.example:3000" || got[2] != cfg.Servers[1] {
			t.Fatalf("mixed order/values = %+v", got)
		}
	})

	t.Run("unknown alias is skipped", func(t *testing.T) {
		if got := c.ResolveServers([]string{"nope"}); len(got) != 0 {
			t.Fatalf("unknown alias produced servers: %+v", got)
		}
	})

	t.Run("no inline uses all config servers", func(t *testing.T) {
		got := c.ResolveServers(nil)
		if len(got) != 2 || got[0] != cfg.Servers[0] || got[1] != cfg.Servers[1] {
			t.Fatalf("default servers = %+v", got)
		}
	})
}
