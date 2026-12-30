package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/maxfield-allison/pneumatube/internal/savings"
)

const savingsUsage = `Usage: pneumatube savings [--bytes-per-token 4] [--price-per-million-tokens p] [--output-price-per-million-tokens p] <execute.jsonl>

Report per-run and per-profile value payload bytes kept out of context.
Token savings are estimated from a configurable bytes-per-token ratio. With
--price-per-million-tokens, the price of a million input tokens for the model
in use, each estimate also carries a cost in that price's currency.
Incomplete runs retain their observed measurements and are excluded from totals.
A log written by a server that does value accounting also gives each run and profile a "value"
object: bytes withheld from the model, the compounded estimate, model turns avoided and the
tokens the model spent writing scripts, with the net of saving minus script code.
--output-price-per-million-tokens, the price of a million output tokens, prices that script code.
Rows that are not JSON objects, such as a plain startup line, are skipped and counted.
Exit status: 0 when a report was produced, 1 when the input or output failed,
2 on a usage error.

`

// savingsCommand reports existing logs without connecting to an upstream.
func savingsCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("savings", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, savingsUsage); fs.PrintDefaults() }
	ratio := fs.Float64("bytes-per-token", 4, "estimated bytes per token; finite and positive")
	price := fs.Float64("price-per-million-tokens", math.NaN(), "price of a million input tokens; adds cost estimates")
	outputPrice := fs.Float64("output-price-per-million-tokens", math.NaN(), "price of a million output tokens; prices the script code")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	opts := savings.Options{BytesPerToken: *ratio}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "price-per-million-tokens":
			opts.PricePerMillionTokens = price
		case "output-price-per-million-tokens":
			opts.OutputPricePerMillionTokens = outputPrice
		}
	})
	badPrice := opts.PricePerMillionTokens != nil && (*price < 0 || math.IsNaN(*price) || math.IsInf(*price, 0)) ||
		opts.OutputPricePerMillionTokens != nil && (*outputPrice < 0 || math.IsNaN(*outputPrice) || math.IsInf(*outputPrice, 0))
	if fs.NArg() != 1 || *ratio <= 0 || math.IsNaN(*ratio) || math.IsInf(*ratio, 0) || badPrice {
		fmt.Fprint(stderr, savingsUsage)
		return exitUsage
	}
	info, err := os.Stat(fs.Arg(0))
	if err != nil || !info.Mode().IsRegular() || info.Size() > savings.MaxInputBytes {
		fmt.Fprintln(stderr, "pneumatube: savings input must be a regular file up to 16 MiB")
		return exitScriptFailed
	}
	file, err := os.Open(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "pneumatube: cannot open the savings input")
		return exitScriptFailed
	}
	defer func() { _ = file.Close() }() // input is read-only
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > savings.MaxInputBytes {
		fmt.Fprintln(stderr, "pneumatube: savings input must be a regular file up to 16 MiB")
		return exitScriptFailed
	}
	report, err := savings.Read(ctx, file, opts)
	if err != nil {
		fmt.Fprintf(stderr, "pneumatube: savings input: %v\n", err)
		return exitScriptFailed
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintln(stderr, "pneumatube: writing the savings report failed")
		return exitScriptFailed
	}
	return exitOK
}
