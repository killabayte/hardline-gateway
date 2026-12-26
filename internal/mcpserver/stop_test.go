package mcpserver

import (
	"context"
	"crypto/rand"
	stdjson "encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// held is the way to a forge on which one answer is held back until a test
// lets it go: that of the credential, of the account or of the change. The
// answer comes then, whatever became of the caller meanwhile, as one does
// that was under way.
type held struct {
	at      string        // "the credential", "the account", "the change", or nowhere
	entered chan struct{} // closed when the call that is held has begun
	release chan struct{} // closed to let it answer
	once    sync.Once
	// on, when set, runs in the middle of every call, with the kind of the
	// call and its number, counted from one for each kind.
	on func(at string, n int32)

	connect, viewer, inspect, compare, threads atomic.Int32
}

// letGo lets the held answer come. A test does that on every way out: a
// client does not close while a call of it is still held.
func (h *held) letGo() { h.once.Do(func() { close(h.release) }) }

// soon waits for what a test expects to happen at once, and ends the test
// where it does not.
func soon(t *testing.T, what string, happened <-chan struct{}) {
	t.Helper()
	select {
	case <-happened:
	case <-time.After(patience):
		t.Fatalf("%s: not within %v", what, patience)
	}
}

// patience is how long a test waits for what takes no time. A request to
// the forge is given up by itself after three times as long.
const patience = 10 * time.Second

func holding(at string) *held {
	return &held{at: at, entered: make(chan struct{}), release: make(chan struct{})}
}

// hold keeps the first call of its kind, where that is the kind to keep.
func (h *held) hold(at string, n int32) {
	if h.on != nil {
		h.on(at, n)
	}
	if h.at == at && n == 1 {
		close(h.entered)
		<-h.release
	}
}

func (h *held) Connect(context.Context) (Forge, error) {
	h.hold("the credential", h.connect.Add(1))
	return h, nil
}

func (h *held) Viewer(context.Context) (string, error) {
	h.hold("the account", h.viewer.Add(1))
	return testActor, nil
}

func (h *held) Reader(forge.Repo) (review.Source, error) { return h, nil }

func (h *held) Inspect(_ context.Context, change forge.ChangeRef, _ string) (forge.State, error) {
	h.hold("the change", h.inspect.Add(1))
	return forge.State{Verdict: forge.VerdictNone, Meta: forge.Meta{Author: forge.Account{ID: "{99999999-8888-7777-6666-555555555555}"}}, Pin: forge.Pin{
		Repo: change.Repo, Change: change.Change,
		Source: strings.Repeat("a", 40), Destination: strings.Repeat("b", 40),
		SourceBranch: "feature", TargetBranch: "main", Semantics: forge.Topic,
	}}, nil
}

func (h *held) Compare(context.Context, forge.Pin) (forge.Comparison, error) {
	h.compare.Add(1)
	return forge.Comparison{Files: []forge.FileChange{{Status: forge.Added, NewPath: "one.txt", Added: 1, Patch: []byte("@@ -0,0 +1 @@\n+x\n")}}}, nil
}

func (h *held) Threads(context.Context, forge.ChangeRef) (forge.ThreadSet, error) {
	h.hold("the discussion", h.threads.Add(1))
	return forge.ThreadSet{}, nil
}

// asked is how often each thing was asked of the way to the forge: the
// credential, the account, a change, a comparison and a discussion.
func (h *held) asked() [5]int32 {
	return [5]int32{h.connect.Load(), h.viewer.Load(), h.inspect.Load(), h.compare.Load(), h.threads.Load()}
}

// clientOf connects a client to a server of the gateway that serves the
// connection for as long as it is there, whatever becomes of the gateway.
func clientOf(t *testing.T, g *gateway) *mcp.ClientSession {
	t.Helper()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := g.server().Connect(context.Background(), serverSide, nil); err != nil {
		t.Fatal(err)
	}
	return clientTo(t, clientSide)
}

func clientTo(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

var openTrial = map[string]any{"repo": "trial", "change": "7"}

const (
	saidCancelled = "the forge could not be read: the call was cancelled"
	saidUnhanded  = "the call was cancelled. Nothing was recorded as delivered"
)

// A server that is told to stop while it is busy.
//
// One review is being captured and waits: for the credential, for the
// account of the token, or for the forge to say what the change is. A
// second call waits for its turn. The client does nothing: it keeps its
// connection, and the contexts of its calls do not end. Then the life of
// the server ends, as it does on a signal, and after that the answer comes
// that the first call waited for.
//
// The SDK does not end the calls of a server on standard input that are
// under way, and waits for them. Left to it, the first capture would go on
// with its remaining requests and open its review. The calls that wait are
// ended by the SDK only when the first has answered into the connection
// that is closing, so that the second could begin as well.
func TestStoppingTheServerEndsItsCaptures(t *testing.T) {
	type outcome struct {
		res *mcp.CallToolResult
		err error
	}
	// What was asked by the end, of the credential, the account, a change,
	// a comparison and a discussion: the answer that was under way, and
	// nothing after it.
	held := map[string][5]int32{
		"the credential": {1, 0, 0, 0, 0},
		"the account":    {1, 1, 0, 0, 0},
		"the change":     {1, 1, 1, 0, 0},
	}
	for at, asked := range held {
		for name, run := range map[string]bool{"as Run serves it": true, "on a connection that stays": false} {
			t.Run("held at "+at+", "+name, func(t *testing.T) {
				f := holding(at)
				defer f.letGo()
				life, stop := context.WithCancel(context.Background())
				defer stop()
				checked := make(chan struct{}, 2)
				g := gatewayFor(t, life, checked, f.Connect)
				var client *mcp.ClientSession
				ended := make(chan error, 1)
				if run {
					// What Run does, on another transport than standard
					// input and output.
					serverSide, clientSide := mcp.NewInMemoryTransports()
					go func() { ended <- g.server().Run(life, serverSide) }()
					client = clientTo(t, clientSide)
				} else {
					client = clientOf(t, g)
				}
				call := func() chan outcome {
					done := make(chan outcome, 1)
					go func() {
						res, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "open_review", Arguments: openTrial})
						done <- outcome{res, err}
					}()
					return done
				}
				wait := func(what string, done chan outcome) outcome {
					t.Helper()
					select {
					case o := <-done:
						return o
					case <-time.After(patience):
						t.Fatalf("%s did not come back within %v", what, patience)
						return outcome{}
					}
				}

				first := call()
				soon(t, "the first call passes the checks of its arguments", checked)
				soon(t, "the first call is held at "+at, f.entered)
				second := call()
				// The second call has passed the checks of its arguments.
				// Asking for its turn is what it does next, and the pause
				// is for that step: what follows holds also if it had not
				// been taken yet.
				soon(t, "the second call passes the checks of its arguments", checked)
				time.Sleep(50 * time.Millisecond)

				stop()
				if !run {
					// The call that waited is told at once, while the
					// first is held still.
					if o := wait("the call that waited", second); o.err != nil || !o.res.IsError || textOfResult(t, o.res) != saidCancelled {
						t.Errorf("the call that waited: %+v, %v", o.res, o.err)
					}
				}
				// The answer comes that the first call waited for.
				f.letGo()
				if run {
					select {
					case err := <-ended:
						if !errors.Is(err, context.Canceled) {
							t.Errorf("Run = %v", err)
						}
					case <-time.After(patience):
						t.Fatalf("the server did not stop within %v", patience)
					}
					// The connection is gone, with an answer or without.
					for what, done := range map[string]chan outcome{"the capture under way": first, "the call that waited": second} {
						if o := wait(what, done); o.err == nil && !o.res.IsError {
							t.Errorf("%s came back with a review: %+v", what, o.res)
						}
					}
				} else if o := wait("the capture under way", first); o.err != nil || !o.res.IsError || textOfResult(t, o.res) != saidCancelled {
					t.Errorf("the capture under way: %+v, %v", o.res, o.err)
				}

				// The first capture stopped where it was, and the second
				// never began: the credential was read once. No review is
				// held.
				if got := f.asked(); got != asked {
					t.Errorf("the credential, the account, a change, a comparison and a discussion were asked for %v times, and not %v", got, asked)
				}
				if reviews, content := g.store.Held(); reviews != 0 || content != 0 {
					t.Errorf("the server holds %d reviews of %d bytes", reviews, content)
				}
			})
		}
	}
}

// After the end, a call begins nothing and delivers nothing, also where it
// would only read what the server holds.
func TestNothingIsDeliveredAfterTheEnd(t *testing.T) {
	f := holding("")
	life, stop := context.WithCancel(context.Background())
	defer stop()
	g := gatewayFor(t, life, nil, f.Connect)
	client := clientOf(t, g)
	call := func(tool string, arguments map[string]any) (string, bool) {
		t.Helper()
		res, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		return textOfResult(t, res), res.IsError
	}
	text, failed := call("open_review", openTrial)
	var opened struct {
		Review string `json:"review_id"`
		Files  []struct {
			ID string `json:"file_id"`
		} `json:"files"`
	}
	if err := stdjson.Unmarshal([]byte(text), &opened); failed || err != nil || len(opened.Files) != 1 {
		t.Fatalf("open_review says %s (%v)", text, err)
	}
	before := f.asked()

	stop()
	for tool, arguments := range map[string]map[string]any{
		"read_patch":   {"review_id": opened.Review, "file_id": opened.Files[0].ID},
		"list_threads": {"review_id": opened.Review},
	} {
		if text, failed := call(tool, arguments); !failed || text != saidUnhanded {
			t.Errorf("%s after the end: %s", tool, text)
		}
	}
	if text, failed := call("open_review", openTrial); !failed || text != saidCancelled {
		t.Errorf("open_review after the end: %s", text)
	}
	r, _ := g.store.Review(opened.Review)
	if c := r.Coverage(); c.PatchesDelivered != 0 || c.Discussion.Delivered != 0 || c.Complete {
		t.Errorf("after the end the review says %+v", c)
	}
	if reviews, _ := g.store.Held(); reviews != 1 || f.asked() != before {
		t.Errorf("the server holds %d reviews, and was asked %v, then %v", reviews, before, f.asked())
	}
}

// The credential is not read and the account is not asked for on behalf of
// a caller that gave up, and nothing is remembered of such a call.
func TestTheAccountIsNotCheckedForACallerThatGaveUp(t *testing.T) {
	f := holding("")
	g := gatewayFor(t, context.Background(), nil, f.Connect)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	account, err := g.verified(gone)
	var refused *forge.Refusal
	if account != nil || !errors.As(err, &refused) || refused.Reason != forge.Unavailable || !errors.Is(err, context.Canceled) || f.asked() != [5]int32{} {
		t.Errorf("verified = %v, %v, after %v", account, err, f.asked())
	}
	if account, err := g.verified(context.Background()); account == nil || err != nil || f.asked() != [5]int32{1, 1, 0, 0, 0} {
		t.Errorf("for the next caller: verified = %v, %v, after %v", account, err, f.asked())
	}
}

// A server whose life goes on is not touched by any of this: the same two
// calls, with a forge that takes its time, both open their reviews.
func TestABusyServerThatIsNotStopped(t *testing.T) {
	f := holding("the change")
	defer f.letGo()
	checked := make(chan struct{}, 2)
	g := gatewayFor(t, context.Background(), checked, f.Connect)
	client := clientOf(t, g)
	done := make(chan *mcp.CallToolResult, 2)
	call := func() {
		res, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: "open_review", Arguments: openTrial})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}
	go call()
	soon(t, "the first call passes the checks of its arguments", checked)
	soon(t, "the first call is held", f.entered)
	go call()
	soon(t, "the second call passes the checks of its arguments", checked)
	time.Sleep(50 * time.Millisecond)
	f.letGo()
	for range 2 {
		select {
		case res := <-done:
			if res == nil || res.IsError {
				t.Errorf("a call came back with %+v", res)
			}
		case <-time.After(patience):
			t.Fatalf("a call did not come back within %v", patience)
		}
	}
	if reviews, _ := g.store.Held(); reviews != 2 || f.asked() != [5]int32{1, 1, 4, 2, 2} {
		t.Errorf("the server holds %d reviews after %v", reviews, f.asked())
	}
}

// The name and the version of the server go into every result, where the
// SDK writes them. A build whose version would take more than the room
// that is kept for them serves nothing.
func TestTheIdentityOfTheServerIsBounded(t *testing.T) {
	encoded := func(version string) int {
		out, err := stdjson.Marshal(&mcp.Implementation{Name: Name, Version: version})
		if err != nil {
			t.Fatal(err)
		}
		return len(out)
	}
	longest := strings.Repeat("v", maxIdentity-encoded(""))
	if encoded(longest) != maxIdentity {
		t.Fatalf("the longest version makes an identity of %d bytes", encoded(longest))
	}
	for name, tc := range map[string]struct {
		version string
		fits    bool
	}{
		"the version of a release": {"1.2.3", true},
		"no version":               {"", true},
		"the longest that fits":    {longest, true},
		"one sign more":            {longest + "v", false},
		"a kibibyte":               {strings.Repeat("v", 1<<10), false},
		"signs that take room":     {strings.Repeat("<", maxIdentity/6), false},
		"as many of them as fit":   {strings.Repeat("<", (maxIdentity-encoded(""))/6), true},
		"signs of several bytes":   {strings.Repeat("€", maxIdentity/3), false},
		"control signs":            {strings.Repeat("\x01", maxIdentity/6), false},
	} {
		g, err := newGateway(context.Background(), Options{Version: tc.version, Config: boundConfig(t)}, rand.Reader)
		if tc.fits != (err == nil) || !tc.fits && (!errors.Is(err, ErrIdentity) || g != nil) {
			t.Errorf("%s: an identity of %d bytes: %v", name, encoded(tc.version), err)
		}
	}
	// What the SDK puts around the identity fits the other half of the
	// room: every result of the tests is measured on the wire for that.
	if maxIdentity*2 > protocolRoom {
		t.Errorf("the identity may take %d bytes of %d", maxIdentity, protocolRoom)
	}
}
