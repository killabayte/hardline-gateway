package journal

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// An access control list opens a file whose mode is private, and a directory
// passes one on to what is created in it.
func TestAJournalWithAnAccessControlList(t *testing.T) {
	h := header(DryRun, nil)
	for name, entry := range map[string]string{"the file": "everyone allow read", "the directory": "everyone allow read,file_inherit"} {
		dir := filepath.Join(t.TempDir(), "journal")
		s := storeIn(dir, quick{})
		c := opened(t, s, h)
		must(t, c.Simulate(h))
		c.Close()
		path := map[string]string{"the file": fileOf(dir), "the directory": dir}[name]
		if out, err := exec.Command("/bin/chmod", "+a", entry, path).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		if _, err := s.Open(h.Plan.Key()); !errors.Is(err, ErrUnusable) || !strings.Contains(err.Error(), "access control list") {
			t.Errorf("%s: Open = %v", name, err)
		}
		if _, err := s.Read(h.Plan.Key().file()); !errors.Is(err, ErrUnusable) {
			t.Errorf("%s: Read = %v", name, err)
		}
	}
}
