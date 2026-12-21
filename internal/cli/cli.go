package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
)

const maxStdinBytes = 1 << 20 // 1 MiB

// Run executes the thin CLI entrypoint over the shared harness.Service.
// It reads at most one JSON object from stdin, writes exactly one JSON line to stdout,
// writes diagnostics only to stderr, and returns the mapped exit code.
func Run(ctx context.Context, svc *harness.Service, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return RunWithMission(ctx, svc, nil, args, stdin, stdout, stderr)
}

// MissionOpener opens the opt-in mission host for one invocation. It is nil when the
// owner has not enabled missions, in which case mission.* operations are unknown.
type MissionOpener func() (*missionhost.Host, error)

// RunWithMission is Run plus the opt-in mission.* operations.
func RunWithMission(ctx context.Context, svc *harness.Service, openMission MissionOpener, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	op, err := parseArgs(args)
	if err != nil {
		return writeError(err, stdout, stderr)
	}

	raw, err := readSingleObject(stdin)
	if err != nil {
		return writeError(err, stdout, stderr)
	}

	var result any
	if openMission != nil && strings.HasPrefix(op, "mission.") {
		result, err = runMission(ctx, openMission, op, raw)
		if err != nil {
			return writeError(err, stdout, stderr)
		}
		return writeResult(result, stdout, stderr)
	}
	switch op {
	case "capabilities":
		var req harness.CapabilitiesRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.Capabilities(ctx, req)
		}
	case "assign":
		var req harness.AssignRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.Assign(ctx, req)
		}
	case "observe":
		var req harness.ObserveRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.Observe(ctx, req)
		}
	case "intervene":
		var req harness.InterveneRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.Intervene(ctx, req)
		}
	case "review":
		var req harness.ReviewRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.Review(ctx, req)
		}
	case "events":
		var req harness.EventsRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.Events(ctx, req)
		}
	case "session.start":
		var req harness.SessionStartRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.SessionStart(ctx, req)
		}
	case "session.list":
		var req harness.SessionListRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.SessionList(ctx, req)
		}
	case "session.attach":
		var req harness.SessionAttachRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.SessionAttach(ctx, req)
		}
	case "session.events":
		var req harness.SessionEventsRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.SessionEvents(ctx, req)
		}
	case "session.pause":
		var req harness.SessionControlRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.SessionPause(ctx, req)
		}
	case "session.resume":
		var req harness.SessionControlRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.SessionResume(ctx, req)
		}
	case "session.stop":
		var req harness.SessionControlRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.SessionStop(ctx, req)
		}
	case "session.shop":
		var req harness.SessionShopRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.SessionShop(ctx, req)
		}
	case "objective.start":
		var req harness.ObjectiveStartRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.ObjectiveStart(ctx, req)
		}
	case "objective.attach":
		var req harness.ObjectiveAttachRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.ObjectiveAttach(ctx, req)
		}
	case "objective.pause":
		var req harness.ObjectiveControlRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.ObjectivePause(ctx, req)
		}
	case "objective.resume":
		var req harness.ObjectiveControlRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.ObjectiveResume(ctx, req)
		}
	case "objective.stop":
		var req harness.ObjectiveControlRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.ObjectiveStop(ctx, req)
		}
	case "objective.finish":
		var req harness.ObjectiveControlRequest
		if err = decodeStrict(raw, &req); err == nil {
			result, err = svc.ObjectiveFinish(ctx, req)
		}
	default:
		err = harness.InvalidError("unknown operation")
	}

	if err != nil {
		return writeError(err, stdout, stderr)
	}
	return writeResult(result, stdout, stderr)
}

func writeResult(result any, stdout, stderr io.Writer) int {
	b, mErr := json.Marshal(result)
	if mErr != nil {
		return writeError(harness.UnavailableError("failed to encode response"), stdout, stderr)
	}
	_, _ = fmt.Fprintln(stdout, string(b))
	return 0
}

func parseArgs(args []string) (string, error) {
	var op string
	var jsonFlag bool

	for _, arg := range args {
		switch {
		case arg == "--json":
			jsonFlag = true
		case strings.HasPrefix(arg, "-"):
			return "", harness.InvalidError("unsupported flag")
		default:
			if op != "" {
				return "", harness.InvalidError("unexpected positional argument")
			}
			op = arg
		}
	}

	if op == "" {
		return "", harness.InvalidError("operation is required")
	}
	if !jsonFlag {
		return "", harness.InvalidError("--json flag is required")
	}
	return op, nil
}

func readSingleObject(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxStdinBytes+1))
	if err != nil {
		return nil, harness.InvalidError("failed to read stdin")
	}
	if len(data) > maxStdinBytes {
		return nil, harness.InvalidError("input exceeds maximum size")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return []byte("{}"), nil
	}
	if trimmed[0] != '{' {
		return nil, harness.InvalidError("input must be a single JSON object")
	}
	return trimmed, nil
}

func decodeStrict(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return harness.InvalidError("invalid JSON input")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return harness.InvalidError("input must contain a single JSON object")
	}
	return nil
}

func writeError(err error, stdout, stderr io.Writer) int {
	sanitized := harness.SanitizeError(err)
	_, _ = fmt.Fprintln(stdout, string(harness.MarshalErrorJSON(sanitized)))
	if stderr != nil {
		_, _ = fmt.Fprintf(stderr, "pawn: %s: %s\n", sanitized.Code, sanitized.Message)
	}
	return harness.ExitCode(sanitized)
}
