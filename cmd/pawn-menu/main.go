// Command pawn-menu reads Dark Pawns dp-play-mcp JSONL snapshot rows from
// stdin and writes one snake_case JSON menu per row to stdout.
//
// It operates completely offline and opens no network sockets.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/menu"
	"github.com/zax0rz/pawn-harness/internal/options"
)

type optionJSON struct {
	Command     string `json:"command"`
	Description string `json:"description"`
	Source      string `json:"source"`
	Verb        string `json:"verb"`
	Target      string `json:"target,omitempty"`
	TargetKind  string `json:"target_kind"`
	Attack      bool   `json:"attack,omitempty"`
}

type reasonJSON struct {
	Code   string `json:"code"`
	Verb   string `json:"verb,omitempty"`
	Field  string `json:"field,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type withheldJSON struct {
	Option optionJSON `json:"option"`
	Rule   string     `json:"rule"`
	Reason string     `json:"reason,omitempty"`
}

type menuJSON struct {
	Options        []optionJSON   `json:"options"`
	Withheld       []withheldJSON `json:"withheld,omitempty"`
	Reasons        []reasonJSON   `json:"reasons,omitempty"`
	Status         string         `json:"status"`
	Notice         string         `json:"notice,omitempty"`
	Truncated      bool           `json:"truncated,omitempty"`
	TruncatedCount int            `json:"truncated_count,omitempty"`
	TruncatedExits int            `json:"truncated_exits,omitempty"`
}

func toOptionJSON(o options.Option) optionJSON {
	return optionJSON{
		Command:     o.Command,
		Description: o.Description,
		Source:      o.Source,
		Verb:        o.Verb,
		Target:      o.Target,
		TargetKind:  string(o.TargetKind),
		Attack:      o.Attack,
	}
}

func toMenuJSON(m options.Menu) menuJSON {
	opts := make([]optionJSON, len(m.Options))
	for i, o := range m.Options {
		opts[i] = toOptionJSON(o)
	}
	var withheld []withheldJSON
	if len(m.Withheld) > 0 {
		withheld = make([]withheldJSON, len(m.Withheld))
		for i, w := range m.Withheld {
			withheld[i] = withheldJSON{
				Option: toOptionJSON(w.Option),
				Rule:   w.Rule,
				Reason: w.Reason,
			}
		}
	}
	var reasons []reasonJSON
	if len(m.Reasons) > 0 {
		reasons = make([]reasonJSON, len(m.Reasons))
		for i, r := range m.Reasons {
			reasons[i] = reasonJSON{
				Code:   string(r.Code),
				Verb:   r.Verb,
				Field:  r.Field,
				Detail: r.Detail,
			}
		}
	}
	return menuJSON{
		Options:        opts,
		Withheld:       withheld,
		Reasons:        reasons,
		Status:         string(m.Status),
		Notice:         m.Notice,
		Truncated:      m.Truncated,
		TruncatedCount: m.TruncatedCount,
		TruncatedExits: m.TruncatedExits,
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pawn-menu", flag.ContinueOnError)
	fs.SetOutput(stderr)
	maxOptions := fs.Int("max-options", 0, "maximum options per menu (0 uses the adapter default, 200)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintln(stderr, "pawn-menu: unexpected positional arguments; reads JSONL from stdin")
		return 2
	}
	if *maxOptions < 0 {
		_, _ = fmt.Fprintln(stderr, "pawn-menu: -max-options must be non-negative")
		return 2
	}

	cfg := options.Config{MaxOptions: *maxOptions}
	reader := bufio.NewReader(stdin)
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)

	lineNum := 0
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			lineNum++
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var (
					m   options.Menu
					err error
				)
				if cfg.MaxOptions == 0 {
					m, err = menu.FromRow(trimmed)
				} else {
					m, err = menu.FromRowWithConfig(trimmed, cfg)
				}
				if err != nil {
					_, _ = fmt.Fprintf(stderr, "pawn-menu: line %d: %v\n", lineNum, err)
					return 1
				}
				if err := enc.Encode(toMenuJSON(m)); err != nil {
					_, _ = fmt.Fprintf(stderr, "pawn-menu: line %d: encode failed\n", lineNum)
					return 1
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return 0
			}
			_, _ = fmt.Fprintf(stderr, "pawn-menu: read failed\n")
			return 1
		}
	}
}
