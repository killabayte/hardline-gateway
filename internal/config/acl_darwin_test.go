package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// grant adds an entry to the access control list of a file or a directory.
func grant(t *testing.T, path, entry string) {
	t.Helper()
	if out, err := exec.Command("/bin/chmod", "+a", entry, path).CombinedOutput(); err != nil {
		t.Fatalf("chmod +a %q: %v: %s", entry, err, out)
	}
}

func holdsNothing(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("the directory holds %s, want nothing", e.Name())
	}
}

// A file of mode 0600 that an access control list opens to others is not
// private.
func TestLoadRefusesAnAccessControlList(t *testing.T) {
	for _, entry := range []string{"everyone allow read", "everyone allow write", "everyone deny delete"} {
		t.Run(entry, func(t *testing.T) {
			content := trial(nil)
			path := private(t, content)
			if _, err := Load(path); err != nil {
				t.Fatalf("before the entry: %v", err)
			}
			grant(t, path, entry)

			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), "access control list") || !strings.Contains(err.Error(), "chmod -N") {
				t.Fatalf("Load = %v, want a refusal for the access control list", err)
			}
			if perm(t, path) != 0o600 || read(t, path) != content {
				t.Error("Load changed the file")
			}

			// An addition does not touch such a file either.
			err = AddRepository(path, "second", "workspace/other", nil)
			if err == nil || !strings.Contains(err.Error(), "access control list") {
				t.Fatalf("AddRepository = %v, want a refusal for the access control list", err)
			}
			if read(t, path) != content {
				t.Error("AddRepository changed the file")
			}
			onlyConfig(t, filepath.Dir(path))

			// Without the list the same file is accepted again.
			if out, err := exec.Command("/bin/chmod", "-N", path).CombinedOutput(); err != nil {
				t.Fatalf("chmod -N: %v: %s", err, out)
			}
			if _, err := Load(path); err != nil {
				t.Errorf("after the list is removed: %v", err)
			}
		})
	}
}

// A directory can pass an entry on to every file created in it. Then a new
// file of mode 0600 is open to others, and nothing may be written there.
func TestNothingIsWrittenWhereNewFilesInheritAccess(t *testing.T) {
	const inherited = "everyone allow read,file_inherit"

	t.Run("create", func(t *testing.T) {
		dir := t.TempDir()
		grant(t, dir, inherited)
		err := Create(filepath.Join(dir, "config.json"))
		if err == nil || !strings.Contains(err.Error(), "access control list") || !strings.Contains(err.Error(), "nothing was written") {
			t.Fatalf("Create = %v, want a refusal for the access control list", err)
		}
		holdsNothing(t, dir)
	})
	t.Run("add to a new configuration", func(t *testing.T) {
		dir := t.TempDir()
		grant(t, dir, inherited)
		err := AddRepository(filepath.Join(dir, "config.json"), "trial", "workspace/disposable-repo", nil)
		if err == nil || !strings.Contains(err.Error(), "access control list") {
			t.Fatalf("AddRepository = %v, want a refusal for the access control list", err)
		}
		holdsNothing(t, dir)
	})
	t.Run("add to an existing configuration", func(t *testing.T) {
		// The configuration was written before the directory got its entry,
		// so the file itself is private. Its replacement would not be.
		content := trial(map[string]string{"mode": `"live"`})
		path := private(t, content)
		dir := filepath.Dir(path)
		grant(t, dir, inherited)
		if _, err := Load(path); err != nil {
			t.Fatalf("the existing configuration does not load: %v", err)
		}
		err := AddRepository(path, "second", "workspace/other", nil)
		if err == nil || !strings.Contains(err.Error(), "access control list") || !strings.Contains(err.Error(), "nothing was written") {
			t.Fatalf("AddRepository = %v, want a refusal for the access control list", err)
		}
		if read(t, path) != content || perm(t, path) != 0o600 {
			t.Error("the configuration was changed")
		}
		if _, err := Load(path); err != nil {
			t.Errorf("the configuration no longer loads: %v", err)
		}
		onlyConfig(t, dir)
	})
}
