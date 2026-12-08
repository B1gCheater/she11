package fileinspect

import "testing"

func TestRootsReturnsAtLeastOneDrive(t *testing.T) {
	res, err := Roots()
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Roots) == 0 {
		t.Fatal("no filesystem roots returned")
	}
	for _, root := range res.Roots {
		if root.Name == "" || root.Path == "" {
			t.Fatalf("incomplete root: %+v", root)
		}
		if root.Kind != KindDrive {
			t.Fatalf("root kind = %q, want %q", root.Kind, KindDrive)
		}
	}
}
