package commander

import (
	"context"
	"testing"
	"time"

	"she11/src/shared/dnsx"
)

func TestLookupNetIPUsesBuildTimeResolver(t *testing.T) {
	// A dead plaintext resolver must produce an error: the commander must not
	// silently fall back to system DNS unless --allow-dns-fallback was built in.
	c := &Commander{resv: &dnsx.Resolver{
		Plain:   []string{"127.0.0.1:1"},
		Timeout: 200 * time.Millisecond,
	}}
	// Use a reserved name that cannot be answered from /etc/hosts: "localhost"
	// is resolved locally before any DNS query, so it never exercises the
	// injected dead resolver and makes this test depend on the host's hosts file.
	if _, err := c.lookupNetIP(context.Background(), "ip", "example.invalid"); err == nil {
		t.Fatal("injected resolver failure unexpectedly fell back to system DNS")
	}

	// Directly constructed Commanders (tests) keep the old system-DNS path.
	plain := &Commander{}
	addrs, err := plain.lookupNetIP(context.Background(), "ip", "localhost")
	if err != nil || len(addrs) == 0 {
		t.Fatalf("nil resolver should use system DNS: addrs=%v err=%v", addrs, err)
	}
}
