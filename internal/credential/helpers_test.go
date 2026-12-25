package credential

import (
	"os"
	"regexp"
	"testing"
)

var regexpSlot = regexp.MustCompile(`\Abitbucket-cloud-[0-9a-f]{64}\z`)

// unsetenv removes a variable for the rest of the test. t.Setenv has to be
// called for it first, which restores the value afterwards.
func unsetenv(t *testing.T, name string) {
	t.Helper()
	if err := os.Unsetenv(name); err != nil {
		t.Fatal(err)
	}
}
