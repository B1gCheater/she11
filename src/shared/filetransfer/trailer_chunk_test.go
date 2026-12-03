package filetransfer

import (
	"bytes"
	"io"
	"testing"
	"testing/iotest"
)

func TestTrailerReaderChunked(t *testing.T) {
	payload := bytes.Repeat([]byte("abcdef"), 5000)
	tw := NewTrailerWriter(&bytes.Buffer{})
	var buf bytes.Buffer
	tw2 := NewTrailerWriter(&buf)
	if _, err := tw2.Write(payload); err != nil { t.Fatal(err) }
	if err := tw2.Close(); err != nil { t.Fatal(err) }
	_ = tw

	for _, name := range []string{"onebyte", "half", "full"} {
		var r io.Reader
		switch name {
		case "onebyte":
			r = iotest.OneByteReader(bytes.NewReader(buf.Bytes()))
		case "half":
			r = iotest.HalfReader(bytes.NewReader(buf.Bytes()))
		default:
			r = bytes.NewReader(buf.Bytes())
		}
		tr := NewTrailerReader(r)
		got, err := io.ReadAll(tr)
		if err != nil { t.Fatalf("%s: read: %v", name, err) }
		if !bytes.Equal(got, payload) { t.Fatalf("%s: payload mismatch (%d vs %d)", name, len(got), len(payload)) }
		if err := tr.Finish(); err != nil { t.Fatalf("%s: finish: %v", name, err) }
	}
}
