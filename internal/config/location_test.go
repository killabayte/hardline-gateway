//go:build darwin || linux

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// twoPlaces makes two directories with the same configuration in each and a
// symbolic link that leads to the first. It returns the path through the
// link, the two files and a function that turns the link to the second.
func twoPlaces(t *testing.T, content string) (through, first, second string, turn func()) {
	t.Helper()
	root := t.TempDir()
	a, b, link := filepath.Join(root, "a"), filepath.Join(root, "b"), filepath.Join(root, "current")
	for _, dir := range []string{a, b} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	turn = func() {
		t.Helper()
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(b, link); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(link, "config.json"), filepath.Join(a, "config.json"), filepath.Join(b, "config.json"), turn
}

// A configuration is its content and its place. What a command found, and
// the credential it chose, belong to the place the configuration was loaded
// from. When the path leads elsewhere by the time of the write, nothing is
// stored and nothing is written, although the file there says the same.
func TestBindRefusesAPathThatLeadsElsewhere(t *testing.T) {
	t.Run("bind", func(t *testing.T) {
		through, first, second, turn := twoPlaces(t, unbound())
		snapshot, err := Load(through)
		if err != nil {
			t.Fatal(err)
		}
		if want, _ := Location(first); snapshot.Location() != want || snapshot.Path() != through {
			t.Fatalf("loaded from %q under the path %q, want the location %q", snapshot.Location(), snapshot.Path(), want)
		}
		turn()
		err = Bind(snapshot, Bindings{Account: actor, Repositories: map[string]string{"trial": repoID}}, never(t))
		if !errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "leads to another place") {
			t.Fatalf("Bind = %v, want ErrChanged for the place", err)
		}
		for _, file := range []string{first, second} {
			if read(t, file) != unbound() {
				t.Errorf("%s was changed", file)
			}
			onlyConfig(t, filepath.Dir(file))
		}
	})
	t.Run("add a bound repository", func(t *testing.T) {
		through, first, second, turn := twoPlaces(t, trial(nil))
		snapshot, err := Load(through)
		if err != nil {
			t.Fatal(err)
		}
		turn()
		err = AddBoundRepository(snapshot, "second", "workspace/other", otherID, nil)
		if !errors.Is(err, ErrChanged) {
			t.Fatalf("AddBoundRepository = %v, want ErrChanged", err)
		}
		for _, file := range []string{first, second} {
			if read(t, file) != trial(nil) {
				t.Errorf("%s was changed", file)
			}
			onlyConfig(t, filepath.Dir(file))
		}
	})
	t.Run("the path leads there again", func(t *testing.T) {
		through, first, second, turn := twoPlaces(t, unbound())
		turn()
		snapshot, err := Load(through)
		if err != nil {
			t.Fatal(err)
		}
		if err := Bind(snapshot, Bindings{Account: actor, Repositories: map[string]string{"trial": repoID}}, nil); err != nil {
			t.Fatalf("Bind = %v", err)
		}
		// Written where it was loaded from, and nowhere else.
		if read(t, first) != unbound() || !strings.Contains(read(t, second), repoID) {
			t.Error("the identities were not recorded in the file behind the link alone")
		}
	})
	t.Run("the write goes to the place that was checked", func(t *testing.T) {
		through, first, second, turn := twoPlaces(t, unbound())
		snapshot, err := Load(through)
		if err != nil {
			t.Fatal(err)
		}
		// The link turns after the check under the lock, while the
		// credential is stored for the first place.
		err = Bind(snapshot, Bindings{Account: actor, Repositories: map[string]string{"trial": repoID}}, func() error {
			if !lockedElsewhere(t, filepath.Dir(first)) {
				t.Error("the lock is not held at the place that was loaded")
			}
			turn()
			return nil
		})
		if err != nil {
			t.Fatalf("Bind = %v", err)
		}
		if !strings.Contains(read(t, first), repoID) || read(t, second) != unbound() {
			t.Error("the identities were written where the path leads now, and not where the credential was stored for")
		}
		for _, file := range []string{first, second} {
			onlyConfig(t, filepath.Dir(file))
		}
	})
	t.Run("the lock is taken at the place that was loaded", func(t *testing.T) {
		through, first, _, turn := twoPlaces(t, unbound())
		snapshot, err := Load(through)
		if err != nil {
			t.Fatal(err)
		}
		turn()
		unlock, _, err := reopen(snapshot)
		if err == nil {
			unlock()
			t.Fatal("reopen accepted a path that leads elsewhere")
		}
		if lockedElsewhere(t, filepath.Dir(first)) {
			t.Error("the lock is still held after the refusal")
		}
	})
}

// insensitive reports whether the volume of dir takes two spellings of a
// name for one file.
func insensitive(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "probe.txt")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(probe)
	a, err := os.Stat(probe)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(filepath.Join(dir, "PROBE.TXT"))
	return err == nil && os.SameFile(a, b)
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// One file has one location, however its name is spelled, and two files
// have two. What counts as one file is for the volume to say: most volumes
// of macOS take "CONFIG.JSON" and "config.json" for one name, and a volume
// of Linux takes them for two.
func TestLocationIsSpelledAsTheVolumeSpellsIt(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "Mixed")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "config.json")
	if err := os.WriteFile(file, []byte(unbound()), 0o600); err != nil {
		t.Fatal(err)
	}
	spellings := []string{
		filepath.Join(root, "Mixed", "CONFIG.JSON"),
		filepath.Join(root, "MIXED", "config.json"),
		filepath.Join(root, "mixed", "Config.Json"),
	}

	if !insensitive(t, root) {
		// Every spelling is a file of its own, or no file at all.
		other := filepath.Join(dir, "CONFIG.JSON")
		if err := os.WriteFile(other, []byte(trial(nil)), 0o600); err != nil {
			t.Fatal(err)
		}
		one, err1 := Load(file)
		two, err2 := Load(other)
		if err1 != nil || err2 != nil {
			t.Fatalf("Load = %v, %v", err1, err2)
		}
		if one.Location() == two.Location() || one.Location() != file || two.Location() != other {
			t.Errorf("two files have the locations %q and %q", one.Location(), two.Location())
		}
		if one.Account().ActorID() != "" || two.Account().ActorID() == "" {
			t.Error("a configuration was read from the file of the other spelling")
		}
		for _, path := range spellings[1:] {
			if _, err := Load(path); err == nil {
				t.Errorf("Load(%q) found a configuration in a directory that is not there", path)
			}
		}
		return
	}

	for _, path := range append(spellings, file) {
		if got, err := Location(path); err != nil || got != file {
			t.Errorf("Location(%q) = %q, %v; want %q", path, got, err, file)
		}
		cfg, err := Load(path)
		if err != nil || cfg.Location() != file || cfg.Path() != path {
			t.Errorf("Load(%q) has the location %q and the path %q (%v)", path, cfg.Location(), cfg.Path(), err)
		}
	}
	// A file that is not there yet is spelled as it is asked for, in the
	// directory as the volume spells it.
	if got, err := Location(filepath.Join(root, "MIXED", "New.JSON")); err != nil || got != filepath.Join(dir, "New.JSON") {
		t.Errorf("the location of a new file = %q, %v", got, err)
	}
	// Another file is another location.
	if err := os.WriteFile(filepath.Join(dir, "other.json"), []byte(unbound()), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Location(filepath.Join(dir, "OTHER.json")); err != nil || got != filepath.Join(dir, "other.json") {
		t.Errorf("the location of a second file = %q, %v", got, err)
	}
	// A second name of the same file is not another spelling of the first.
	if err := os.Link(file, filepath.Join(dir, "second.json")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		filepath.Join(dir, "second.json"): filepath.Join(dir, "second.json"),
		filepath.Join(dir, "SECOND.JSON"): filepath.Join(dir, "second.json"),
		filepath.Join(dir, "CONFIG.json"): file,
	} {
		if got, err := Location(path); err != nil || got != want {
			t.Errorf("Location(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
	for _, name := range []string{"second.json", "other.json"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}

	// A write through another spelling keeps the name of the file, and with
	// it the location that the stored credential belongs to.
	if err := AddRepository(spellings[0], "second", "workspace/other", nil); err != nil {
		t.Fatalf("AddRepository = %v", err)
	}
	snapshot, err := Load(spellings[2])
	if err != nil {
		t.Fatal(err)
	}
	if err := Bind(snapshot, Bindings{Account: actor, Repositories: map[string]string{"trial": repoID}}, nil); err != nil {
		t.Fatalf("Bind = %v", err)
	}
	snapshot, err = Load(spellings[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := AddBoundRepository(snapshot, "third", "workspace/third", strangerID, nil); err != nil {
		t.Fatalf("AddBoundRepository = %v", err)
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "config.json" {
		t.Errorf("the directory holds %v after three writes, want config.json under its first name", got)
	}
	if got := names(t, root); len(got) != 1 || got[0] != "Mixed" {
		t.Errorf("the directories are %v, want Mixed alone", got)
	}
	after, err := Load(file)
	if err != nil || after.Location() != file || len(after.Repositories()) != 3 || after.Account().ActorID() != actor {
		t.Errorf("after the writes the location is %q with %d repositories (%v)", after.Location(), len(after.Repositories()), err)
	}
}

// passing lets the first calls of the check of the owner pass and fails the
// ones after them, as if the file changed hands at that moment.
func passing(t *testing.T, calls int) {
	t.Helper()
	real := currentUID
	t.Cleanup(func() { currentUID = real })
	currentUID = func() int {
		calls--
		if calls < 0 {
			return real() + 1
		}
		return real()
	}
}

// The new configuration is in place and reading it back fails. That is not
// a failure to write: the file was changed, and the error says so in a way a
// caller can tell from every other one.
func TestAWriteThatCannotBeReadBackIsNotReportedAsNoWrite(t *testing.T) {
	check := func(t *testing.T, err error) {
		t.Helper()
		if !errors.Is(err, ErrUnverified) || errors.Is(err, ErrChanged) || errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the error = %v, want ErrUnverified alone", err)
		}
		if !strings.Contains(err.Error(), "was written") || !strings.Contains(err.Error(), "not owned by the current user") {
			t.Errorf("the error does not say what happened: %v", err)
		}
	}
	t.Run("bind", func(t *testing.T) {
		snapshot, path := loaded(t, unbound())
		stored := 0
		passing(t, 2) // the file under the lock, then the new file before it is put in place
		err := Bind(snapshot, Bindings{Account: actor, Repositories: map[string]string{"trial": repoID}}, func() error { stored++; return nil })
		check(t, err)
		if now := read(t, path); now == unbound() || !strings.Contains(now, actor) || !strings.Contains(now, repoID) {
			t.Error("the identities are not in the file")
		}
		if stored != 1 {
			t.Errorf("the credential was stored %d times", stored)
		}
		onlyConfig(t, filepath.Dir(path))
	})
	t.Run("add a bound repository", func(t *testing.T) {
		snapshot, path := loaded(t, trial(nil))
		passing(t, 2)
		check(t, AddBoundRepository(snapshot, "second", "workspace/other", otherID, nil))
		if !strings.Contains(read(t, path), otherID) {
			t.Error("the repository is not in the file")
		}
		onlyConfig(t, filepath.Dir(path))
	})
	t.Run("add a repository", func(t *testing.T) {
		path := private(t, unbound())
		passing(t, 2)
		check(t, AddRepository(path, "second", "workspace/other", nil))
		if !strings.Contains(read(t, path), "workspace/other") {
			t.Error("the repository is not in the file")
		}
		onlyConfig(t, filepath.Dir(path))
	})
	t.Run("add a repository to a new configuration", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.json")
		passing(t, 1)
		check(t, AddRepository(path, "trial", "workspace/disposable-repo", nil))
		if !strings.Contains(read(t, path), "workspace/disposable-repo") {
			t.Error("the configuration was not created")
		}
		onlyConfig(t, filepath.Dir(path))
	})
	t.Run("create", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.json")
		passing(t, 1)
		check(t, Create(path))
		if read(t, path) == "" {
			t.Error("the configuration was not created")
		}
		onlyConfig(t, filepath.Dir(path))
	})
	t.Run("a failure before the write is none of this", func(t *testing.T) {
		snapshot, path := loaded(t, unbound())
		passing(t, 1) // the new file is refused before it is put in place
		err := Bind(snapshot, Bindings{Account: actor}, nil)
		if err == nil || errors.Is(err, ErrUnverified) || !strings.Contains(err.Error(), "nothing was written") {
			t.Fatalf("Bind = %v, want a failure that wrote nothing", err)
		}
		if read(t, path) != unbound() {
			t.Error("the configuration was changed")
		}
		onlyConfig(t, filepath.Dir(path))
	})
}
