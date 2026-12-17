package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/AbrahamCete/embalses-cli/internal/embalses"
)

const defaultCLITimeout = 20 * time.Second

// App wires dependencies for the embalses CLI.
type App struct {
	Version   string
	Client    *embalses.Client
	ConfigErr error
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	RunMCP    func(ctx context.Context, client *embalses.Client, in io.Reader, out io.Writer) error
}

// Run parses arguments, executes the selected command, and returns a stable exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	if a.Client == nil {
		a.Client = embalses.NewClient()
	}
	if len(args) == 0 {
		if err := a.printUsage(a.Stdout); err != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "help", "-h", "--help":
		if len(rest) > 1 {
			return writeError(a.Stderr, effectiveHumanFlag(rest), &embalses.ValidationError{Message: "help accepts at most one command name"})
		}
		if len(rest) == 1 && !isKnownCommand(rest[0]) {
			return writeError(a.Stderr, false, &embalses.ValidationError{Message: fmt.Sprintf("unknown help topic %q", rest[0])})
		}
		if err := a.printUsage(a.Stdout); err != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	case "version", "-v", "--version":
		return a.runVersion(rest)
	case "summary":
		return a.runSummary(ctx, rest)
	case "basins":
		return a.runBasins(ctx, rest)
	case "list":
		return a.runList(ctx, rest)
	case "show":
		return a.runShow(ctx, rest)
	case "history":
		return a.runHistory(ctx, rest)
	case "compare":
		return a.runCompare(ctx, rest)
	case "mcp":
		return a.runMCP(ctx, rest)
	default:
		return writeError(a.Stderr, effectiveHumanFlag(rest), &embalses.ValidationError{
			Message: fmt.Sprintf("unknown command %q (run 'embalses help' for usage)", cmd),
		})
	}
}

func (a *App) runVersion(args []string) int {
	fs := newFlagSet("version")
	human := fs.Bool("human", false, "human-readable output")
	pos, helpReq, err := parseFlexibleFlags(fs, args)
	if helpReq {
		if werr := a.printUsage(a.Stdout); werr != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if err != nil {
		return writeError(a.Stderr, effectiveHumanFlag(args), &embalses.ValidationError{Message: err.Error()})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "version takes no positional arguments"})
	}
	ver := a.Version
	if ver == "" {
		ver = "dev"
	}
	if *human {
		if _, err := fmt.Fprintf(a.Stdout, "embalses %s\n", sanitizeText(ver)); err != nil {
			return writeError(a.Stderr, true, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, map[string]string{"name": "embalses", "version": ver}); err != nil {
		return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
	}
	return ExitOK
}

func (a *App) runSummary(ctx context.Context, args []string) int {
	fs := newFlagSet("summary")
	basin := fs.String("basin", "", "optional river basin name or numeric ID")
	human := fs.Bool("human", false, "human-readable output")
	timeout := fs.Duration("timeout", defaultCLITimeout, "request timeout")

	pos, helpReq, err := parseFlexibleFlags(fs, args)
	if helpReq {
		if werr := a.printUsage(a.Stdout); werr != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if err != nil {
		return writeError(a.Stderr, effectiveHumanFlag(args), &embalses.ValidationError{Message: err.Error()})
	}
	if a.ConfigErr != nil {
		return writeError(a.Stderr, *human, a.ConfigErr)
	}
	if *timeout <= 0 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--timeout must be positive"})
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "summary takes no positional arguments (use --basin)"})
	}

	reqCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	sum, err := a.Client.Summary(reqCtx, *basin)
	if err != nil {
		return writeError(a.Stderr, *human, err)
	}
	if *human {
		if err := renderSummaryHuman(a.Stdout, sum); err != nil {
			return writeError(a.Stderr, true, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, sum); err != nil {
		return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
	}
	return ExitOK
}

func (a *App) runBasins(ctx context.Context, args []string) int {
	fs := newFlagSet("basins")
	search := fs.String("search", "", "filter basins by accent-insensitive name")
	human := fs.Bool("human", false, "human-readable output")
	timeout := fs.Duration("timeout", defaultCLITimeout, "request timeout")

	pos, helpReq, err := parseFlexibleFlags(fs, args)
	if helpReq {
		if werr := a.printUsage(a.Stdout); werr != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if err != nil {
		return writeError(a.Stderr, effectiveHumanFlag(args), &embalses.ValidationError{Message: err.Error()})
	}
	if a.ConfigErr != nil {
		return writeError(a.Stderr, *human, a.ConfigErr)
	}
	if *timeout <= 0 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--timeout must be positive"})
	}
	if len(pos) > 1 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "basins accepts at most one positional search query"})
	}
	if len(pos) == 1 {
		if strings.TrimSpace(*search) != "" {
			return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "pass either --search or a positional query, not both"})
		}
		*search = pos[0]
	}

	reqCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	basins, err := a.Client.Basins(reqCtx, *search)
	if err != nil {
		return writeError(a.Stderr, *human, err)
	}
	if *human {
		if err := renderBasinsHuman(a.Stdout, basins); err != nil {
			return writeError(a.Stderr, true, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, map[string]any{"count": len(basins), "basins": basins}); err != nil {
		return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
	}
	return ExitOK
}

func (a *App) runList(ctx context.Context, args []string) int {
	fs := newFlagSet("list")
	basin := fs.String("basin", "", "filter by river basin name or ID")
	use := fs.String("use", "", "filter by use: consuntivo, hidroelectrico")
	search := fs.String("search", "", "accent-insensitive reservoir or basin filter")
	sortMode := fs.String("sort", "percent-asc", "sort: percent-asc, percent-desc, water-desc, capacity-desc, delta-asc, delta-desc, name")
	limit := fs.Int("limit", 25, "maximum number of results (0 for all)")
	human := fs.Bool("human", false, "human-readable output")
	timeout := fs.Duration("timeout", defaultCLITimeout, "request timeout")

	pos, helpReq, err := parseFlexibleFlags(fs, args)
	if helpReq {
		if werr := a.printUsage(a.Stdout); werr != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if err != nil {
		return writeError(a.Stderr, effectiveHumanFlag(args), &embalses.ValidationError{Message: err.Error()})
	}
	if a.ConfigErr != nil {
		return writeError(a.Stderr, *human, a.ConfigErr)
	}
	if *timeout <= 0 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--timeout must be positive"})
	}
	if len(pos) > 1 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "list accepts at most one positional search query"})
	}
	if len(pos) == 1 {
		if strings.TrimSpace(*search) != "" {
			return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "pass either --search or a positional query, not both"})
		}
		*search = pos[0]
	}

	reqCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	rows, err := a.Client.ListReservoirs(reqCtx, embalses.ListOptions{
		Basin:  *basin,
		Use:    *use,
		Search: *search,
		Sort:   *sortMode,
		Limit:  *limit,
	})
	if err != nil {
		return writeError(a.Stderr, *human, err)
	}
	if *human {
		if err := renderListHuman(a.Stdout, rows); err != nil {
			return writeError(a.Stderr, true, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, map[string]any{"count": len(rows), "reservoirs": rows}); err != nil {
		return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
	}
	return ExitOK
}

func (a *App) runShow(ctx context.Context, args []string) int {
	fs := newFlagSet("show")
	human := fs.Bool("human", false, "human-readable output")
	timeout := fs.Duration("timeout", defaultCLITimeout, "request timeout")

	pos, helpReq, err := parseFlexibleFlags(fs, args)
	if helpReq {
		if werr := a.printUsage(a.Stdout); werr != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if err != nil {
		return writeError(a.Stderr, effectiveHumanFlag(args), &embalses.ValidationError{Message: err.Error()})
	}
	if a.ConfigErr != nil {
		return writeError(a.Stderr, *human, a.ConfigErr)
	}
	if *timeout <= 0 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--timeout must be positive"})
	}
	if len(pos) != 1 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "show requires exactly one <reservoir> argument (name or numeric ID)"})
	}

	reqCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	res, err := a.Client.ResolveReservoir(reqCtx, pos[0])
	if err != nil {
		return writeError(a.Stderr, *human, err)
	}
	if *human {
		if err := renderReservoirHuman(a.Stdout, res); err != nil {
			return writeError(a.Stderr, true, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, res); err != nil {
		return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
	}
	return ExitOK
}

func (a *App) runHistory(ctx context.Context, args []string) int {
	fs := newFlagSet("history")
	weeks := fs.Int("weeks", 52, "maximum number of latest weekly bulletins (0 for all in range)")
	from := fs.String("from", "", "inclusive start date YYYY-MM-DD")
	to := fs.String("to", "", "inclusive end date YYYY-MM-DD")
	human := fs.Bool("human", false, "human-readable output")
	timeout := fs.Duration("timeout", defaultCLITimeout, "request timeout")

	pos, helpReq, err := parseFlexibleFlags(fs, args)
	if helpReq {
		if werr := a.printUsage(a.Stdout); werr != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if err != nil {
		return writeError(a.Stderr, effectiveHumanFlag(args), &embalses.ValidationError{Message: err.Error()})
	}
	if a.ConfigErr != nil {
		return writeError(a.Stderr, *human, a.ConfigErr)
	}
	if *timeout <= 0 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--timeout must be positive"})
	}
	if len(pos) != 1 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "history requires exactly one <reservoir> argument (name or numeric ID)"})
	}
	if *weeks < 0 || *weeks > 2500 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--weeks must be between 0 and 2500"})
	}
	// M06: Reject explicitly empty --from= / --to= and validate calendar dates BEFORE any HTTP I/O.
	var fromSet, toSet bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "from" {
			fromSet = true
		}
		if f.Name == "to" {
			toSet = true
		}
	})
	fromVal := strings.TrimSpace(*from)
	toVal := strings.TrimSpace(*to)
	if fromSet && fromVal == "" {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--from must not be empty (expected YYYY-MM-DD)"})
	}
	if toSet && toVal == "" {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--to must not be empty (expected YYYY-MM-DD)"})
	}
	if _, _, err := embalses.ValidateDateRange(fromVal, toVal); err != nil {
		return writeError(a.Stderr, *human, err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	// M05: Support historical-only numeric reservoir IDs missing from the current bulletin.
	ref, err := a.Client.ResolveHistoryTarget(reqCtx, pos[0])
	if err != nil {
		return writeError(a.Stderr, *human, err)
	}
	hist, err := a.Client.History(reqCtx, ref, embalses.HistoryOptions{
		Weeks: *weeks,
		From:  fromVal,
		To:    toVal,
	})
	if err != nil {
		return writeError(a.Stderr, *human, err)
	}
	if *human {
		if err := renderHistoryHuman(a.Stdout, hist); err != nil {
			return writeError(a.Stderr, true, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, hist); err != nil {
		return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
	}
	return ExitOK
}

func (a *App) runCompare(ctx context.Context, args []string) int {
	fs := newFlagSet("compare")
	years := fs.Int("years", 10, "number of prior years to compare against (1-35)")
	human := fs.Bool("human", false, "human-readable output")
	timeout := fs.Duration("timeout", defaultCLITimeout, "request timeout")

	pos, helpReq, err := parseFlexibleFlags(fs, args)
	if helpReq {
		if werr := a.printUsage(a.Stdout); werr != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if err != nil {
		return writeError(a.Stderr, effectiveHumanFlag(args), &embalses.ValidationError{Message: err.Error()})
	}
	if a.ConfigErr != nil {
		return writeError(a.Stderr, *human, a.ConfigErr)
	}
	if *timeout <= 0 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--timeout must be positive"})
	}
	if len(pos) != 1 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "compare requires exactly one <reservoir> argument (name or numeric ID)"})
	}
	if *years <= 0 || *years > 35 {
		return writeError(a.Stderr, *human, &embalses.ValidationError{Message: "--years must be between 1 and 35"})
	}

	reqCtx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	res, err := a.Client.ResolveReservoir(reqCtx, pos[0])
	if err != nil {
		return writeError(a.Stderr, *human, err)
	}
	cmp, err := a.Client.CompareYears(reqCtx, res, *years)
	if err != nil {
		return writeError(a.Stderr, *human, err)
	}
	if *human {
		if err := renderCompareHuman(a.Stdout, cmp); err != nil {
			return writeError(a.Stderr, true, fmt.Errorf("failed writing output: %w", err))
		}
		return ExitOK
	}
	if err := writeJSON(a.Stdout, cmp); err != nil {
		return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", err))
	}
	return ExitOK
}

func (a *App) runMCP(ctx context.Context, args []string) int {
	fs := newFlagSet("mcp")
	pos, helpReq, err := parseFlexibleFlags(fs, args)
	if helpReq {
		if werr := a.printUsage(a.Stdout); werr != nil {
			return writeError(a.Stderr, false, fmt.Errorf("failed writing output: %w", werr))
		}
		return ExitOK
	}
	if err != nil {
		return writeError(a.Stderr, false, &embalses.ValidationError{Message: err.Error()})
	}
	if a.ConfigErr != nil {
		return writeError(a.Stderr, false, a.ConfigErr)
	}
	if len(pos) > 0 {
		return writeError(a.Stderr, false, &embalses.ValidationError{Message: "mcp takes no positional arguments"})
	}
	if a.RunMCP == nil {
		return writeError(a.Stderr, false, &embalses.UpstreamError{Message: "MCP server not wired in this build"})
	}
	if err := a.RunMCP(ctx, a.Client, a.Stdin, a.Stdout); err != nil {
		return writeError(a.Stderr, false, err)
	}
	return ExitOK
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseFlexibleFlags(fs *flag.FlagSet, args []string) ([]string, bool, error) {
	var pos []string
	i := 0
	for i < len(args) {
		tok := args[i]
		if tok == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if tok == "-h" || tok == "--help" {
			return nil, true, nil
		}
		if strings.HasPrefix(tok, "-") && tok != "-" {
			name, hasEq := splitFlagName(tok)
			f := fs.Lookup(name)
			if f == nil {
				return nil, false, fmt.Errorf("unknown flag: %s", tok)
			}
			isBool := isBoolFlag(f)
			if hasEq || isBool {
				if err := fs.Parse([]string{tok}); err != nil {
					return nil, false, err
				}
				i++
				continue
			}
			if i+1 >= len(args) {
				return nil, false, fmt.Errorf("flag needs an argument: %s", tok)
			}
			next := args[i+1]
			if next == "--" || isFlagLikeNext(fs, next) {
				return nil, false, fmt.Errorf("flag needs an argument: %s (use %s=<value> for flag-shaped text)", tok, tok)
			}
			if err := fs.Parse([]string{tok, next}); err != nil {
				return nil, false, err
			}
			i += 2
			continue
		}
		pos = append(pos, tok)
		i++
	}
	return pos, false, nil
}

func isFlagLikeNext(fs *flag.FlagSet, tok string) bool {
	if tok == "-h" || tok == "--help" || strings.HasPrefix(tok, "--") {
		return true
	}
	if strings.HasPrefix(tok, "-") && len(tok) > 1 {
		if tok[1] >= '0' && tok[1] <= '9' {
			return false
		}
		name, _ := splitFlagName(tok)
		if fs.Lookup(name) != nil {
			return true
		}
	}
	return false
}

func splitFlagName(tok string) (string, bool) {
	s := strings.TrimLeft(tok, "-")
	if idx := strings.IndexByte(s, '='); idx >= 0 {
		return s[:idx], true
	}
	return s, false
}

func isBoolFlag(f *flag.Flag) bool {
	type boolFlagger interface {
		IsBoolFlag() bool
	}
	bf, ok := f.Value.(boolFlagger)
	return ok && bf.IsBoolFlag()
}

func isKnownCommand(name string) bool {
	switch name {
	case "summary", "basins", "list", "show", "history", "compare", "mcp", "version", "help":
		return true
	default:
		return false
	}
}

// effectiveHumanFlag shares Go's strconv.ParseBool semantics (case-insensitive TRUE/FALSE)
// across error and success paths while stopping at "--" (L09).
func effectiveHumanFlag(args []string) bool {
	human := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--human" || a == "-human" {
			human = true
			continue
		}
		if strings.HasPrefix(a, "--human=") || strings.HasPrefix(a, "-human=") {
			val := a[strings.IndexByte(a, '=')+1:]
			if b, err := strconv.ParseBool(val); err == nil {
				human = b
			}
		}
	}
	return human
}

func (a *App) printUsage(w io.Writer) error {
	_, err := fmt.Fprint(w, `embalses — MITECO Boletín Hidrológico Nacional (peninsular Spain reservoirs, river basins, and historical reserves 1988-present)

Usage:
  embalses summary [--basin <name|id>] [--human] [--timeout <d>]
  embalses basins [--search <text>] [--human] [--timeout <d>]
  embalses list [--basin <name|id>] [--use consuntivo|hidroelectrico] [--search <text>] [--sort <mode>] [--limit <n=25|0>] [--human] [--timeout <d>]
  embalses show <reservoir> [--human] [--timeout <d>]
  embalses history <reservoir> [--weeks <n=52|0>] [--from YYYY-MM-DD] [--to YYYY-MM-DD] [--human] [--timeout <d>]
  embalses compare <reservoir> [--years <n=10, 1..35>] [--human] [--timeout <d>]
  embalses mcp
  embalses version [--human]
  embalses help [command]

Notes:
  - Output is JSON by default (stdout); pass --human for terminal tables/summaries.
  - <reservoir> accepts an accent-insensitive name or numeric MITECO EMBALSE_ID (history also accepts retired historical IDs).
  - Water volumes are in hm³; stored hydroelectric energy (when reported) is in GWh; dates are UTC.
  - Defaults: list --limit 25 (0=all), history --weeks 52 (0=all in range), compare --years 10.
  - Exit codes: 0 OK, 1 upstream/network/output error, 2 usage/validation, 3 not found or ambiguous match.
`)
	return err
}
