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
	textWide              = "the review is larger than one answer of this release may be"
	textResultWide        = "the answer is larger than one answer of this release may be. Nothing was recorded as delivered"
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

// serve answers one call of a tool.
//
// The result is made whole and measured before anything is recorded: the
// delivery of a page, or a review as open. That is settled last, when the
// result is within its limit and the caller has not given up, and it is
// settled as not handed over for every call that ends otherwise.
func serve(ctx context.Context, raw []byte, required, optional []string, run func(context.Context, map[string]string) (answer, error)) *mcp.CallToolResult {
	args, ok := arguments(raw, required, optional)
	if !ok {
		return failure(textArguments)
	}
	made, err := run(ctx, args)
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
