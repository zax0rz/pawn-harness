package replay

import (
	"encoding/json"
	"fmt"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
)

// Policy proposes at most one action per replayed step using only the
// player-visible reducer state and adapted observation. Returning nil submits
// no proposal on this step.
type Policy func(state combat.State, obs AdaptedObservation) *combat.Proposal

// ReplayStep records one adapted wire snapshot and optional policy proposal
// executed through combat.Reduce. It exposes only player-visible values and
// carries no world identifiers.
type ReplayStep struct {
	Index          int              `json:"index"`
	WireSeq        uint64           `json:"wire_seq"`
	WireCommand    string           `json:"wire_command,omitempty"`
	PromptReceived bool             `json:"prompt_received"`
	Diagnostics    []Diagnostic     `json:"diagnostics,omitempty"`
	TextHints      TextSignals      `json:"text_hints"`
	ObserveEffect  combat.Effect    `json:"observe_effect"`
	Proposal       *combat.Proposal `json:"proposal,omitempty"`
	ProposalEffect *combat.Effect   `json:"proposal_effect,omitempty"`
	PhaseAfter     combat.Phase     `json:"phase_after"`
	HaltReason     string           `json:"halt_reason,omitempty"`
}

// ReplayResult separates adapted observations, policy proposals, guard holds,
// approved commands, and verified reducer outcomes for offline audit.
type ReplayResult struct {
	FinalState           combat.State       `json:"-"`
	Report               combat.Report      `json:"report"`
	Steps                []ReplayStep       `json:"steps"`
	AcceptedObservations int                `json:"accepted_observations"`
	RejectedObservations int                `json:"rejected_observations"`
	ProposedCount        int                `json:"proposed_count"`
	ApprovedCommands     []string           `json:"approved_commands"`
	HeldProposals        int                `json:"held_proposals"`
	DiagnosticCounts     map[Diagnostic]int `json:"diagnostic_counts"`
}

// RunSnapshots deterministically replays pre-built WireSnapshots through
// Adapter and combat.Reduce. It never mutates the input slice or snapshots.
func RunSnapshots(cfg combat.Config, adapterCfg AdapterConfig, snapshots []WireSnapshot, policy Policy) (ReplayResult, error) {
	state, err := combat.New(cfg)
	if err != nil {
		return ReplayResult{}, err
	}
	adapter := NewAdapter(adapterCfg)
	res := ReplayResult{
		Steps:            make([]ReplayStep, 0, len(snapshots)),
		ApprovedCommands: make([]string, 0),
		DiagnosticCounts: make(map[Diagnostic]int),
	}

	for i, snap := range snapshots {
		adapted := adapter.Adapt(snap)
		for _, d := range adapted.Diagnostics {
			res.DiagnosticCounts[d]++
		}

		var obsEff combat.Effect
		state, obsEff = combat.Reduce(state, combat.Observed(adapted.Observation))
		if obsEff.Accepted {
			res.AcceptedObservations++
		} else {
			res.RejectedObservations++
		}

		step := ReplayStep{
			Index:          i,
			WireSeq:        snap.Seq,
			WireCommand:    snap.Command,
			PromptReceived: snap.PromptReceived,
			Diagnostics:    append([]Diagnostic(nil), adapted.Diagnostics...),
			TextHints:      adapted.TextHints,
			ObserveEffect:  obsEff,
			PhaseAfter:     state.Phase,
			HaltReason:     state.HaltReason,
		}

		// Fail closed on conflicting duplicate Seq: combat.Observe ignores an
		// exact repeat of LastSeq without clearing readiness, so the replay
		// runner refuses to solicit or dispatch a proposal on a conflicted
		// duplicate sequence number.
		if policy != nil && !adapted.ConflictingDupSeq {
			if prop := policy(state, adapted); prop != nil {
				p := *prop
				res.ProposedCount++
				var propEff combat.Effect
				state, propEff = combat.Reduce(state, combat.Proposed(p))
				step.Proposal = &p
				step.ProposalEffect = &propEff
				step.PhaseAfter = state.Phase
				step.HaltReason = state.HaltReason
				if propEff.Accepted {
					if propEff.Command != "" {
						res.ApprovedCommands = append(res.ApprovedCommands, propEff.Command)
					}
				} else {
					res.HeldProposals++
				}
			}
		}

		res.Steps = append(res.Steps, step)
	}

	res.FinalState = state
	res.Report = state.Report()
	return res, nil
}

// RunJSONL strictly decodes newline-delimited dp-play-mcp JSONL snapshots and
// replays them deterministically through Adapter and combat.Reduce.
func RunJSONL(cfg combat.Config, adapterCfg AdapterConfig, jsonl []byte, policy Policy) (ReplayResult, error) {
	snaps, err := DecodeTrajectoryJSONL(jsonl)
	if err != nil {
		return ReplayResult{}, err
	}
	return RunSnapshots(cfg, adapterCfg, snaps, policy)
}

// RunDeltaScript feeds a synthetic GMCP delta script through WireSession,
// round-trips every resulting snapshot through JSON (verifying wire schema
// fidelity), and replays the decoded snapshots through Adapter and
// combat.Reduce.
func RunDeltaScript(cfg combat.Config, adapterCfg AdapterConfig, sessionID string, gmcpEnabled, eorEnabled bool, script []DeltaStep, policy Policy) (ReplayResult, error) {
	sess := NewWireSession(sessionID, gmcpEnabled, eorEnabled)
	snaps := make([]WireSnapshot, 0, len(script))
	for i, step := range script {
		rawSnap := sess.ApplyStep(step)
		encoded, err := json.Marshal(rawSnap)
		if err != nil {
			return ReplayResult{}, fmt.Errorf("delta step %d marshal: %w", i, err)
		}
		decoded, err := DecodeWireSnapshot(encoded)
		if err != nil {
			return ReplayResult{}, fmt.Errorf("delta step %d decode: %w", i, err)
		}
		snaps = append(snaps, decoded)
	}
	return RunSnapshots(cfg, adapterCfg, snaps, policy)
}
