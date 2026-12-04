package identity

import (
	"bytes"
	"testing"
)

func TestPseudoSecretStable(t *testing.T) {
	a := PseudoSecret("Linux|5.10.189-android13|#1 SMP|aarch64", "localhost", 10272)
	b := PseudoSecret("Linux|5.10.189-android13|#1 SMP|aarch64", "localhost", 10272)
	if !bytes.Equal(a, b) {
		t.Fatalf("same dimensions produced different secrets:\n%q\n%q", a, b)
	}
	if !bytes.HasPrefix(a, []byte("she11-pseudo-v1:")) {
		t.Fatalf("missing version prefix: %q", a)
	}
	if id := ClientID(a); len(id) != 8 {
		t.Fatalf("ClientID length = %d, want 8", len(id))
	}
}

func TestPseudoSecretDistinguishesUIDAndUname(t *testing.T) {
	base := PseudoSecret("Linux|5.10|x|aarch64", "localhost", 10272)
	otherUID := PseudoSecret("Linux|5.10|x|aarch64", "localhost", 10384)
	otherUname := PseudoSecret("Linux|5.15|y|aarch64", "localhost", 10272)
	if bytes.Equal(base, otherUID) {
		t.Fatal("UID is not part of the pseudo secret")
	}
	if bytes.Equal(base, otherUname) {
		t.Fatal("uname dimensions are not part of the pseudo secret")
	}
}
