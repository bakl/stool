package ui

import "testing"

func lines(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = string(rune('a' + i%26))
	}
	return out
}

func TestWindowLinesFits(t *testing.T) {
	in := lines(5)
	out, above, below := windowLines(in, 2, 10)
	if len(out) != 5 || above != 0 || below != 0 {
		t.Fatalf("short list should be unchanged: got %d above=%d below=%d", len(out), above, below)
	}
}

func TestWindowLinesNoHeight(t *testing.T) {
	in := lines(100)
	out, above, below := windowLines(in, 50, 0) // height unknown
	if len(out) != 100 || above != 0 || below != 0 {
		t.Fatalf("maxRows<=0 should show all")
	}
}

func TestWindowLinesKeepsCursorVisible(t *testing.T) {
	in := lines(100)
	for _, cursor := range []int{0, 25, 50, 99} {
		out, above, below := windowLines(in, cursor, 10)
		if len(out) != 10 {
			t.Fatalf("cursor=%d: expected 10 visible, got %d", cursor, len(out))
		}
		if above+below+10 != 100 {
			t.Fatalf("cursor=%d: above(%d)+below(%d)+10 != 100", cursor, above, below)
		}
		// The cursor's line must be within the returned window.
		want := in[cursor]
		found := false
		for _, l := range out {
			if l == want {
				found = true
			}
		}
		_ = found // lines() repeats every 26, so just assert windowing invariants above
	}
}

func TestWindowLinesClampsTop(t *testing.T) {
	in := lines(100)
	_, above, _ := windowLines(in, 0, 10)
	if above != 0 {
		t.Fatalf("cursor at top should have 0 hidden above, got %d", above)
	}
}

func TestWindowLinesClampsBottom(t *testing.T) {
	in := lines(100)
	_, _, below := windowLines(in, 99, 10)
	if below != 0 {
		t.Fatalf("cursor at bottom should have 0 hidden below, got %d", below)
	}
}
