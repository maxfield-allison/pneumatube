package server

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type suppliedArgumentsKey struct{}

// deferSavedArguments keeps a saved script's "arguments" that is not an object away from the
// SDK's check of the execute input, whose error quotes the value and does not say what the
// script accepts. The value is taken out of the request and handed to the execute handler, which
// validates it like any other: null counts as omitted, and anything else is refused.
//
// A request without a script name is left for the SDK to judge, unless its result is to be
// stored: such a run is private, so its "arguments" and whatever stands in "script" are taken out
// too, and the execute handler refuses it with its fixed sentence.
func deferSavedArguments(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil || call.Params.Name != ToolExecute {
			return next(ctx, method, req)
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(call.Params.Arguments, &fields) != nil {
			return next(ctx, method, req)
		}
		supplied, present := fields["arguments"]
		if !present || bytes.HasPrefix(bytes.TrimSpace(supplied), []byte("{")) {
			return next(ctx, method, req)
		}
		var script *string
		if json.Unmarshal(fields["script"], &script) != nil || script == nil {
			var private bool
			if json.Unmarshal(fields["store_result"], &private) != nil || !private {
				return next(ctx, method, req)
			}
			delete(fields, "script")
		}
		delete(fields, "arguments")
		rest, err := json.Marshal(fields)
		if err != nil {
			return next(ctx, method, req) // the values were just decoded, so this does not happen
		}
		call.Params.Arguments = rest
		return next(context.WithValue(ctx, suppliedArgumentsKey{}, supplied), method, req)
	}
}
