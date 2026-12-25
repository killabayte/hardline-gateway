//go:build darwin || linux

package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func perm(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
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

// onlyConfig fails the test when the directory holds anything but the
// configuration, such as a temporary file left behind.
func onlyConfig(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.json" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("the directory holds %v, want only config.json", names)
	}
}

func TestCreate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "hardline")
	path := filepath.Join(dir, "config.json")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	if got := perm(t, dir); got != 0o700 {
		t.Errorf("directory mode = %04o, want 0700", got)
	}
	if got := perm(t, path); got != 0o600 {
		t.Errorf("file mode = %04o, want 0600", got)
	}
	onlyConfig(t, dir)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Account()
	if a.Provider() != ProviderBitbucketCloud || a.Credential() != CredentialKeychain || a.ActorID() != "" {
		t.Errorf("account = %+v", a)
	}
	if len(cfg.repos) != 0 {
		t.Errorf("a new configuration has repositories: %v", cfg.repos)
	}
}

func TestCreateNeverReplaces(t *testing.T) {
	for name, existing := range map[string]string{
		"a valid configuration":    trial(map[string]string{"mode": `"live"`}),
		"an invalid configuration": `not a configuration`,
		"an empty file":            ``,
	} {
		t.Run(name, func(t *testing.T) {
			path := private(t, existing)
			if err := Create(path); !errors.Is(err, ErrExists) {
				t.Fatalf("Create = %v, want ErrExists", err)
			}
			if got := read(t, path); got != existing {
				t.Errorf("the file was changed to %q", got)
			}
			onlyConfig(t, filepath.Dir(path))
		})
	}
	t.Run("a file open to others", func(t *testing.T) {
		path := private(t, trial(nil))
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Create(path); !errors.Is(err, ErrExists) {
			t.Fatalf("Create = %v, want ErrExists", err)
		}
		if got := perm(t, path); got != 0o644 {
			t.Errorf("the mode was changed to %04o", got)
		}
	})
	t.Run("a symbolic link that leads nowhere", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.json")
		target := filepath.Join(dir, "elsewhere.json")
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if err := Create(path); !errors.Is(err, ErrExists) {
			t.Fatalf("Create = %v, want ErrExists", err)
		}
		if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Create wrote through the link: %v", err)
		}
	})
}

func TestCreateAtTheSameMoment(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hardline")
	path := filepath.Join(dir, "config.json")
	const writers = 24
	errs := make([]error, writers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = Create(path)
		}()
	}
	close(start)
	wg.Wait()

	created := 0
	for _, err := range errs {
		switch {
		case err == nil:
			created++
		case !errors.Is(err, ErrExists):
			t.Errorf("Create = %v, want nil or ErrExists", err)
		}
	}
	if created != 1 {
		t.Errorf("%d writers created the configuration, want exactly 1", created)
	}
	if _, err := Load(path); err != nil {
		t.Errorf("the configuration does not load: %v", err)
	}
	onlyConfig(t, dir)
}

func TestAddRepositoryCreatesTheConfiguration(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hardline")
	path := filepath.Join(dir, "config.json")
	if err := AddRepository(path, "trial", "workspace/disposable-repo", []Action{ActionComment, ActionApprove}); err != nil {
		t.Fatal(err)
	}
	if perm(t, dir) != 0o700 || perm(t, path) != 0o600 {
		t.Errorf("modes = %04o and %04o, want 0700 and 0600", perm(t, dir), perm(t, path))
	}
	onlyConfig(t, dir)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.repos["trial"]
	if r.Name() != "workspace/disposable-repo" || r.ID() != "" || r.Mode() != ModeDryRun || !r.Disclosure() {
		t.Errorf("repository = %+v", r)
	}
	if !slices.Equal(r.allow, []Action{ActionComment, ActionApprove}) {
		t.Errorf("allow = %v", r.allow)
	}
	// Nothing is bound yet, so the new repository is still out of reach.
	var notBound *NotBoundError
	if _, err := cfg.Repository("trial"); !errors.As(err, &notBound) {
		t.Errorf("Repository = %v, want a *NotBoundError", err)
	}
}

func TestAddRepositoryWithoutActionsPermitsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := AddRepository(path, "trial", "workspace/disposable-repo", nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, path), `"allow": []`) {
		t.Errorf("the file does not say that nothing is permitted:\n%s", read(t, path))
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.repos["trial"].allow; len(got) != 0 {
		t.Errorf("allow = %v, want nothing", got)
	}
}

func TestAddRepositoryKeepsEverythingElse(t *testing.T) {
	// A bound account, a live repository with disclosure switched off and a
	// repository whose disclosure is not written at all.
	existing := document(
		account(map[string]string{"credential": `"env"`}),
		`{"live": `+repository(map[string]string{"mode": `"live"`, "disclosure": `false`, "allow": `["decline", "comment"]`})+
			`, "plain": `+repository(map[string]string{"repository": `"workspace/plain"`, "repository_id": `""`, "disclosure": ""})+`}`)
	path := private(t, existing)
	before, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	const id = "{99999999-8888-7777-6666-555555555555}"
	if err := AddBoundRepository(before, "trial", "workspace/new", strings.ToUpper(id), []Action{ActionComment}); err != nil {
		t.Fatal(err)
	}
	if got := perm(t, path); got != 0o600 {
		t.Errorf("file mode = %04o, want 0600", got)
	}
	onlyConfig(t, filepath.Dir(path))

	after, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Account() != before.Account() {
		t.Errorf("account = %+v, want %+v", after.Account(), before.Account())
	}
	if len(after.repos) != 3 {
		t.Fatalf("repositories = %v", after.repos)
	}
	for _, alias := range []string{"live", "plain"} {
		was, is := before.repos[alias], after.repos[alias]
		if is.name != was.name || is.id != was.id || is.mode != was.mode || is.disclosure != was.disclosure || !slices.Equal(is.allow, was.allow) {
			t.Errorf("%s = %+v, want %+v", alias, is, was)
		}
	}
	if live := after.repos["live"]; live.Mode() != ModeLive || live.Disclosure() {
		t.Errorf("the live repository lost its settings: %+v", live)
	}
	if added := after.repos["trial"]; added.Mode() != ModeDryRun || !added.Disclosure() || added.ID() != id {
		t.Errorf("the added repository = %+v", added)
	}
}

func TestAddRepositoryRefusesAndChangesNothing(t *testing.T) {
	valid := unbound()
	for name, tc := range map[string]struct {
		existing string
		alias    string
		repo     string
		allow    []Action
		want     string
	}{
		"the alias exists":              {valid, "trial", "workspace/other", nil, "already configured"},
		"the repository exists":         {valid, "second", "workspace/disposable-repo", nil, `already configured as "trial"`},
		"the repository in other case":  {valid, "second", "Workspace/Disposable-Repo", nil, `already configured as "trial"`},
		"an alias with a capital":       {valid, "Second", "workspace/other", nil, "alias is not valid"},
		"an empty alias":                {valid, "", "workspace/other", nil, "alias is not valid"},
		"a name without a workspace":    {valid, "second", "other", nil, "WORKSPACE/NAME"},
		"a name that climbs":            {valid, "second", "../other", nil, "WORKSPACE/NAME"},
		"an action that does not exist": {valid, "second", "workspace/other", []Action{"merge"}, "not an action"},
		"an action given twice":         {valid, "second", "workspace/other", []Action{ActionComment, ActionComment}, "given twice"},
		"a configuration with a fault":  {`{"account": {}, "repositories": {}}`, "second", "workspace/other", nil, "account.provider"},
		"a configuration that is text":  {`not a configuration`, "second", "workspace/other", nil, "not valid JSON"},
	} {
		t.Run(name, func(t *testing.T) {
			path := private(t, tc.existing)
			err := AddRepository(path, tc.alias, tc.repo, tc.allow)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("AddRepository = %v, want an error containing %q", err, tc.want)
			}
			if got := read(t, path); got != tc.existing {
				t.Errorf("the file was changed to %q", got)
			}
			onlyConfig(t, filepath.Dir(path))
		})
	}
	t.Run("the alias exists", func(t *testing.T) {
		if err := AddRepository(private(t, valid), "trial", "workspace/other", nil); !errors.Is(err, ErrAliasExists) {
			t.Errorf("AddRepository = %v, want ErrAliasExists", err)
		}
	})
	t.Run("a configuration open to others is not repaired", func(t *testing.T) {
		path := private(t, valid)
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		err := AddRepository(path, "second", "workspace/other", nil)
		if err == nil || !strings.Contains(err.Error(), "open to other users") {
			t.Fatalf("AddRepository = %v", err)
		}
		if perm(t, path) != 0o644 || read(t, path) != valid {
			t.Errorf("the file was changed: mode %04o", perm(t, path))
		}
	})
	t.Run("a symbolic link is not followed", func(t *testing.T) {
		target := private(t, valid)
		link := filepath.Join(t.TempDir(), "config.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		err := AddRepository(link, "second", "workspace/other", nil)
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("AddRepository = %v", err)
		}
		if read(t, target) != valid {
			t.Error("the target of the link was changed")
		}
	})
}

// The writer indents what it writes. A configuration that fits the limit as
// its owner wrote it can therefore pass the limit when Hardline writes it
// again, and that has to be found before the file is replaced.
func TestAddRepositoryRefusesAResultThatIsTooLarge(t *testing.T) {
	const repositories = 9000
	var b strings.Builder
	b.WriteString(`{"account":` + account(map[string]string{"actor_id": `""`}) + `,"repositories":{`)
	for i := range repositories {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `"r%04d":{"repository":"w/r%04d","repository_id":"","mode":"dry-run","allow":["decline"]}`, i, i)
	}
	b.WriteString("}}")
	existing := b.String()
	if len(existing) > maxSize {
		t.Fatalf("the starting configuration has %d bytes, more than the limit", len(existing))
	}
	path := private(t, existing)
	before, err := Load(path)
	if err != nil {
		t.Fatalf("the starting configuration does not load: %v", err)
	}
	if grown, err := encode(before); err != nil || len(grown) <= maxSize {
		t.Fatalf("written again the configuration has %d bytes (%v), which does not pass the limit", len(grown), err)
	}

	err = AddRepository(path, "one-more", "workspace/one-more", nil)
	if err == nil || !strings.Contains(err.Error(), "larger than 1 MiB") || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("AddRepository = %v, want a refusal for the size", err)
	}
	if read(t, path) != existing {
		t.Error("the configuration was changed")
	}
	if got := perm(t, path); got != 0o600 {
		t.Errorf("file mode = %04o, want 0600", got)
	}
	after, err := Load(path)
	if err != nil {
		t.Fatalf("the configuration no longer loads: %v", err)
	}
	if len(after.repos) != repositories || after.repos["r0000"].Permits(ActionDecline) != nil {
		t.Errorf("the configuration has %d repositories, want %d", len(after.repos), repositories)
	}
	onlyConfig(t, filepath.Dir(path))
}

// Several additions at the same moment must all arrive, and an alias can be
// taken once only.
func TestAddRepositoryAtTheSameMoment(t *testing.T) {
	existing := document(account(map[string]string{"actor_id": `""`}),
		`{"live": `+repository(map[string]string{"repository_id": `""`, "disclosure": `false`, "allow": `["decline", "comment"]`})+`}`)
	path := private(t, existing)
	const writers = 24

	together := func(add func(i int) error) []error {
		errs := make([]error, writers)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = add(i)
			}()
		}
		close(start)
		wg.Wait()
		return errs
	}

	for i, err := range together(func(i int) error {
		return AddRepository(path, fmt.Sprintf("r%02d", i), fmt.Sprintf("workspace/r%02d", i), []Action{ActionComment})
	}) {
		if err != nil {
			t.Errorf("writer %d: %v", i, err)
		}
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := range writers {
		alias := fmt.Sprintf("r%02d", i)
		if r, ok := cfg.repos[alias]; !ok || r.Name() != "workspace/"+alias || r.Mode() != ModeDryRun {
			t.Errorf("the repository %s of a successful writer is lost or wrong: %+v", alias, r)
		}
	}
	if len(cfg.repos) != writers+1 {
		t.Errorf("the configuration has %d repositories, want %d", len(cfg.repos), writers+1)
	}

	taken := 0
	for i, err := range together(func(i int) error {
		return AddRepository(path, "same", fmt.Sprintf("workspace/s%02d", i), []Action{ActionApprove})
	}) {
		switch {
		case err == nil:
			taken++
		case !errors.Is(err, ErrAliasExists):
			t.Errorf("writer %d: %v, want nil or ErrAliasExists", i, err)
		}
	}
	if taken != 1 {
		t.Errorf("%d writers took the alias, want exactly 1", taken)
	}
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.repos) != writers+2 {
		t.Errorf("the configuration has %d repositories, want %d", len(cfg.repos), writers+2)
	}
	first := cfg.repos["live"]
	if first.Disclosure() || !slices.Equal(first.allow, []Action{ActionDecline, ActionComment}) {
		t.Errorf("the repository that was there lost its settings: %+v", first)
	}
	onlyConfig(t, filepath.Dir(path))
}

// TestHelperTryLock is not a test of its own. Another test runs it in a
// second process, which tries once, without waiting, to lock the directory
// named in the environment and tells the outcome by its exit status.
func TestHelperTryLock(t *testing.T) {
	dir := os.Getenv("HARDLINE_TEST_TRY_LOCK")
	if dir == "" {
		return
	}
	d, err := os.Open(dir)
	if err != nil {
		os.Exit(2)
	}
	switch err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err {
	case nil:
		os.Exit(helperLocked)
	case syscall.EWOULDBLOCK:
		os.Exit(helperBusy)
	}
	os.Exit(2)
}

const (
	helperLocked = 10
	helperBusy   = 11
)

// lockedElsewhere reports whether a second process finds the directory
// locked.
func lockedElsewhere(t *testing.T, dir string) bool {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperTryLock$")
	cmd.Env = append(os.Environ(), "HARDLINE_TEST_TRY_LOCK="+dir)
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case helperLocked:
			return false
		case helperBusy:
			return true
		}
	}
	t.Fatalf("the helper process did not tell: %v", err)
	return false
}

// A path can reach the configuration through a symbolic link and "..".
// Read as text, a/link/../config.json is in a; the filesystem follows the
// link first and finds the file in b. The lock and the temporary file have to
// be where the filesystem finds the file, or two spellings of one path would
// lock two directories.
func TestDirectoryIsWhereTheFilesystemFindsTheFile(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	for _, dir := range []string{a, filepath.Join(b, "sub")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../b/sub", filepath.Join(a, "link")); err != nil {
		t.Fatal(err)
	}
	// Nothing can be created in a from here on, so a temporary file that
	// goes by the text of the path fails.
	if err := os.Chmod(a, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(a, 0o700) })
	direct := filepath.Join(b, "config.json")
	// Written out by hand: filepath.Join would simplify the path itself.
	through := root + "/a/link/../config.json"
	if filepath.Dir(through) != a {
		t.Fatalf("the path does not read as a file in a: %s", filepath.Dir(through))
	}

	if err := Create(through); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(direct); err != nil {
		t.Fatalf("the two paths do not name one file: %v", err)
	}

	// The lock that is taken through the long path is a lock on b.
	if lockedElsewhere(t, b) || lockedElsewhere(t, a) {
		t.Fatal("a directory is locked before anything holds a lock")
	}
	unlock, err := prepare(through)
	if err != nil {
		t.Fatal(err)
	}
	if !lockedElsewhere(t, b) {
		t.Error("a second process can lock the directory of the configuration")
	}
	if lockedElsewhere(t, a) {
		t.Error("the lock is on the directory that the text of the path names")
	}
	unlock()
	if lockedElsewhere(t, b) {
		t.Error("the directory is still locked after the lock was given back")
	}

	// Additions through both spellings at the same moment all survive.
	const writers = 24
	errs := make([]error, writers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := direct
			if i%2 == 0 {
				path = through
			}
			<-start
			errs[i] = AddRepository(path, fmt.Sprintf("r%02d", i), fmt.Sprintf("workspace/r%02d", i), nil)
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("writer %d: %v", i, err)
		}
	}
	for _, path := range []string{direct, through} {
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		for i := range writers {
			if _, ok := cfg.repos[fmt.Sprintf("r%02d", i)]; !ok {
				t.Errorf("%s: the repository r%02d of a successful writer is lost", path, i)
			}
		}
	}

	// Nothing is left behind, in either directory.
	for dir, want := range map[string][]string{a: {"link"}, b: {"config.json", "sub"}} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s holds %v, want %v", dir, names, want)
		}
	}
}

func TestDirectory(t *testing.T) {
	for path, want := range map[string]string{
		"config.json":                   ".",
		"dir/config.json":               "dir/",
		"/config.json":                  "/",
		"/a/b/config.json":              "/a/b/",
		"a/link/../config.json":         "a/link/../",
		"./config.json":                 "./",
		"../config.json":                "../",
		"/a/./b/../link/../config.json": "/a/./b/../link/../",
	} {
		if got := directory(path); got != want {
			t.Errorf("directory(%q) = %q, want %q", path, got, want)
		}
	}
}

// The owner has to be able to read and write the file, and nobody else,
// whatever the process would give a new file by default.
func TestWrittenFileIgnoresTheUmask(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	for _, mask := range []int{0o277, 0o777, 0} {
		func() {
			old := syscall.Umask(mask)
			defer syscall.Umask(old)
			var err error
			if mask == 0o277 {
				err = Create(path)
			} else {
				err = AddRepository(path, fmt.Sprintf("r%03o", mask), fmt.Sprintf("workspace/r%03o", mask), nil)
			}
			if err != nil {
				t.Fatalf("umask %04o: %v", mask, err)
			}
		}()
		if got := perm(t, path); got != 0o600 {
			t.Errorf("umask %04o: file mode = %04o, want 0600", mask, got)
		}
	}
	onlyConfig(t, filepath.Dir(path))
}

// When the mode cannot be established, nothing is installed.
func TestNothingIsWrittenWhenTheModeDoesNotTake(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	real := setMode
	setMode = func(*os.File) error { return nil }
	defer func() { setMode = real }()
	old := syscall.Umask(0o277)
	defer syscall.Umask(old)

	err := Create(path)
	if err == nil || !strings.Contains(err.Error(), "mode 0400 instead of 0600") {
		t.Fatalf("Create = %v, want a refusal for the mode", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("the directory holds %d files, want none", len(entries))
	}
}

// What the writer produces has to be what the loader reads, for every
// setting a repository can have.
func TestWrittenConfigurationLoadsUnchanged(t *testing.T) {
	want := &Config{
		account: Account{provider: ProviderBitbucketCloud, credential: CredentialEnv, actorID: "{11111111-2222-3333-4444-555555555555}"},
		repos: map[string]Repository{
			"a": {alias: "a", name: "workspace/a", id: "{aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee}", mode: ModeLive, allow: Actions(), disclosure: false},
			"b": {alias: "b", name: "workspace/b", mode: ModeDryRun, allow: []Action{}, disclosure: true},
		},
	}
	data, err := encode(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decode(data)
	if err != nil {
		t.Fatalf("the written configuration does not load: %v\n%s", err, data)
	}
	if got.account != want.account || len(got.repos) != len(want.repos) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for alias, w := range want.repos {
		g := got.repos[alias]
		if g.alias != w.alias || g.name != w.name || g.id != w.id || g.mode != w.mode || g.disclosure != w.disclosure || !slices.Equal(g.allow, w.allow) {
			t.Errorf("%s = %+v, want %+v", alias, g, w)
		}
	}
	again, err := encode(got)
	if err != nil || string(again) != string(data) {
		t.Errorf("a second write differs from the first:\n%s\n%s", data, again)
	}
}
