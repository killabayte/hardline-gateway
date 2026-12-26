package mcpserver

import (
	"bytes"
	"context"
	stdjson "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/killabayte/hardline-gateway/internal/forge"
	"github.com/killabayte/hardline-gateway/internal/review"
)

// The texts of the failures that a tool reports. Each is written here and
// holds nothing that anybody sent: no text of the forge, no argument of the
// call and no handle.
const (
	textArguments         = "the arguments are not what this tool takes"
	textInternal          = "Hardline could not make this answer. Nothing was recorded as delivered"
	textCancelled         = "the call was cancelled. Nothing was recorded as delivered"
	textUnknownRepository = "no repository is configured under this name"
	textUnboundAccount    = "the account of the configuration is not bound to its identity. The owner runs hardline auth and starts the MCP server again"
	textUnboundRepository = "the repository is not bound to its identity. The owner runs hardline auth and starts the MCP server again"
	textCredential        = "the token of the owner could not be read. The owner runs: hardline doctor"
	textViewer            = "the account of the token could not be checked"
	textAnotherAccount    = "the token belongs to another account than the one this configuration is bound to. No review is opened until the owner has run hardline auth and started the MCP server again"
	textNoReview          = "no such review in this process. A review ends with the process that opened it"
	textNoFile            = "no such file in this review"
	textNoPatchCursor     = "no such cursor for this file of this review"
	textNoThreadsCursor   = "no such cursor for the discussion of this review"
	textFull              = "this server holds as many reviews as it may. The owner starts the MCP server again to open more"
	textContent           = "this server holds as much captured content as it may. The owner starts the MCP server again to open more"
	textManyFiles         = "the change has more files than this release reviews"
	textLongTalk          = "the discussion is longer than this release reviews"
	textWide              = "the review is larger than one answer of this release may be"
	textResultWide        = "the answer is larger than one answer of this release may be. Nothing was recorded as delivered"

	textBusy            = "another call works with the draft of this review. This one changed nothing"
	textPlacedComment   = "anchor_id and reply_to are not supported in this release. Every comment is a general one. The draft was not changed"
	textLaterDecision   = "this decision is not supported in this release, which takes keep and approve. The draft was not changed"
	textDraftText       = "a text of the draft shows nothing, has more than 4096 bytes or holds a character that is none. The draft was not changed"
	textDraftCount      = "a draft has at most ten comments, the summary included. The draft was not changed"
	textDraftWide       = "the preview of this draft would be larger than one answer of this release may be. The draft was not changed. Write shorter texts"
	textSubmitted       = "this review was submitted. It takes no other draft and no other plan. Open a fresh review"
	textNotCurrent      = "this is not the plan of the current preview of the review. Call show_draft and submit the plan_id that it returns"
	textLive            = "the repository is in live mode, and this server has nothing that publishes. Nothing was sent"
	textConfiguration   = "the configuration could not be read, so nothing was submitted. The owner runs: hardline doctor"
	textTerms           = "the configuration is not the one that this review was opened under, so nothing was submitted. The owner starts the MCP server again, and a fresh review has to be opened there"
	textPinMoved        = "the pull request moved since it was captured, so nothing was submitted. Open a fresh review"
	textAuthorMoved     = "the forge names another author of the pull request than when it was captured, so nothing was submitted. Open a fresh review"
	textVerdictMoved    = "the verdict of the owner on the pull request is another one than when it was captured, so nothing was submitted. Open a fresh review"
	textDiscussionMoved = "the discussion of the pull request is not the one that was captured, or could not be read whole, so nothing was submitted. An approval needs the discussion that was read. Open a fresh review"
	textPolicy          = "the policy refuses this plan by now, so nothing was submitted. Call show_draft, which says why"

	textUnresolved  = "an earlier submission for this pull request has a step that may have taken effect, and nobody has established whether it did. Nothing was submitted, and nothing is until then. The owner looks at the pull request at the forge and runs hardline reconcile for "
	textJournalBusy = "the journal of this pull request is in use by another Hardline process or call, so nothing was submitted. Try again in a moment"
	textJournalFull = "the journal of this pull request has no room for another submission, so nothing was submitted"
	textJournal     = "the journal of this pull request cannot be used, so nothing was sent. The owner runs: hardline log"
	textStands      = "the submission was made, and this answer could not be. Submit the same plan again for its result, or ask the owner to run: hardline log"
)

// The sentences that say what can be done after a submission.
const (
	recoveryUncertain  = "A step may have taken effect, and nothing is sent again. The owner looks at the pull request at the forge and records what they found with hardline reconcile. Until then nothing else is submitted for this pull request."
	recoveryPartial    = "A part of the plan took effect and is never sent again. For the rest open a fresh review and draft only that. An approval needs a summary of its own there."
	recoveryNothing    = "Nothing took effect. Open a fresh review to submit again."
	recoveryChanged    = "The pull request is not what was reviewed, or not what this submission made of it: verification.differs says in what. Nothing was taken back. Tell the owner, who looks at the pull request at the forge."
	recoveryUnverified = "The pull request could not be checked whole afterwards: verification.missing says what was not seen."
	recoveryJournal    = "The journal failed, so it may know more or less of this than is said here, and nothing is sent again. The owner first runs hardline log. Only a step that is unknown there is looked up at the forge and recorded with hardline reconcile."
)

// said is a failure that a tool reports in words of this package.
type said string

func (s said) Error() string { return string(s) }

// textOf returns what a tool says of a failure. A failure whose text is not
// known to be written in this program is reported as one that Hardline could
// not deal with, and its own text goes nowhere.
func textOf(err error) string {
	var own said
	var refusal *forge.Refusal
	if text := draftText(err); text != "" {
		return text
	}
	switch {
	case errors.As(err, &own):
		return string(own)
	case errors.As(err, &refusal):
		// The text of the reason alone, and of the cause only what is known
		// to be fixed.
		return (&forge.Refusal{Reason: refusal.Reason}).Error() + because(refusal.Cause)
	case errors.Is(err, review.ErrFull):
		return textFull
	case errors.Is(err, review.ErrContent):
		return textContent
	case errors.Is(err, review.ErrManyFiles):
		return textManyFiles
	case errors.Is(err, review.ErrLongTalk):
		return textLongTalk
	case errors.Is(err, review.ErrWide):
		return textWide
	default:
		return textInternal
	}
}

// because returns what may be said of the cause of a failure, with the
// colon that leads to it, and nothing where the cause is not known to have a
// fixed text.
func because(cause error) string {
	var fixed forge.Fixed
	switch {
	case cause == nil:
		return ""
	case errors.As(cause, &fixed):
		return ": " + fixed.Error()
	case errors.Is(cause, context.Canceled):
		return ": the call was cancelled"
	case errors.Is(cause, context.DeadlineExceeded):
		return ": the time of the call ran out"
	default:
		return ""
	}
}

// failure is the result of a call that failed: the text and nothing else.
func failure(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// answer is what a tool made of a call.
type answer struct {
	// value is what the result carries.
	value any
	// settle is called once when it is known whether the result was handed
	// to the protocol, and is told so.
	settle func(handed bool)
	// stands: what the result says has happened at the forge and is in the
	// journal, whoever hears of it. The result is given also to a caller
	// that gave up meanwhile.
	stands bool
}

// result makes the result of a tool of a value: the value in JSON as the
// structured content, and the same JSON once more as the text, with no word
// around it. size is the length of the whole result as it is written.
func result(value any) (res *mcp.CallToolResult, size int, err error) {
	structured, err := json.Marshal(value)
	if err != nil {
		return nil, 0, err
	}
	res = &mcp.CallToolResult{StructuredContent: stdjson.RawMessage(structured), Content: []mcp.Content{&mcp.TextContent{Text: string(structured)}}}
	// As the SDK writes a result into its answer: with the encoder of the
	// result itself, which escapes more than the JSON above does.
	var written bytes.Buffer
	encoder := stdjson.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(res); err != nil {
		return nil, 0, err
	}
	return res, len(bytes.TrimRight(written.Bytes(), "\n")), nil
}

// arguments reads the arguments of a call: one JSON object whose members are
// all texts, each of them one that the tool takes, and the required ones all
// there. Anything else is no call of the tool: a member that it does not
// take, a member twice, a null in the place of a text.
func arguments(raw []byte, required, optional []string) (map[string]string, bool) {
	members := map[string]jsontext.Value{}
	if len(raw) > 0 && json.Unmarshal(raw, &members) != nil {
		return nil, false
	}
	out := map[string]string{}
	for name, value := range members {
		var text string
		if !slices.Contains(required, name) && !slices.Contains(optional, name) || value.Kind() != '"' || json.Unmarshal(value, &text) != nil {
			return nil, false
		}
		out[name] = text
	}
	for _, name := range required {
		if _, given := out[name]; !given {
			return nil, false
		}
	}
	return out, true
}

// serve answers one call of a tool whose arguments are all texts.
func serve(ctx context.Context, raw []byte, required, optional []string, run func(context.Context, map[string]string) (answer, error)) *mcp.CallToolResult {
	args, ok := arguments(raw, required, optional)
	if !ok {
		return failure(textArguments)
	}
	return respond(ctx, func() (answer, error) { return run(ctx, args) })
}

// respond does the work of one call and makes the result of it.
//
// The result is made whole and measured before anything is recorded: the
// delivery of a page, a review as open, a draft, a preview or a simulation.
// That is settled last, when the result is within its limit and the caller
// has not given up, and it is settled as not handed over for every call that
// ends otherwise. What stands was recorded before, and the caller is never
// told that it was not.
func respond(ctx context.Context, run func() (answer, error)) *mcp.CallToolResult {
	made, err := run()
	if err != nil {
		return failure(textOf(err))
	}
	handed := false
	defer func() {
		if made.settle != nil {
			made.settle(handed)
		}
	}()
	res, size, err := result(made.value)
	switch {
	case made.stands && (err != nil || size > ownLimit):
		return failure(textStands)
	case made.stands:
		// Also for a caller that has gone.
	case err != nil:
		return failure(textInternal)
	case size > ownLimit:
		return failure(textResultWide)
	case ctx.Err() != nil:
		return failure(textCancelled)
	}
	handed = true
	return res
}
