package httpx

import (
	"strings"
	"testing"
)

func TestReadSSE(t *testing.T) {
	in := ": comment\nevent: a\ndata: {\"x\":1}\n\ndata: line1\ndata: line2\n\ndata: [DONE]\n\ndata: after\n\n"
	var got []string
	err := ReadSSE(strings.NewReader(in), func(ev, d string) error {
		got = append(got, ev+"|"+d)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != `a|{"x":1}` || got[1] != "|line1\nline2" {
		t.Fatalf("%q", got)
	}
}
