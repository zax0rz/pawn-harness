// Command pawn-replay-combat is a standalone offline CLI that replays
// player-visible dp-play-mcp stdout structured snapshots or trajectory JSONL
// through internal/darkpawns/combat/replay and prints a safe operator summary,
// diagnostics, and last state.
//
// It makes no network calls, spawns no subprocesses, reads no secrets or
// credentials, and never outputs raw game transcripts, private communications,
// raw user commands, or world identifiers.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/replay"
)

const (
	exitOK      = 0
	exitError   = 1
	exitInvalid = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pawn-replay-combat", flag.ContinueOnError)
	fs.SetOutput(stderr)

	defCfg := combat.DefaultConfig()
	defAdapter := replay.DefaultAdapterConfig()

	inputPath := fs.String("input", "", "path to dp-play-mcp stdout capture or trajectory JSONL (default stdin, or '-')")
	format := fs.String("format", formatAuto, "input format: auto, jsonl, or mcp-stdout")
	output := fs.String("output", "text", "output format: text or json")
	policyMode := fs.String("policy", policyObserve, "replay policy mode: observe (audit only) or safe (offline guard what-if)")
	sessionFilter := fs.String("session", "", "optional session_id filter (empty replays all snapshots in order)")
	includeSteps := fs.Bool("steps", false, "include sanitized per-step timeline (no raw text, commands, or world IDs)")

	safeTargetsRaw := fs.String("safe-targets", "", "required comma-separated allow-listed base mob keywords (e.g. rat,wolf)")
	restNearRaw := fs.String("rest-near", "", "complete comma-separated list of idle mobs tolerated at rest (defaults to safe-targets)")
	goalLevel := fs.Int("goal-level", defCfg.GoalLevel, "halt with level_reached at this level (>= 2)")
	fleeBelowPct := fs.Int("flee-below-pct", defCfg.FleeBelowPct, "flee at or below this HP percent (1-99)")
	recoverToPct := fs.Int("recover-to-pct", defCfg.RecoverToPct, "recover to this HP percent before standing (flee-below-pct+1..100)")
	minMovement := fs.Int("min-movement", defCfg.MinMovement, "movement points required before approving kill (0 disables)")
	requireWeapon := fs.Bool("require-weapon", defCfg.RequireWeapon, "require wielded weapon before approving kill")
	maxFleeAttempts := fs.Int("max-flee-attempts", defCfg.MaxFleeAttempts, "maximum flee attempts per fight")
	maxFightingObs := fs.Int("max-fighting-obs", defCfg.MaxFightingObs, "maximum fighting observations per fight")
	maxPendingObs := fs.Int("max-pending-obs", defCfg.MaxPendingObs, "maximum pending observations after kill")
	maxUnverifiedEnds := fs.Int("max-unverified-ends", defCfg.MaxUnverifiedEnds, "maximum unverified combat ends")
	maxCommands := fs.Int("max-commands", defCfg.MaxCommands, "maximum approved commands")
	maxObservations := fs.Int("max-observations", defCfg.MaxObservations, "maximum accepted observations")

	requirePrompt := fs.Bool("require-prompt", defAdapter.RequirePrompt, "mark snapshots without prompt_received as stale (fail closed)")
	requireEquipment := fs.Bool("require-equipment", defAdapter.RequireEquipment, "mark snapshots with unknown/stale equipment as stale (fail closed)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitInvalid
	}

	positional := fs.Args()
	if len(positional) > 1 {
		_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: invalid: at most one positional input file path is allowed")
		return exitInvalid
	}
	if len(positional) == 1 {
		if *inputPath != "" {
			_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: invalid: cannot specify both -input and a positional file path")
			return exitInvalid
		}
		*inputPath = positional[0]
	}

	switch *format {
	case formatAuto, formatJSONL, formatMCPStdout:
	default:
		_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: invalid: -format must be auto, jsonl, or mcp-stdout")
		return exitInvalid
	}
	switch *output {
	case "text", "json":
	default:
		_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: invalid: -output must be text or json")
		return exitInvalid
	}
	switch *policyMode {
	case policyObserve, policySafe:
	default:
		_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: invalid: -policy must be observe or safe")
		return exitInvalid
	}

	safeTargets, err := parseSafeTargets(*safeTargetsRaw)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "pawn-replay-combat: invalid: %s\n", err.Error())
		return exitInvalid
	}

	var restNear []string
	if *restNearRaw != "" {
		restNear, err = parseSafeTargets(*restNearRaw)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: invalid: -rest-near requires lowercase base mob keywords")
			return exitInvalid
		}
	}
	cfg := combat.Config{
		SafeTargets:       safeTargets,
		RestNear:          restNear,
		GoalLevel:         *goalLevel,
		FleeBelowPct:      *fleeBelowPct,
		RecoverToPct:      *recoverToPct,
		MinMovement:       *minMovement,
		RequireWeapon:     *requireWeapon,
		MaxFleeAttempts:   *maxFleeAttempts,
		MaxFightingObs:    *maxFightingObs,
		MaxPendingObs:     *maxPendingObs,
		MaxUnverifiedEnds: *maxUnverifiedEnds,
		MaxCommands:       *maxCommands,
		MaxObservations:   *maxObservations,
	}
	if _, err := combat.New(cfg); err != nil {
		_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: invalid: combat config bounds or safe-targets are invalid")
		return exitInvalid
	}

	adapterCfg := replay.AdapterConfig{
		RequirePrompt:    *requirePrompt,
		RequireEquipment: *requireEquipment,
	}

	reader := stdin
	var file *os.File
	if *inputPath != "" && *inputPath != "-" {
		f, err := os.Open(*inputPath)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: error: could not open input file")
			return exitError
		}
		file = f
		reader = f
	}
	if file != nil {
		defer func() { _ = file.Close() }()
	}

	snaps, stats, err := decodeInput(reader, *format, *sessionFilter)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "pawn-replay-combat: error: %s\n", err.Error())
		return exitError
	}

	var policy replay.Policy
	if *policyMode == policySafe {
		policy = safeOfflinePolicy(cfg)
	}

	res, err := replay.RunSnapshots(cfg, adapterCfg, snaps, policy)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: error: replay failed")
		return exitError
	}

	// Derive the final AdaptedObservation deterministically using the same
	// AdapterConfig so the operator sees last observed state even when the
	// final snapshot was rejected by combat.Observe or had ConflictingDupSeq.
	var lastAdapted *replay.AdaptedObservation
	if len(snaps) > 0 {
		ad := replay.NewAdapter(adapterCfg)
		var last replay.AdaptedObservation
		for _, snap := range snaps {
			last = ad.Adapt(snap)
		}
		lastAdapted = &last
	}

	rep := buildOperatorReport(cfg, *policyMode, stats, snaps, res, lastAdapted, *includeSteps)

	var writeErr error
	if *output == "json" {
		writeErr = formatJSONReport(stdout, rep)
	} else {
		writeErr = formatTextReport(stdout, rep)
	}
	if writeErr != nil {
		_, _ = fmt.Fprintln(stderr, "pawn-replay-combat: error: failed to write report")
		return exitError
	}
	return exitOK
}

func parseSafeTargets(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("-safe-targets is required (comma-separated lowercase base mob keywords, e.g. rat,wolf)")
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		k := strings.TrimSpace(part)
		if k == "" {
			return nil, errors.New("-safe-targets contains an empty entry")
		}
		base, ok := baseKeyword(k)
		if !ok || base != k {
			return nil, errors.New("-safe-targets entries must be lowercase base mob keywords without numeric prefixes")
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("-safe-targets is required")
	}
	return out, nil
}
