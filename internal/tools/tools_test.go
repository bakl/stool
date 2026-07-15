package tools

import "testing"

func TestSubstitute(t *testing.T) {
	script := `domain="{{domain}}"; all="{{domains}}"; host="{{host}}"; ip="{{ip}}"`
	got := Substitute(script, Placeholders{
		Domain: "a.com", Domains: "a.com b.com", Host: "prod1", IP: "1.2.3.4",
	})
	want := `domain="a.com"; all="a.com b.com"; host="prod1"; ip="1.2.3.4"`
	if got != want {
		t.Fatalf("Substitute:\n got %q\nwant %q", got, want)
	}
}

func TestSubstituteEmptyValues(t *testing.T) {
	// Unset placeholders become empty strings, not left as literal tokens.
	got := Substitute(`x="{{host}}"`, Placeholders{Domain: "a.com"})
	if got != `x=""` {
		t.Fatalf("expected empty host substitution, got %q", got)
	}
}
