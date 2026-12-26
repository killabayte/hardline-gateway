//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/bitbucket/bitbuckettest"
	"github.com/killabayte/hardline-gateway/internal/config"
	"github.com/killabayte/hardline-gateway/internal/mcpserver"
)

// change answers as Bitbucket Cloud does for one open pull request, number
// 7 of the repository of the trial, to the two accounts of the stand-in.
func change(w http.ResponseWriter, r *http.Request) {
	const (
		source = "a826c0c0b4a81d7dce0f1b8a78bb58108e37d113"
		target = "8c9322eacdd70fe54c80ab30c119517b6da514ee"
		byName = "/2.0/repositories/workspace/disposable-repo/"
		byID   = "/2.0/repositories/workspace/" + trialID + "/"
		inRepo = `"repository": {"uuid": "` + trialID + `"}`
	)
	account := map[string]string{"Bearer " + marker: actorID, "Bearer " + stranger: strangerID}[r.Header.Get("Authorization")]
	answer, media := "", "application/json"
	switch r.URL.Path {
	case "/2.0/user":
		answer = `{"type": "user", "uuid": "` + account + `", "display_name": "` + remoteText + `"}`
	case byName + "pullrequests/7":
		answer = `{"type": "pullrequest", "id": 7, "state": "OPEN", "title": "A title", "summary": {"raw": "A description"},
			"source": {"branch": {"name": "feature/one"}, "commit": {"hash": "` + source[:12] + `"}, ` + inRepo + `},
			"destination": {"branch": {"name": "main"}, "commit": {"hash": "` + target[:12] + `"}, ` + inRepo + `}}`
	case byName + "commit/" + source[:12]:
		answer = `{"type": "commit", "hash": "` + source + `", ` + inRepo + `}`
	case byName + "commit/" + target[:12]:
		answer = `{"type": "commit", "hash": "` + target + `", ` + inRepo + `}`
	case byID + "refs/branches":
		answer = `{"pagelen": 10, "values": [
			{"type": "branch", "name": "feature/one", "target": {"type": "commit", "hash": "` + source + `", ` + inRepo + `}},
			{"type": "branch", "name": "main", "target": {"type": "commit", "hash": "` + target + `", ` + inRepo + `}}]}`
	case byID + "diffstat/" + source + ".." + target:
		answer = `{"pagelen": 500, "values": [{"type": "diffstat", "status": "added", "lines_added": 1, "lines_removed": 0, "old": null, "new": {"type": "commit_file", "path": "one.txt"}}]}`
	case byID + "diff/" + source + ".." + target:
		answer, media = "diff --git a/one.txt b/one.txt\nnew file mode 100644\nindex 0000000..1111111\n--- /dev/null\n+++ b/one.txt\n@@ -0,0 +1 @@\n+first\n", "text/plain"
	case byID + "pullrequests/7/comments":
		answer = `{"pagelen": 100, "values": [{"type": "pullrequest_comment", "id": 1, "content": {"raw": "a comment"}}]}`
	}
	if account == "" || answer == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(map[bool]int{true: 401, false: 404}[account == ""])
		io.WriteString(w, `{"type": "error", "error": {"message": "`+remoteText+` `+r.Header.Get("Authorization")+`"}}`)
		return
	}
	w.Header().Set("Content-Type", media)
	io.WriteString(w, answer)
}

// The MCP server of the command reads the token of its own configuration,
// when the first review asks for it, and reaches the forge through the
// network of the program and nothing else.
func TestMCPOpensAReviewWithTheTokenOfItsConfiguration(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hardline")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(boundTrial("dry-run")), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	fixture := bitbuckettest.Start(t, "api.bitbucket.org", http.HandlerFunc(change))
	kept := &vaults{tokens: map[string]string{}}
	var stdout, stderr bytes.Buffer
	p := &program{stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr, network: fixture.Network, keychain: kept.open}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// connect starts a server as `hardline mcp` does, and a client of it.
	connect := func() *mcp.ClientSession {
		t.Helper()
		serverSide, clientSide := mcp.NewInMemoryTransports()
		if _, err := mcpserver.New(p.serving(cfg)).Connect(ctx, serverSide, nil); err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientSide, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		return cs
	}
	// call returns the text of the result, which no secret may be in, and
	// whether the call failed.
	call := func(cs *mcp.ClientSession, tool string, arguments map[string]any) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Errorf("%s shows %q: %s", tool, secret, text)
			}
		}
		return text, res.IsError
	}
	open := map[string]any{"repo": "trial", "change": "7"}

	cs := connect()
	if tools, err := cs.ListTools(ctx, nil); err != nil || len(tools.Tools) != 3 {
		t.Fatalf("the tools are %+v (%v)", tools, err)
	}
	// Until a review is asked for, neither the Keychain nor the forge is.
	if kept.loads != 0 || len(kept.opened) != 0 || len(fixture.Requests()) != 0 {
		t.Errorf("%d readings of the Keychain and %d requests before any review", kept.loads, len(fixture.Requests()))
	}
	// Without a token there is no review, and nothing is sent.
	if text, failed := call(cs, "open_review", open); !failed || text != "the token of the owner could not be read. The owner runs: hardline doctor" {
		t.Errorf("without a token: %q", text)
	}
	if len(fixture.Requests()) != 0 {
		t.Errorf("%d requests without a token", len(fixture.Requests()))
	}
	// With the token of this configuration, and of no other place.
	location, err := config.Location(path)
	if err != nil {
		t.Fatal(err)
	}
	kept.tokens["another place"] = stranger
	kept.tokens[location] = marker
	text, failed := call(cs, "open_review", open)
	if failed {
		t.Fatalf("open_review: %s", text)
	}
	var opened struct {
		Review string `json:"review_id"`
		Actor  string `json:"actor_id"`
		Files  []struct {
			ID   string `json:"file_id"`
			Path string `json:"new_path"`
		} `json:"files"`
	}
	if err := json.Unmarshal([]byte(text), &opened); err != nil || len(opened.Files) != 1 || opened.Files[0].Path != "one.txt" || opened.Actor != actorID {
		t.Fatalf("open_review says %s (%v)", text, err)
	}
	if text, failed := call(cs, "read_patch", map[string]any{"review_id": opened.Review, "file_id": opened.Files[0].ID}); failed || !strings.Contains(text, `+first\n`) {
		t.Errorf("read_patch says %s", text)
	}
	if text, failed := call(cs, "list_threads", map[string]any{"review_id": opened.Review}); failed || !strings.Contains(text, `"body":"a comment"`) || !strings.Contains(text, `"coverage_complete":true`) {
		t.Errorf("list_threads says %s", text)
	}
	// The token that was shown to be of the account is the one that is
	// used from then on: the Keychain is not read again.
	loads := kept.loads
	if text, failed := call(cs, "open_review", open); failed {
		t.Fatalf("a second review: %s", text)
	}
	if kept.loads != loads || loads != 2 || len(kept.opened) != 2 || kept.opened[0] != location || kept.opened[1] != location {
		t.Errorf("the Keychain was read %d times, then %d, at %v", loads, kept.loads, kept.opened)
	}
	// Every request went to the origin, as a GET, in the name of the
	// program and with this token.
	requests := fixture.Requests()
	if len(requests) != 1+11+11 {
		t.Errorf("%d requests for two reviews", len(requests))
	}
	for _, r := range requests {
		if r.Method != "GET" || r.Host != "api.bitbucket.org" || r.ServerName != "api.bitbucket.org" || r.Authorization != "Bearer "+marker {
			t.Errorf("a request arrived as %s for %s, with the token of the configuration: %v", r.Method, r.Host, r.Authorization == "Bearer "+marker)
		}
	}
	for _, address := range fixture.Dials() {
		if address != "api.bitbucket.org:443" {
			t.Errorf("a connection was opened to %s", address)
		}
	}

	// A token of another account opens nothing, in a process of its own.
	kept.tokens[location] = stranger
	other := connect()
	before := len(fixture.Requests())
	for range 2 {
		if text, failed := call(other, "open_review", open); !failed || !strings.HasPrefix(text, "the token belongs to another account than the one this configuration is bound to.") {
			t.Errorf("with the token of another account: %q", text)
		}
	}
	if got := len(fixture.Requests()) - before; got != 1 {
		t.Errorf("%d requests with the token of another account", got)
	}
	// And the first process goes on with what it has.
	if text, failed := call(cs, "list_threads", map[string]any{"review_id": opened.Review}); failed {
		t.Errorf("the first process says %s", text)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("the server wrote %q and %q", stdout.String(), stderr.String())
	}
}
