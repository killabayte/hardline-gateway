package credential

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	second = "ATATT3xHARDLINE-SECOND-token-0123456789abcdefghijklmnop="
	third  = "ATATT3xHARDLINE-THIRD-token-zyxwvutsrqponmlkjihgfedcba"
)

// searchList returns the keychains that macOS searches for this user.
func searchList(t *testing.T) string {
	t.Helper()
	out, err := exec.Command(securityTool, "list-keychains", "-d", "user").Output()
	if err != nil {
		t.Fatalf("cannot read the keychain search list: %v", err)
	}
	return string(out)
}

// throwaway creates an empty keychain file in the test's own directory. It
// is not in the user's search list, and neither the login keychain nor any
// item of a real configuration is touched.
func throwaway(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "test.keychain-db")
	if strings.ContainsAny(file, `"\`) {
		t.Fatalf("the temporary path %s cannot be quoted for the keychain tool", file)
	}
	for _, args := range [][]string{
		{"create-keychain", "-p", "", file},
		{"unlock-keychain", "-p", "", file},
		{"set-keychain-settings", file}, // no automatic lock while the test runs
	} {
		if out, err := exec.Command(securityTool, args...).CombinedOutput(); err != nil {
			t.Fatalf("security %s: %v\n%s", args[0], err, out)
		}
	}
	t.Cleanup(func() {
		if out, err := exec.Command(securityTool, "delete-keychain", file).CombinedOutput(); err != nil {
			t.Errorf("the test keychain was not deleted: %v\n%s", err, out)
		}
		if _, err := os.Lstat(file); err == nil {
			t.Errorf("the test keychain %s is still there", file)
		}
	})
	return file
}

func in(file, location string) *keychain {
	return &keychain{account: slot(location), tool: securityTool, file: file, limit: 30 * time.Second}
}

// The real keychain tool of macOS, on a keychain of the test's own.
func TestKeychainNative(t *testing.T) {
	before := searchList(t)
	file := throwaway(t)
	if list := searchList(t); list != before || strings.Contains(list, file) {
		t.Fatalf("the test keychain entered the search list:\n%s", list)
	}
	ctx := context.Background()
	one, two := in(file, "/Users/someone/one/config.json"), in(file, "/Users/someone/two/config.json")

	if _, err := one.Load(ctx); !errors.Is(err, ErrNotStored) {
		t.Fatalf("Load from an empty keychain = %v, want ErrNotStored", err)
	}
	mustSave := func(k *keychain, text string) {
		t.Helper()
		token, err := Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		if err := k.Save(ctx, token); err != nil {
			t.Fatalf("Save = %v", err)
		}
	}
	mustLoad := func(k *keychain, want string) {
		t.Helper()
		token, err := k.Load(ctx)
		if err != nil || token.Reveal() != want {
			t.Fatalf("Load = %v, and the token is right: %v", err, token.Reveal() == want)
		}
	}

	mustSave(one, marker)
	mustLoad(one, marker)
	// The token of one configuration is not the token of another.
	if _, err := two.Load(ctx); !errors.Is(err, ErrNotStored) {
		t.Fatalf("Load for a second configuration = %v, want ErrNotStored", err)
	}
	mustSave(two, second)
	mustLoad(one, marker)
	mustLoad(two, second)
	// A token is replaced, and only where it belongs.
	mustSave(one, third)
	mustLoad(one, third)
	mustLoad(two, second)
	// The longest supported token.
	longest := strings.Repeat("Aa0-._~+/", 227) + "abc=="
	if len(longest) != maxLength {
		t.Fatalf("the longest token has %d characters", len(longest))
	}
	mustSave(two, longest)
	mustLoad(two, longest)
	mustLoad(one, third)
	// A token of hexadecimal digits alone is a token like any other.
	digits := "0123456789abcdef0123456789abcdef"
	mustSave(one, digits)
	mustLoad(one, digits)

	// What is in the item and was not put there by Hardline is refused
	// here, before any request. The tool prints a value with a sign that is
	// not printable as hexadecimal digits, which look like a token.
	odd := in(file, "/Users/someone/three/config.json")
	put := func(option, value string) {
		t.Helper()
		args := []string{"add-generic-password", "-U", "-s", service, "-a", odd.account, option, value, file}
		if out, err := exec.Command(securityTool, args...).CombinedOutput(); err != nil {
			t.Fatalf("security add-generic-password: %v\n%s", err, out)
		}
	}
	for name, item := range map[string][2]string{
		"eight bytes with a line feed":    {"-X", hex.EncodeToString([]byte("invalid\n"))},
		"a stored token with a line feed": {"-X", hex.EncodeToString([]byte(stored + marker + "\n"))},
		"a stored token with a tabulator": {"-X", hex.EncodeToString([]byte(stored + marker[:30] + "\t" + marker[30:]))},
		"a token without the word":        {"-w", marker},
		"hexadecimal digits":              {"-w", digits},
		"the word alone":                  {"-w", stored},
		"the word twice":                  {"-w", stored + stored + marker},
	} {
		put(item[0], item[1])
		if token, err := odd.Load(ctx); !errors.Is(err, ErrStoredMalformed) || !token.IsZero() {
			t.Errorf("Load of %s = %v, want ErrStoredMalformed", name, err)
		}
	}
	// The same item holds a token again once Hardline has stored one.
	mustSave(odd, second)
	mustLoad(odd, second)
	mustLoad(one, digits)

	if list := searchList(t); list != before {
		t.Errorf("the search list changed:\n%s", list)
	}
}

// stand writes a program that stands in for the keychain tool. It records
// its arguments, its input and its environment, then runs the given script.
func stand(t *testing.T, script string) (tool string, record func(name string) string) {
	t.Helper()
	dir := t.TempDir()
	tool = filepath.Join(dir, "security")
	body := "#!/bin/sh\n" +
		`printf '%s\n' "$@" > "` + dir + `/args"` + "\n" +
		`env > "` + dir + `/env"` + "\n" +
		script + "\n"
	if err := os.WriteFile(tool, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return tool, func(name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("the stand-in recorded no %s: %v", name, err)
		}
		return string(data)
	}
}

func TestKeychainHandsTheTokenOverOnStandardInputOnly(t *testing.T) {
	tool, record := stand(t, `cat > "$(dirname "$0")/input"`)
	// A token that the environment store would read must not reach the tool.
	t.Setenv(Variable, second)
	t.Setenv("HARDLINE_TEST_OTHER", "kept")
	k := &keychain{account: slot("/x/config.json"), tool: tool, limit: 10 * time.Second}
	token, _ := Parse(marker)
	if err := k.Save(context.Background(), token); err != nil {
		t.Fatalf("Save = %v", err)
	}
	if args := record("args"); args != "-i\n" {
		t.Errorf("the arguments of the tool = %q, want only -i", args)
	}
	want := `add-generic-password -U -s hardline -a ` + slot("/x/config.json") + ` -l "Hardline: Bitbucket Cloud API token" -w "hardline-token:` + marker + `"` + "\n"
	if input := record("input"); input != want {
		t.Errorf("the input of the tool = %q, want %q", input, want)
	}
	env := record("env")
	if strings.Contains(env, second) || strings.Contains(env, Variable) || strings.Contains(env, marker) {
		t.Error("the tool inherited a token in its environment")
	}
	if !strings.Contains(env, "HARDLINE_TEST_OTHER=kept") {
		t.Error("the tool lost the rest of the environment")
	}
}

func TestKeychainReadsThroughArgumentsWithoutASecret(t *testing.T) {
	tool, record := stand(t, `printf '%s\n' "hardline-token:`+marker+`"`)
	k := &keychain{account: slot("/x/config.json"), tool: tool, limit: 10 * time.Second}
	token, err := k.Load(context.Background())
	if err != nil || token.Reveal() != marker {
		t.Fatalf("Load = %v", err)
	}
	if args, want := record("args"), "find-generic-password\n-s\nhardline\n-a\n"+slot("/x/config.json")+"\n-w\n"; args != want {
		t.Errorf("the arguments of the tool = %q, want %q", args, want)
	}
}

// Whatever the tool does, the result is one of a few fixed messages. What
// the tool printed never becomes part of one.
func TestKeychainFailures(t *testing.T) {
	const noise = `echo "` + marker + ` on output"; echo "` + marker + ` on error" >&2; `
	for name, tc := range map[string]struct {
		script    string
		load      func(error) bool
		uncertain bool // of a failed Save
	}{
		"no such item":                  {noise + "exit 44", func(err error) bool { return errors.Is(err, ErrNotStored) }, true},
		"a failure":                     {noise + "exit 1", isKeychainError, true},
		"a failure with a large status": {noise + "exit 255", isKeychainError, true},
		"killed by a signal":            {noise + "kill -9 $$", isKeychainError, true},
		"hangs":                         {noise + "exec sleep 30", isKeychainError, true},
		"hangs with a child":            {noise + "sleep 30; exit 0", isKeychainError, true},
		"prints without end":            {"exec yes " + marker, isKeychainError, true},
	} {
		t.Run(name, func(t *testing.T) {
			tool, _ := stand(t, tc.script)
			k := &keychain{account: slot("/x/config.json"), tool: tool, limit: 500 * time.Millisecond}
			started := time.Now()
			token, err := k.Load(context.Background())
			if !tc.load(err) || !token.IsZero() {
				t.Errorf("Load = %v", err)
			}
			clean(t, err)

			secret, _ := Parse(second)
			err = k.Save(context.Background(), secret)
			var ke *KeychainError
			if !errors.As(err, &ke) || !ke.Storing || ke.Uncertain != tc.uncertain {
				t.Errorf("Save = %#v, want a failure of storing with uncertain = %v", err, tc.uncertain)
			}
			clean(t, err)
			if took := time.Since(started); took > 10*time.Second {
				t.Errorf("the two calls took %v", took)
			}
		})
	}
	t.Run("no tool", func(t *testing.T) {
		k := &keychain{account: slot("/x/config.json"), tool: filepath.Join(t.TempDir(), "security"), limit: time.Second}
		if _, err := k.Load(context.Background()); !isKeychainError(err) {
			t.Errorf("Load = %v", err)
		}
		secret, _ := Parse(second)
		err := k.Save(context.Background(), secret)
		var ke *KeychainError
		// The tool never ran, so the stored token is what it was.
		if !errors.As(err, &ke) || ke.Uncertain {
			t.Errorf("Save = %#v, want a certain failure", err)
		}
		clean(t, err)
	})
	t.Run("interrupted", func(t *testing.T) {
		tool, _ := stand(t, "exec sleep 30")
		k := &keychain{account: slot("/x/config.json"), tool: tool, limit: 30 * time.Second}
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(200*time.Millisecond, cancel)
		started := time.Now()
		secret, _ := Parse(second)
		err := k.Save(ctx, secret)
		var ke *KeychainError
		if !errors.As(err, &ke) || !ke.Uncertain {
			t.Errorf("Save = %#v, want an uncertain failure", err)
		}
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("the interrupted call took %v", took)
		}
	})
	t.Run("nothing to store", func(t *testing.T) {
		tool, _ := stand(t, "exit 0")
		k := &keychain{account: slot("/x/config.json"), tool: tool, limit: time.Second}
		if err := k.Save(context.Background(), Secret{}); err == nil {
			t.Error("an empty token was stored")
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(tool), "args")); err == nil {
			t.Error("the tool was run for an empty token")
		}
	})
}

// The tool says it succeeded and prints something that is not a token.
func TestKeychainRefusesWhatIsNotAToken(t *testing.T) {
	for name, script := range map[string]string{
		"nothing":                `exit 0`,
		"an empty line":          `echo`,
		"two lines":              `printf '%s\n%s\n' "` + stored + marker + `" "` + stored + second + `"`,
		"a second, empty line":   `printf '%s\n\n' "` + stored + marker + `"`,
		"a token in words":       `echo "password: ` + stored + marker + `"`,
		"a token in spaces":      `echo " ` + stored + marker + ` "`,
		"a space after the word": `echo "` + stored + ` ` + marker + `"`,
		"hexadecimal of a value with other signs": `echo "0x41424344454647484950 \"ABCDEFGHIP\""`,
		// What the real tool prints for the eight bytes "invalid" and a line feed.
		"plain hexadecimal of a value with other signs": `echo 696e76616c69640a`,
		"a token without the word":                      `echo "` + marker + `"`,
		"the word alone":                                `echo "` + stored + `"`,
		"the word twice":                                `echo "` + stored + stored + marker + `"`,
		"the word in capitals":                          `echo "HARDLINE-TOKEN:` + marker + `"`,
		"a megabyte":                                    `head -c 1048576 /dev/zero | tr '\0' 'a'`,
		"one sign too long":                             `printf '` + stored + `%02049d\n' 0`,
		"a short word":                                  `echo "` + stored + `secret"`,
	} {
		t.Run(name, func(t *testing.T) {
			tool, _ := stand(t, script)
			k := &keychain{account: slot("/x/config.json"), tool: tool, limit: 10 * time.Second}
			token, err := k.Load(context.Background())
			var ke *KeychainError
			if !(errors.Is(err, ErrStoredMalformed) || errors.As(err, &ke)) || !token.IsZero() {
				t.Errorf("Load = %v, want a refusal", err)
			}
			clean(t, err)
		})
	}
}

// The token of the environment store never reaches the keychain tool, also
// when it is the only variable of the process: to os/exec an environment
// without entries must still be an environment, or the child inherits all.
func TestKeychainToolNeverInheritsTheEnvironmentToken(t *testing.T) {
	if flag.NArg() == 2 && flag.Arg(0) == "only-the-token" {
		// This is the process whose environment is the token and nothing else.
		if env := os.Environ(); len(env) != 1 || !strings.HasPrefix(env[0], Variable+"=") {
			t.Fatalf("the environment has %d entries, want the token alone", len(env))
		}
		k := &keychain{account: slot("/x/config.json"), tool: flag.Arg(1), limit: 10 * time.Second}
		if token, err := k.Load(context.Background()); err != nil || token.Reveal() != marker {
			t.Fatalf("Load = %v", err)
		}
		token, _ := Parse(third)
		if err := k.Save(context.Background(), token); err != nil {
			t.Fatalf("Save = %v", err)
		}
		return
	}
	tool, record := stand(t, `{ echo run; env; } >> "$(dirname "$0")/runs"; if [ "$1" = -i ]; then cat > /dev/null; else printf '%s\n' "`+stored+marker+`"; fi`)
	cmd := exec.Command(os.Args[0], "-test.run=^TestKeychainToolNeverInheritsTheEnvironmentToken$", "-test.v", "--", "only-the-token", tool)
	cmd.Env = []string{Variable + "=" + second}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the process with the token alone failed: %v\n%s", err, out)
	}
	runs := record("runs")
	if strings.Count(runs, "run\n") != 2 {
		t.Fatalf("the tool ran %d times, want once to read and once to store", strings.Count(runs, "run\n"))
	}
	if strings.Contains(runs, Variable) || strings.Contains(runs, second) {
		t.Error("the tool inherited the token of the environment store")
	}
}

func TestKeychainNeedsALocation(t *testing.T) {
	if vault, err := Keychain(""); err == nil || vault != nil {
		t.Error("a keychain without a configuration was opened")
	}
	vault, err := Keychain("/Users/someone/config.json")
	k, ok := vault.(*keychain)
	if err != nil || !ok || k.tool != "/usr/bin/security" || k.file != "" || k.account != slot("/Users/someone/config.json") || k.limit != 30*time.Second {
		t.Errorf("Keychain = %+v, %v", vault, err)
	}
}

func isKeychainError(err error) bool {
	var ke *KeychainError
	return errors.As(err, &ke) && !ke.Storing
}

// clean checks that an error says nothing the stand-in printed.
func clean(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	for _, secret := range []string{marker, second, "on output", "on error"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("the error repeats what the tool printed or a token: %v", err)
		}
	}
}

// Whatever the tool prints, no more than a token's worth is kept.
func TestOutputOfTheToolIsBounded(t *testing.T) {
	out := &bounded{max: outputLimit}
	chunk := []byte(strings.Repeat("a", 1000))
	for range 10000 {
		if n, err := out.Write(chunk); n != len(chunk) || err != nil {
			t.Fatalf("Write = %d, %v: the tool must not be stopped by a full buffer", n, err)
		}
	}
	if out.Len() != outputLimit || !out.overflow {
		t.Errorf("%d bytes are kept of 10 MB, want %d and a note of the overflow", out.Len(), outputLimit)
	}
	exact := &bounded{max: 4}
	exact.Write([]byte("ab"))
	exact.Write([]byte("cd"))
	if exact.String() != "abcd" || exact.overflow {
		t.Errorf("an output of exactly the limit = %q, overflow %v", exact.String(), exact.overflow)
	}
}
