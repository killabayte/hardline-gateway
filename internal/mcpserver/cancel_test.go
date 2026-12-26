package mcpserver

import (
	"context"
	stdjson "encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// request is the context of a call in the moment after its caller gave up:
// whoever asks it is told so, and those who wait have not heard yet.
//
// A context of the SDK is in that state between the cancellation and the
// goroutine that carries it over to the work of the call, which Go starts
// for a function that is registered with context.AfterFunc. Here the test
// decides how long the moment lasts: it lasts until told is closed, and
// these tests never close it.
type request struct {
	context.Context
	gone atomic.Bool
	told chan struct{}
}

func asked() *request {
	return &request{Context: context.Background(), told: make(chan struct{})}
}

func (r *request) giveUp()               { r.gone.Store(true) }
func (r *request) Done() <-chan struct{} { return r.told }

func (r *request) Err() error {
	if r.gone.Load() {
		return context.Canceled
	}
	return nil
}

// through calls a tool of the gateway through its handler, as the SDK does,
// with the context of a request. The arguments are checked first, as for
// every call. before and after, where set, run around the work of the tool,
// which is everything from there to the answer that it made.
func through(t *testing.T, g *gateway, req context.Context, name string, arguments map[string]any, before, after func()) (text string, failed bool) {
	t.Helper()
	raw, err := stdjson.Marshal(arguments)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range g.tools() {
		if tool.name != name {
			continue
		}
		around := func(work func() (answer, error)) (answer, error) {
			if before != nil {
				before()
			}
			made, err := work()
			if after != nil {
				after()
			}
			return made, err
		}
		if work := tool.run; work != nil {
			tool.run = func(ctx context.Context, args map[string]string) (answer, error) {
				return around(func() (answer, error) { return work(ctx, args) })
			}
		}
		if work := tool.take; work != nil {
			tool.take = func(ctx context.Context, raw []byte) (answer, error) {
				return around(func() (answer, error) { return work(ctx, raw) })
			}
		}
		res, err := tool.handler(g.life)(req, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: name, Arguments: raw}})
		if err != nil {
			t.Fatal(err)
		}
		return textOfResult(t, res), res.IsError
	}
	t.Fatalf("the gateway has no tool %q", name)
	return "", false
}

// reviewOf opens a review of the one change of a forge for a caller that
// waits, and returns its handle and that of its one file.
func reviewOf(t *testing.T, g *gateway) (review, file string) {
	t.Helper()
	text, failed := through(t, g, context.Background(), "open_review", openTrial, nil, nil)
	var opened struct {
		Review string `json:"review_id"`
		Files  []struct {
			ID string `json:"file_id"`
		} `json:"files"`
	}
	if err := stdjson.Unmarshal([]byte(text), &opened); failed || err != nil || len(opened.Files) != 1 {
		t.Fatalf("open_review says %s (%v)", text, err)
	}
	return opened.Review, opened.Files[0].ID
}

// A caller gives up while its page is being made. The server knows it at
// once: the context of the request says so. The news has not yet come to
// the context that the work of the call has, since another goroutine
// carries it there.
//
// Nothing may be recorded as delivered in that moment. The SDK drops the
// answer to a request that was cancelled, so the page would count as read
// by a caller that never got it, and the last such page would make the
// coverage complete.
func TestAPageIsNotDeliveredToACallerThatJustGaveUp(t *testing.T) {
	for _, when := range []string{"before the page is made", "after the page is made"} {
		t.Run(when, func(t *testing.T) {
			g := gatewayFor(t, context.Background(), nil, holding("").Connect)
			id, file := reviewOf(t, g)
			held, _ := g.store.Review(id)
			// giving returns what runs around the work of a call, for a
			// caller that gives up at this point of it.
			giving := func(req *request) (before, after func()) {
				if when == "before the page is made" {
					return req.giveUp, nil
				}
				return nil, req.giveUp
			}
			// The discussion first. It has one page, which is empty.
			req := asked()
			before, after := giving(req)
			if text, failed := through(t, g, req, "list_threads", map[string]any{"review_id": id}, before, after); !failed || text != saidUnhanded {
				t.Errorf("list_threads for a caller that gave up: %s", text)
			}
			if c := held.Coverage(); c.Discussion.Delivered != 0 || c.PatchesDelivered != 0 || c.Complete {
				t.Errorf("after it the review says %+v", c)
			}
			if text, failed := through(t, g, context.Background(), "list_threads", map[string]any{"review_id": id}, nil, nil); failed {
				t.Fatalf("list_threads: %s", text)
			}
			// Now the one page of the one patch is all that is unread.
			req = asked()
			before, after = giving(req)
			if text, failed := through(t, g, req, "read_patch", map[string]any{"review_id": id, "file_id": file}, before, after); !failed || text != saidUnhanded {
				t.Errorf("read_patch for a caller that gave up: %s", text)
			}
			if c := held.Coverage(); c.PatchesDelivered != 0 || len(c.Unread) != 1 || c.Complete {
				t.Errorf("after it the review says %+v", c)
			}
			// The page is there for a caller that waits, and only that
			// makes the coverage complete.
			if text, failed := through(t, g, context.Background(), "read_patch", map[string]any{"review_id": id, "file_id": file}, nil, nil); failed {
				t.Fatalf("read_patch: %s", text)
			}
			if c := held.Coverage(); c.PatchesDelivered != 1 || len(c.Unread) != 0 || !c.Complete {
				t.Errorf("after a page that was handed over the review says %+v", c)
			}
		})
	}
}

// The same moment for a new review: at whatever point of open_review its
// caller gives up, no review is opened, and nothing more is asked for it.
func TestNoReviewIsOpenedForACallerThatJustGaveUp(t *testing.T) {
	for name, tc := range map[string]struct {
		// at names the call to the forge during which the caller gives
		// up, by its kind and its number. Without it the caller gives up
		// before the work of the tool, or after it.
		at     string
		n      int32
		before bool
		// What was asked by the end, of the credential, the account, a
		// change, a comparison and a discussion.
		asked [5]int32
		says  string
	}{
		"once its arguments are checked":         {before: true, asked: [5]int32{}, says: saidCancelled},
		"while the credential is read":           {at: "the credential", n: 1, asked: [5]int32{1, 0, 0, 0, 0}, says: saidCancelled},
		"while the account is asked for":         {at: "the account", n: 1, asked: [5]int32{1, 1, 0, 0, 0}, says: saidCancelled},
		"while the change is read first":         {at: "the change", n: 1, asked: [5]int32{1, 1, 1, 0, 0}, says: saidCancelled},
		"while the change is read again":         {at: "the change", n: 2, asked: [5]int32{1, 1, 2, 1, 1}, says: saidCancelled},
		"when the review is made and not handed": {asked: [5]int32{1, 1, 2, 1, 1}, says: saidUnhanded},
	} {
		t.Run(name, func(t *testing.T) {
			f := holding("")
			g := gatewayFor(t, context.Background(), nil, f.Connect)
			req := asked()
			f.on = func(at string, n int32) {
				if at == tc.at && n == tc.n {
					req.giveUp()
				}
			}
			var before, after func()
			switch {
			case tc.before:
				before = req.giveUp
			case tc.at == "":
				after = req.giveUp
			}
			if text, failed := through(t, g, req, "open_review", openTrial, before, after); !failed || text != tc.says {
				t.Errorf("open_review says %s", text)
			}
			if !req.gone.Load() {
				t.Fatal("the caller did not give up")
			}
			if got := f.asked(); got != tc.asked {
				t.Errorf("the credential, the account, a change, a comparison and a discussion were asked for %v times, and not %v", got, tc.asked)
			}
			if reviews, content := g.store.Held(); reviews != 0 || content != 0 {
				t.Errorf("the server holds %d reviews of %d bytes", reviews, content)
			}
			// Nothing of it is left: the next caller has its turn and its
			// review.
			f.on = nil
			reviewOf(t, g)
			if reviews, _ := g.store.Held(); reviews != 1 {
				t.Errorf("after the next call the server holds %d reviews", reviews)
			}
		})
	}
}

// Work that waits does not ask: it has to be told. A call that waits for
// the credential ends when its caller gives up, as one does that waits for
// the Keychain or for the forge.
func TestWorkThatWaitsEndsWhenItsCallerGivesUp(t *testing.T) {
	entered := make(chan struct{})
	g := gatewayFor(t, context.Background(), nil, func(ctx context.Context) (Forge, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	var open tool
	for _, tool := range g.tools() {
		if tool.name == "open_review" {
			open = tool
		}
	}
	raw, err := stdjson.Marshal(openTrial)
	if err != nil {
		t.Fatal(err)
	}
	called, giveUp := context.WithCancel(context.Background())
	defer giveUp()
	done := make(chan *mcp.CallToolResult, 1)
	go func() {
		res, _ := open.handler(g.life)(called, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: open.name, Arguments: raw}})
		done <- res
	}()
	soon(t, "the call waits for the credential", entered)
	select {
	case res := <-done:
		t.Fatalf("the call came back before its caller gave up: %+v", res)
	default:
	}
	giveUp()
	select {
	case res := <-done:
		if !res.IsError || textOfResult(t, res) != saidCancelled {
			t.Errorf("the call came back with %+v", res)
		}
	case <-time.After(patience):
		t.Fatalf("the call still waits %v after its caller gave up", patience)
	}
	if reviews, content := g.store.Held(); reviews != 0 || content != 0 {
		t.Errorf("the server holds %d reviews of %d bytes", reviews, content)
	}
}

// The context of a call says that it has ended as soon as its request has,
// or the life of its server, also while neither has told those who wait.
// From then on the work of the call has ended too.
func TestTheContextOfACallAsksItsCallAndItsLife(t *testing.T) {
	for name, end := range map[string]func(called, life *request){
		"the call was given up":            func(called, _ *request) { called.giveUp() },
		"the server was told to stop":      func(_, life *request) { life.giveUp() },
		"both, the one and then the other": func(called, life *request) { called.giveUp(); life.giveUp() },
	} {
		called, life := asked(), asked()
		work, stop := context.WithCancel(context.Background())
		ctx := &calling{Context: work, life: life, called: called, end: stop}
		if err := ctx.Err(); err != nil || work.Err() != nil {
			t.Errorf("%s: before it, Err = %v, and the work says %v", name, err, work.Err())
		}
		end(called, life)
		select {
		case <-ctx.Done():
			t.Errorf("%s: those who wait were told before anybody asked", name)
		default:
		}
		if err := ctx.Err(); err != context.Canceled {
			t.Errorf("%s: Err = %v", name, err)
		}
		select {
		case <-ctx.Done():
		default:
			t.Errorf("%s: the work goes on after Err said that the call has ended", name)
		}
		if err := ctx.Err(); err != context.Canceled || work.Err() != context.Canceled {
			t.Errorf("%s: asked again, Err = %v, and the work says %v", name, err, work.Err())
		}
		stop()
	}
}
