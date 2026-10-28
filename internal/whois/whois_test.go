package whois

import (
	"testing"
	"time"
)

func TestLookupSkipsNonPublicAddresses(t *testing.T) {
	// Registries know nothing about private/loopback space — asking them is
	// a pointless network round-trip (and a hang when offline).
	t.Setenv("HOME", t.TempDir())
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "192.168.0.10", "::1", "fe80::1"} {
		start := time.Now()
		info, err := Lookup(ip)
		if err != nil || !info.Empty() {
			t.Errorf("%s: info=%+v err=%v", ip, info, err)
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Errorf("%s: lookup hit the network", ip)
		}
	}
}
