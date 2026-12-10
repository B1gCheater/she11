package proxyproto

import (
	"bytes"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	want := [][]byte{[]byte("one"), []byte("two"), bytes.Repeat([]byte{7}, 5000)}
	for _, p := range want {
		if err := WriteFrame(&buf, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range want {
		got, err := ReadFrame(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, p) {
			t.Fatalf("frame mismatch: %d vs %d bytes", len(got), len(p))
		}
	}
}

func TestFrameRejectsBadSize(t *testing.T) {
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0, 0})
	if _, err := ReadFrame(&buf); err == nil {
		t.Fatal("zero-length frame accepted")
	}
	buf.Reset()
	buf.Write([]byte{0x00, 0x40, 0x00, 0x00})
	if _, err := ReadFrame(&buf); err == nil {
		t.Fatal("oversized frame accepted")
	}
	if err := WriteFrame(&bytes.Buffer{}, make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("oversized write accepted")
	}
}
