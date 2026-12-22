package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/replay"
)

const (
	formatAuto      = "auto"
	formatJSONL     = "jsonl"
	formatMCPStdout = "mcp-stdout"

	maxInputBytes = 32 << 20 // 32 MiB bounded offline capture read
	maxRecords    = 100_000
)

// decodeStats tracks how many records were read, decoded as snapshots, or
// skipped as non-snapshot MCP protocol frames / errors.
type decodeStats struct {
	DetectedFormat     string
	RecordsRead        int
	SnapshotsDecoded   int
	SkippedNonSnapshot int
	SkippedToolErrors  int
	SkippedOtherSess   int
}

// decodeInput reads a bounded offline stream containing dp-play-mcp stdout
// JSON-RPC frames, unwrapped MCP CallToolResult objects, direct ObserveResult /
// CommandResult snapshots, or mudclient TrajectoryRecord JSONL rows.
//
// Every decoded snapshot goes through replay.DecodeWireSnapshot. Any malformed
// record or snapshot fails closed with a sanitized error that never echoes raw
// input tokens, transcripts, or secrets.
func decodeInput(r io.Reader, format, sessionFilter string) ([]replay.WireSnapshot, decodeStats, error) {
	switch format {
	case formatAuto, formatJSONL, formatMCPStdout:
	default:
		return nil, decodeStats{}, fmt.Errorf("unsupported format %q", format)
	}

	data, err := io.ReadAll(io.LimitReader(r, maxInputBytes+1))
	if err != nil {
		return nil, decodeStats{}, errors.New("failed to read input")
	}
	if len(data) > maxInputBytes {
		return nil, decodeStats{}, fmt.Errorf("input exceeds maximum size of %d bytes", maxInputBytes)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, decodeStats{}, errors.New("input is empty")
	}

	rawRecords, err := splitJSONRecords(trimmed)
	if err != nil {
		return nil, decodeStats{}, err
	}

	stats := decodeStats{RecordsRead: len(rawRecords)}
	snaps := make([]replay.WireSnapshot, 0, len(rawRecords))
	sawMCP := false
	sawDirect := false

	for i, raw := range rawRecords {
		recNum := i + 1
		obj, err := parseTopLevelObject(raw)
		if err != nil {
			return nil, stats, fmt.Errorf("record %d: expected JSON object", recNum)
		}

		isJSONRPC := hasKey(obj, "jsonrpc")
		isCallTool := !isJSONRPC && (hasKey(obj, "structuredContent") || (hasKey(obj, "isError") && hasKey(obj, "content")))

		if format == formatMCPStdout && !isJSONRPC {
			return nil, stats, fmt.Errorf("record %d: expected JSON-RPC 2.0 frame for format %s", recNum, formatMCPStdout)
		}
		if format == formatJSONL && (isJSONRPC || isCallTool) {
			return nil, stats, fmt.Errorf("record %d: unexpected MCP envelope for format %s", recNum, formatJSONL)
		}

		var snapBytes json.RawMessage
		switch {
		case isJSONRPC:
			sawMCP = true
			extracted, outcome, err := extractFromJSONRPC(obj)
			if err != nil {
				return nil, stats, fmt.Errorf("record %d: %s", recNum, err.Error())
			}
			switch outcome {
			case extractSkipNonSnapshot:
				stats.SkippedNonSnapshot++
				continue
			case extractSkipToolError:
				stats.SkippedToolErrors++
				continue
			case extractSnapshot:
				snapBytes = extracted
			}

		case isCallTool:
			sawMCP = true
			extracted, outcome, err := extractFromCallToolResult(obj)
			if err != nil {
				return nil, stats, fmt.Errorf("record %d: %s", recNum, err.Error())
			}
			switch outcome {
			case extractSkipNonSnapshot:
				stats.SkippedNonSnapshot++
				continue
			case extractSkipToolError:
				stats.SkippedToolErrors++
				continue
			case extractSnapshot:
				snapBytes = extracted
			}

		default:
			sawDirect = true
			snapBytes = raw
		}

		snap, err := replay.DecodeWireSnapshot(snapBytes)
		if err != nil {
			return nil, stats, fmt.Errorf("record %d: %s", recNum, sanitizeDecodeError(err))
		}
		if sessionFilter != "" && snap.SessionID != sessionFilter {
			stats.SkippedOtherSess++
			continue
		}
		snaps = append(snaps, snap)
	}

	stats.SnapshotsDecoded = len(snaps)
	switch {
	case format != formatAuto:
		stats.DetectedFormat = format
	case sawMCP && sawDirect:
		stats.DetectedFormat = "mixed"
	case sawMCP:
		stats.DetectedFormat = formatMCPStdout
	default:
		stats.DetectedFormat = formatJSONL
	}

	if len(snaps) == 0 {
		return nil, stats, errors.New("no structured snapshots found in input")
	}
	return snaps, stats, nil
}

type extractOutcome int

const (
	extractSkipNonSnapshot extractOutcome = iota
	extractSkipToolError
	extractSnapshot
)

func extractFromJSONRPC(obj map[string]json.RawMessage) (json.RawMessage, extractOutcome, error) {
	// Validate jsonrpc version string without echoing raw value.
	var ver string
	if err := json.Unmarshal(obj["jsonrpc"], &ver); err != nil || ver != "2.0" {
		return nil, 0, errors.New("invalid jsonrpc version")
	}
	// Requests and notifications carry "method"; never inspect or echo "params".
	if hasKey(obj, "method") {
		return nil, extractSkipNonSnapshot, nil
	}
	// JSON-RPC error response; never inspect or echo error message/data.
	hasErr := false
	if rawErr, ok := obj["error"]; ok && !isJSONNull(rawErr) {
		hasErr = true
	}
	rawRes, hasResKey := obj["result"]
	hasRes := hasResKey && !isJSONNull(rawRes)
	if hasErr && hasRes {
		return nil, 0, errors.New("jsonrpc frame cannot contain both result and error")
	}
	if hasErr {
		return nil, extractSkipToolError, nil
	}
	if !hasRes {
		return nil, extractSkipNonSnapshot, nil
	}
	resObj, err := parseTopLevelObject(rawRes)
	if err != nil {
		return nil, 0, errors.New("jsonrpc result must be a JSON object")
	}
	return extractFromCallToolResult(resObj)
}

func extractFromCallToolResult(resObj map[string]json.RawMessage) (json.RawMessage, extractOutcome, error) {
	if rawIsErr, ok := resObj["isError"]; ok && !isJSONNull(rawIsErr) {
		var isErr bool
		if err := json.Unmarshal(rawIsErr, &isErr); err != nil {
			return nil, 0, errors.New("invalid isError boolean field")
		}
		if isErr {
			return nil, extractSkipToolError, nil
		}
	}

	rawSC, hasSC := resObj["structuredContent"]
	if !hasSC || isJSONNull(rawSC) {
		// Non-snapshot MCP result (initialize, tools/list, resources/read, prompts/get, etc.).
		return nil, extractSkipNonSnapshot, nil
	}
	scObj, err := parseTopLevelObject(rawSC)
	if err != nil {
		return nil, 0, errors.New("structuredContent must be a JSON object")
	}

	// dp-play-mcp disconnect tool returns {"session_id": "...", "closed": true}.
	if isDisconnectResult(scObj) {
		return nil, extractSkipNonSnapshot, nil
	}

	return rawSC, extractSnapshot, nil
}

func isDisconnectResult(scObj map[string]json.RawMessage) bool {
	rawClosed, ok := scObj["closed"]
	if !ok || isJSONNull(rawClosed) {
		return false
	}
	var closed bool
	if err := json.Unmarshal(rawClosed, &closed); err != nil {
		return false
	}
	// Only treat as disconnect if it carries none of the snapshot envelope fields.
	if hasKey(scObj, "state") || hasKey(scObj, "state_after") || hasKey(scObj, "seq") || hasKey(scObj, "prompt_received") {
		return false
	}
	return true
}

func splitJSONRecords(trimmed []byte) ([]json.RawMessage, error) {
	if trimmed[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		var arr []json.RawMessage
		if err := dec.Decode(&arr); err != nil {
			return nil, errors.New("invalid JSON array input")
		}
		var trailing json.RawMessage
		if err := dec.Decode(&trailing); err != io.EOF {
			return nil, errors.New("unexpected trailing data after JSON array")
		}
		if len(arr) > maxRecords {
			return nil, fmt.Errorf("input exceeds maximum of %d records", maxRecords)
		}
		return arr, nil
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	records := make([]json.RawMessage, 0, 16)
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("record %d: invalid JSON", len(records)+1)
		}
		if len(records) >= maxRecords {
			return nil, fmt.Errorf("input exceeds maximum of %d records", maxRecords)
		}
		records = append(records, raw)
	}
	return records, nil
}

func parseTopLevelObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("expected JSON object")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, errors.New("expected JSON object")
	}
	return obj, nil
}

func hasKey(m map[string]json.RawMessage, k string) bool {
	_, ok := m[k]
	return ok
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// sanitizeDecodeError converts replay.DecodeWireSnapshot errors into concise,
// structural messages guaranteed never to echo raw input values, tokens, or
// transcripts (for example from strconv or parseStrictInt errors).
func sanitizeDecodeError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()

	// Check fixed structural errors that contain no user-supplied values.
	exactSafe := []string{
		"expected JSON object",
		"expected non-null JSON object",
		`wire snapshot missing required field "seq"`,
		`wire snapshot missing required boolean field "prompt_received"`,
		`wire snapshot cannot contain both "state" and "state_after"`,
		`wire snapshot missing required "state" or "state_after"`,
	}
	for _, s := range exactSafe {
		if msg == s {
			return s
		}
	}

	// Known top-level field validation errors: drop any nested parser/token detail.
	topPrefixes := []string{
		`wire snapshot invalid "seq"`,
		`wire snapshot events`,
		`invalid string field "session_id"`,
		`invalid string field "action"`,
		`invalid string field "command"`,
		`invalid string field "text"`,
	}
	for _, p := range topPrefixes {
		if strings.HasPrefix(msg, p) {
			return p
		}
	}

	// State-level errors: identify known slot and structural reason without echoing values.
	if strings.HasPrefix(msg, "wire snapshot state: ") {
		rest := strings.TrimPrefix(msg, "wire snapshot state: ")
		stateSafe := []string{
			`state snapshot missing required boolean field "connected"`,
			`state snapshot missing required boolean field "gmcp_enabled"`,
			`state snapshot invalid "eor_enabled"`,
		}
		for _, p := range stateSafe {
			if strings.HasPrefix(rest, p) {
				return "wire snapshot state: " + p
			}
		}
		knownSlots := []string{
			"vitals", "status", "progression", "affects", "combat",
			"inventory", "equipment", "room", "entities", "skills", "doors",
		}
		for _, slot := range knownSlots {
			prefix := fmt.Sprintf("slot %q: ", slot)
			if strings.HasPrefix(rest, prefix) {
				slotRest := strings.TrimPrefix(rest, prefix)
				switch {
				case strings.Contains(slotRest, "missing required"):
					return fmt.Sprintf("wire snapshot state: slot %q missing required field", slot)
				case strings.Contains(slotRest, `invalid "seq"`):
					return fmt.Sprintf("wire snapshot state: slot %q invalid seq", slot)
				default:
					return fmt.Sprintf("wire snapshot state: slot %q invalid value", slot)
				}
			}
		}
		return "wire snapshot state: invalid state object"
	}

	return "invalid wire snapshot"
}
