//go:build darwin || linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/bitbucket"
	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/credential"
)

// binary is the executable, built once for the tests that run it.
var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hardline-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	binary = filepath.Join(dir, "hardline")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "cannot build the executable: %v\n%s", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// command runs one command in this process, without a network and without
// a Keychain. A test that needs them brings its own stand-ins.
func command(args ...string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	p := &program{stdin: strings.NewReader(""), stdout: &out, stderr: &errs, network: offline, keychain: noKeychain, journal: noJournal}
	code = p.run(args)
	return code, out.String(), errs.String()
}

// offlineDials counts the connections that a command without a network
// tried to open.
var offlineDials atomic.Int32

var offline = bitbucket.Network{Dial: func(context.Context, string, string) (net.Conn, error) {
	offlineDials.Add(1)
	return nil, errors.New("this test has no network")
}}

func noKeychain(string) (credential.Vault, error) {
	return nil, errors.New("this test has no Keychain")
}

func noJournal() (string, error) { return "", errors.New("this test has no journal") }

func configPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "hardline", "config.json")
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// isolate moves the default configuration of this test into a temporary
// directory and returns its path. No test can then reach the configuration
// of the person who runs the tests.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	path, err := config.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(path, home) {
		t.Fatalf("the default configuration %s is outside the test directory", path)
	}
	return path
}

func absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s exists, or cannot be checked: %v", path, err)
	}
}

func TestCommandLine(t *testing.T) {
	defaultPath := isolate(t)
	a, b := filepath.Join(t.TempDir(), "a.json"), filepath.Join(t.TempDir(), "b.json")
	for name, tc := range map[string]struct {
		args   []string
		code   int
		stdout string // a part of standard output, or "" for none at all
		stderr string // a part of standard error, or "" for none at all
	}{
		"no command":          {nil, exitUsage, "", "Usage:"},
		"unknown command":     {[]string{"merge"}, exitUsage, "", "there is no such command"},
		"help":                {[]string{"help"}, exitOK, "Usage:", ""},
		"help as a flag":      {[]string{"--help"}, exitOK, "Usage:", ""},
		"help with more":      {[]string{"help", "init"}, exitUsage, "", "takes no arguments"},
		"version":             {[]string{"version"}, exitOK, "hardline " + version, ""},
		"version with more":   {[]string{"version", "now"}, exitUsage, "", "takes no arguments"},
		"init: unknown flag":  {[]string{"init", "--live"}, exitUsage, "", "flag provided but not defined"},
		"init: argument":      {[]string{"init", "trial"}, exitUsage, "", `unexpected argument "trial"`},
		"init: allow alone":   {[]string{"init", "--allow", "comment"}, exitUsage, "", "--allow needs --repo"},
		"init: repo no name":  {[]string{"init", "--repo", "trial"}, exitUsage, "", "ALIAS=WORKSPACE/NAME"},
		"init: repo no alias": {[]string{"init", "--repo", "=workspace/name"}, exitUsage, "", "ALIAS=WORKSPACE/NAME"},
		"init: merge":         {[]string{"init", "--repo", "trial=workspace/name", "--allow", "comment,merge"}, exitUsage, "", `"merge" is not an action`},
		"init: empty action":  {[]string{"init", "--repo", "trial=workspace/name", "--allow", "comment,"}, exitUsage, "", "is not an action"},
		"mcp: unknown flag":   {[]string{"mcp", "--listen", ":80"}, exitUsage, "", "flag provided but not defined"},
		"mcp: argument":       {[]string{"mcp", "serve"}, exitUsage, "", `unexpected argument "serve"`},

		// An empty path is not the default configuration.
		"init: empty config":       {[]string{"init", "--config", ""}, exitUsage, "", "--config needs a path"},
		"init: empty config=":      {[]string{"init", "--config="}, exitUsage, "", "--config needs a path"},
		"init: empty config, repo": {[]string{"init", "--config", "", "--repo", "trial=workspace/name"}, exitUsage, "", "--config needs a path"},
		"mcp: empty config":        {[]string{"mcp", "--config", ""}, exitUsage, "", "--config needs a path"},

		// A flag that is given twice does not silently lose its first value.
		"init: config twice":              {[]string{"init", "--config", a, "--config", b}, exitUsage, "", "given more than once"},
		"init: repo twice":                {[]string{"init", "--config", a, "--repo", "one=workspace/one", "--repo", "two=workspace/two"}, exitUsage, "", "given more than once"},
		"init: allow twice":               {[]string{"init", "--config", a, "--repo", "trial=workspace/name", "--allow", "comment", "--allow", "approve"}, exitUsage, "", "given more than once"},
		"init: merge, then a valid allow": {[]string{"init", "--config", a, "--repo", "trial=workspace/name", "--allow", "merge", "--allow", "approve"}, exitUsage, "", "given more than once"},
		"mcp: config twice":               {[]string{"mcp", "--config", a, "--config", b}, exitUsage, "", "given more than once"},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := command(tc.args...)
			if code != tc.code {
				t.Errorf("exit status = %d, want %d", code, tc.code)
			}
			if tc.stdout == "" && stdout != "" || !strings.Contains(stdout, tc.stdout) {
				t.Errorf("standard output = %q, want %q", stdout, tc.stdout)
			}
			if tc.stderr == "" && stderr != "" || !strings.Contains(stderr, tc.stderr) {
				t.Errorf("standard error = %q, want %q", stderr, tc.stderr)
			}
			// None of these commands creates a configuration anywhere.
			absent(t, defaultPath)
			absent(t, a)
			absent(t, b)
		})
	}
}

func TestInitUsesTheDefaultPathWhenNoneIsGiven(t *testing.T) {
	defaultPath := isolate(t)
	code, stdout, stderr := command("init")
	if code != exitOK || stderr != "" || !strings.Contains(stdout, "Created "+defaultPath) {
		t.Fatalf("init = %d, %q, %q", code, stdout, stderr)
	}
	if info, err := os.Stat(defaultPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the default configuration: %v, %v", info, err)
	}
}

// A command line that is refused must leave every configuration as it is:
// the one it names and the default one that it might fall back to.
func TestRefusedCommandLineChangesNothing(t *testing.T) {
	defaultPath := isolate(t)
	if code, _, stderr := command("init", "--repo", "main=workspace/main", "--allow", "comment"); code != exitOK {
		t.Fatal(stderr)
	}
	named := configPath(t)
	if code, _, stderr := command("init", "--config", named, "--repo", "trial=workspace/disposable-repo", "--allow", "comment"); code != exitOK {
		t.Fatal(stderr)
	}
	other := configPath(t)
	wantDefault, wantNamed := read(t, defaultPath), read(t, named)

	for name, args := range map[string][]string{
		"an action hidden by a later --allow": {"init", "--config", named, "--repo", "second=workspace/second", "--allow", "merge", "--allow", "approve"},
		"--allow twice":                       {"init", "--config", named, "--repo", "second=workspace/second", "--allow", "comment", "--allow", "decline"},
		"--repo twice":                        {"init", "--config", named, "--repo", "second=workspace/second", "--repo", "third=workspace/third"},
		"--config twice":                      {"init", "--config", named, "--config", other, "--repo", "second=workspace/second"},
		"an empty --config with --repo":       {"init", "--config", "", "--repo", "second=workspace/second", "--allow", "approve"},
		"an empty --config":                   {"init", "--config", ""},
		"an unknown action":                   {"init", "--config", named, "--repo", "second=workspace/second", "--allow", "merge"},
		"mcp with an empty --config":          {"mcp", "--config", ""},
		"mcp with --config twice":             {"mcp", "--config", named, "--config", other},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := command(args...)
			if code != exitUsage {
				t.Errorf("exit status = %d, want %d (%s)", code, exitUsage, stderr)
			}
			if stdout != "" {
				t.Errorf("standard output = %q, want nothing", stdout)
			}
			if read(t, defaultPath) != wantDefault {
				t.Error("the default configuration was changed")
			}
			if read(t, named) != wantNamed {
				t.Error("the named configuration was changed")
			}
			absent(t, other)
		})
	}
}

// Separate processes that add repositories at the same moment must not lose
// each other's work, and only one of them can take an alias.
func TestInitFromSeveralProcesses(t *testing.T) {
	path := configPath(t)
	if code, _, stderr := command("init", "--config", path, "--repo", "first=workspace/first", "--allow", "comment"); code != exitOK {
		t.Fatal(stderr)
	}
	const processes = 12
	together := func(repo func(i int) string) (succeeded int, failures []string) {
		cmds := make([]*exec.Cmd, processes)
		errs := make([]bytes.Buffer, processes)
		for i := range cmds {
			cmds[i] = exec.Command(binary, "init", "--config", path, "--repo", repo(i), "--allow", "comment")
			cmds[i].Stderr = &errs[i]
		}
		for _, cmd := range cmds {
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
		}
		for i, cmd := range cmds {
			if cmd.Wait() == nil {
				succeeded++
			} else {
				failures = append(failures, errs[i].String())
			}
		}
		return succeeded, failures
	}
	aliases := func() map[string]any {
		var file struct {
			Repositories map[string]any `json:"repositories"`
		}
		if err := json.Unmarshal([]byte(read(t, path)), &file); err != nil {
			t.Fatal(err)
		}
		return file.Repositories
	}

	succeeded, failures := together(func(i int) string { return fmt.Sprintf("p%02d=workspace/p%02d", i, i) })
	if succeeded != processes {
		t.Errorf("%d of %d processes succeeded: %v", succeeded, processes, failures)
	}
	got := aliases()
	for i := range processes {
		if _, ok := got[fmt.Sprintf("p%02d", i)]; !ok {
			t.Errorf("the repository p%02d of a successful process is lost", i)
		}
	}
	if len(got) != processes+1 {
		t.Errorf("the configuration has %d repositories, want %d", len(got), processes+1)
	}

	succeeded, failures = together(func(i int) string { return fmt.Sprintf("same=workspace/s%02d", i) })
	if succeeded != 1 {
		t.Errorf("%d processes took the alias, want exactly 1", succeeded)
	}
	for _, stderr := range failures {
		if !strings.Contains(stderr, "already configured") {
			t.Errorf("a process failed for another reason: %q", stderr)
		}
	}
	if got := aliases(); len(got) != processes+2 {
		t.Errorf("the configuration has %d repositories, want %d", len(got), processes+2)
	}
}

func TestInit(t *testing.T) {
	path := configPath(t)

	code, stdout, stderr := command("init", "--config", path)
	if code != exitOK || stderr != "" || !strings.Contains(stdout, "Created "+path) {
		t.Fatalf("init = %d, %q, %q", code, stdout, stderr)
	}
	if info, _ := os.Stat(filepath.Dir(path)); info.Mode().Perm() != 0o700 {
		t.Errorf("directory mode = %04o, want 0700", info.Mode().Perm())
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %04o, want 0600", info.Mode().Perm())
	}
	created := read(t, path)

	// A second init leaves the configuration alone.
	code, stdout, stderr = command("init", "--config", path)
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, "already exists") {
		t.Errorf("second init = %d, %q, %q", code, stdout, stderr)
	}
	if read(t, path) != created {
		t.Error("the second init changed the configuration")
	}

	code, stdout, stderr = command("init", "--config", path, "--repo", "trial=workspace/disposable-repo", "--allow", "comment, approve")
	if code != exitOK || stderr != "" || !strings.Contains(stdout, `Added repository "trial"`) || !strings.Contains(stdout, "dry-run") {
		t.Fatalf("init --repo = %d, %q, %q", code, stdout, stderr)
	}
	var file struct {
		Repositories map[string]struct {
			Repository string   `json:"repository"`
			Mode       string   `json:"mode"`
			Allow      []string `json:"allow"`
			Disclosure bool     `json:"disclosure"`
		} `json:"repositories"`
	}
	if err := json.Unmarshal([]byte(read(t, path)), &file); err != nil {
		t.Fatal(err)
	}
	r := file.Repositories["trial"]
	if r.Repository != "workspace/disposable-repo" || r.Mode != "dry-run" || !r.Disclosure || strings.Join(r.Allow, ",") != "comment,approve" {
		t.Errorf("repository = %+v", r)
	}
	if strings.Contains(read(t, path), `"live"`) {
		t.Error("init wrote live mode")
	}

	// The same alias again is refused.
	added := read(t, path)
	code, stdout, stderr = command("init", "--config", path, "--repo", "trial=workspace/other")
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, "already configured") {
		t.Errorf("init with a taken alias = %d, %q, %q", code, stdout, stderr)
	}
	if read(t, path) != added {
		t.Error("the refused init changed the configuration")
	}
}

func TestInitWithRepositoryCreatesTheConfiguration(t *testing.T) {
	path := configPath(t)
	code, stdout, stderr := command("init", "--config", path, "--repo", "trial=workspace/disposable-repo")
	if code != exitOK || stderr != "" || !strings.Contains(stdout, "allow       nothing") {
		t.Fatalf("init --repo = %d, %q, %q", code, stdout, stderr)
	}
	if !strings.Contains(read(t, path), `"mode": "dry-run"`) {
		t.Errorf("the repository is not in dry-run mode:\n%s", read(t, path))
	}
}

func TestMCPServesNothingWithoutAValidConfiguration(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(broken, []byte(`{"account": {}, "repositories": {}, "token": "SECRET"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	open := filepath.Join(t.TempDir(), "config.json")
	if code, _, stderr := command("init", "--config", open); code != exitOK {
		t.Fatal(stderr)
	}
	if err := os.Chmod(open, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		path string
		want string
	}{
		"missing":        {configPath(t), "does not exist"},
		"invalid":        {broken, `unknown field "token"`},
		"open to others": {open, "open to other users"},
	} {
		t.Run(name, func(t *testing.T) {
			// The executable itself, so that its real standard output is seen.
			cmd := exec.Command(binary, "mcp", "--config", tc.path)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitFailure {
				t.Errorf("exit = %v, want status %d", err, exitFailure)
			}
			if stdout.Len() != 0 {
				t.Errorf("standard output = %q, want nothing", stdout.String())
			}
			if !strings.Contains(stderr.String(), "configuration "+tc.path) || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("standard error = %q, want the path and %q", stderr.String(), tc.want)
			}
			if strings.Contains(stderr.String(), "SECRET") {
				t.Errorf("standard error repeats a value of the file: %q", stderr.String())
			}
		})
	}
}

// session runs `hardline mcp` and talks to it in raw protocol lines.
type session struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr bytes.Buffer
	lines  []string
}

func startSession(t *testing.T) *session {
	t.Helper()
	path := configPath(t)
	if code, _, stderr := command("init", "--config", path, "--repo", "trial=workspace/disposable-repo", "--allow", "comment,approve"); code != exitOK {
		t.Fatal(stderr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	s := &session{t: t, cmd: exec.CommandContext(ctx, binary, "mcp", "--config", path)}
	var err error
	if s.stdin, err = s.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := s.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	s.stdout = bufio.NewReader(out)
	s.cmd.Stderr = &s.stderr
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *session) send(message string) {
	s.t.Helper()
	if _, err := io.WriteString(s.stdin, message+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

// receive reads one line of standard output as a JSON-RPC response.
func (s *session) receive() map[string]any {
	s.t.Helper()
	line, err := s.stdout.ReadString('\n')
	if err != nil {
		s.t.Fatalf("no answer: %v (standard error: %q)", err, s.stderr.String())
	}
	s.lines = append(s.lines, line)
	var message map[string]any
	if err := json.Unmarshal([]byte(line), &message); err != nil {
		s.t.Fatalf("standard output has a line that is not JSON: %q", line)
	}
	if message["jsonrpc"] != "2.0" {
		s.t.Fatalf("standard output has a line that is not JSON-RPC: %q", line)
	}
	return message
}

// end closes the input and checks that the server leaves quietly, having
// written nothing but the answers that were read.
func (s *session) end() {
	s.t.Helper()
	s.stdin.Close()
	rest, _ := io.ReadAll(s.stdout)
	if len(rest) != 0 {
		s.t.Errorf("standard output has more than the answers: %q", rest)
	}
	if err := s.cmd.Wait(); err != nil {
		s.t.Errorf("the server did not exit cleanly: %v", err)
	}
	if s.stderr.Len() != 0 {
		s.t.Errorf("standard error = %q, want nothing", s.stderr.String())
	}
}

func member(t *testing.T, object map[string]any, name string) map[string]any {
	t.Helper()
	value, ok := object[name].(map[string]any)
	if !ok {
		t.Fatalf("%q is missing or is not an object in %v", name, object)
	}
	return value
}

// The handshake of the protocol versions before 2026-07-28.
func TestMCPInitialize(t *testing.T) {
	s := startSession(t)
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`)
	answer := s.receive()
	if answer["id"] != float64(1) {
		t.Errorf("id = %v, want 1", answer["id"])
	}
	result := member(t, answer, "result")
	if result["protocolVersion"] != "2025-11-25" {
		t.Errorf("protocolVersion = %v, want 2025-11-25", result["protocolVersion"])
	}
	info := member(t, result, "serverInfo")
	if info["name"] != "hardline" || info["version"] != version {
		t.Errorf("serverInfo = %v", info)
	}
	onlyTools(t, member(t, result, "capabilities"))
	s.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// The tools, and a call of each that is refused on this machine: the
	// configuration of the session is bound to no account, and no review
	// is open. The executable has the real network and the real Keychain,
	// and none of this may come near either.
	s.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var names []string
	for _, entry := range member(t, s.receive(), "result")["tools"].([]any) {
		names = append(names, entry.(map[string]any)["name"].(string))
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"list_threads", "open_review", "read_patch", "set_draft", "show_draft", "submit_review"}) {
		t.Errorf("the tools are %v", names)
	}
	for id, tc := range []struct{ call, want string }{
		{`"name":"open_review","arguments":{"repo":"trial","change":"7"}`, "the account of the configuration is not bound to its identity. The owner runs hardline auth and starts the MCP server again"},
		{`"name":"open_review","arguments":{"repo":"another","change":"7"}`, "no repository is configured under this name"},
		{`"name":"open_review","arguments":{"repo":"trial","change":"7","url":"https://elsewhere.example/"}`, "the arguments are not what this tool takes"},
		{`"name":"read_patch","arguments":{"review_id":"review_00000000000000000000000000000001","file_id":"file_00000000000000000000000000000002"}`, "no such review in this process. A review ends with the process that opened it"},
		{`"name":"list_threads","arguments":{"review_id":"review_00000000000000000000000000000001"}`, "no such review in this process. A review ends with the process that opened it"},
		{`"name":"set_draft","arguments":{"review_id":"review_00000000000000000000000000000001","comments":[],"decision":"keep"}`, "no such review in this process. A review ends with the process that opened it"},
		{`"name":"show_draft","arguments":{"review_id":"review_00000000000000000000000000000001"}`, "no such review in this process. A review ends with the process that opened it"},
		{`"name":"submit_review","arguments":{"review_id":"review_00000000000000000000000000000001","plan_id":"plan_1"}`, "no such review in this process. A review ends with the process that opened it"},
	} {
		s.send(`{"jsonrpc":"2.0","id":` + strconv.Itoa(id+3) + `,"method":"tools/call","params":{` + tc.call + `}}`)
		answer := s.receive()
		result := member(t, answer, "result")
		content, _ := result["content"].([]any)
		if answer["id"] != float64(id+3) || result["isError"] != true || len(content) != 1 || content[0].(map[string]any)["text"] != tc.want || result["structuredContent"] != nil {
			t.Errorf("the call {%s} was answered with %v", tc.call, answer)
		}
	}
	s.end()
	t.Logf("standard output of the session:\n%s", strings.Join(s.lines, ""))
}

// onlyTools checks that the server says of itself that it has tools, that
// their list does not change, and nothing else.
func onlyTools(t *testing.T, capabilities map[string]any) {
	t.Helper()
	if tools := member(t, capabilities, "tools"); len(capabilities) != 1 || len(tools) != 0 {
		t.Errorf("capabilities = %v, want the tools alone", capabilities)
	}
}

// The discovery request that replaces the handshake from 2026-07-28 on.
func TestMCPDiscover(t *testing.T) {
	s := startSession(t)
	s.send(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"test","version":"0"},"io.modelcontextprotocol/clientCapabilities":{}}}}`)
	result := member(t, s.receive(), "result")
	info := member(t, member(t, result, "_meta"), "io.modelcontextprotocol/serverInfo")
	if info["name"] != "hardline" || info["version"] != version {
		t.Errorf("serverInfo = %v", info)
	}
	onlyTools(t, member(t, result, "capabilities"))
	versions, _ := result["supportedVersions"].([]any)
	if len(versions) == 0 || versions[0] != "2026-07-28" {
		t.Errorf("supportedVersions = %v, want 2026-07-28 first", versions)
	}
	s.end()
}

// A client that does not close the input stops the server with a signal.
func TestMCPStopsQuietlyOnSIGTERM(t *testing.T) {
	s := startSession(t)
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`)
	s.receive()
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	rest, _ := io.ReadAll(s.stdout)
	if err := s.cmd.Wait(); err != nil {
		t.Errorf("the server did not exit cleanly: %v", err)
	}
	if len(rest) != 0 || s.stderr.Len() != 0 {
		t.Errorf("the server wrote on its way out: %q, %q", rest, s.stderr.String())
	}
}

// A real client, the one of the SDK, connects to the executable.
func TestMCPClientConnects(t *testing.T) {
	path := configPath(t)
	if code, _, stderr := command("init", "--config", path); code != exitOK {
		t.Fatal(stderr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	cs, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.Command(binary, "mcp", "--config", path)}, nil)
	if err != nil {
		t.Fatalf("the client cannot connect: %v", err)
	}
	result := cs.InitializeResult()
	if result.ServerInfo == nil || result.ServerInfo.Name != "hardline" {
		t.Errorf("serverInfo = %+v", result.ServerInfo)
	}
	if c := result.Capabilities; c == nil || c.Tools == nil || c.Tools.ListChanged || c.Logging != nil || c.Prompts != nil || c.Resources != nil || c.Completions != nil {
		t.Errorf("the capabilities are %+v", c)
	}
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 6 {
		t.Fatalf("the tools are %+v (%v)", tools, err)
	}
	// A call that is refused on this machine: the configuration has no
	// repository.
	refused, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "open_review", Arguments: map[string]any{"repo": "trial", "change": "7"}})
	if err != nil || !refused.IsError || len(refused.Content) != 1 || refused.Content[0].(*mcp.TextContent).Text != "no repository is configured under this name" {
		t.Errorf("the call was answered with %+v (%v)", refused, err)
	}
	if err := cs.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
}
