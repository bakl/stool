package secrets

import (
	"os"
	"testing"
)

// TestMain points HOME at a throwaway directory for the whole package, so
// a test that forgets t.Setenv("HOME", …) still can't reach the real
// ~/.config/stool or ~/.ssh/config.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "stool-test-home-")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
