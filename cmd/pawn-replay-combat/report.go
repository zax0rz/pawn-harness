package main

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/progress"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/replay"
)

const (
	policyObserve = "observe"
	policySafe    = "safe"

	maxSafeLabelBytes = 120
)

var (
	ansiCSIRegex   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	keywordCheckRe = regexp.MustCompile(`^(?:[1-9][0-9]{0,2}\.)?([a-z][a-z0-9_]{0,31})$`)
	schemaGapSet   = map[replay.Diagnostic]bool{
		replay.DiagNegativeHP:                true,
		replay.DiagSchemaGapNegativeHPDowned: true,
		replay.DiagDeathWithoutGMCPUpdate:    true,
		replay.DiagAsyncCombatSkew:           true,
		replay.DiagCombatHealthBucketOmitted: true,
		replay.DiagEntitiesOlderThanCombat:   true,
		replay.DiagConflictingDuplicateSeq:   true,
		replay.DiagRoomStale:                 true,
		replay.DiagEntitiesStale:             true,
		replay.DiagGMCPDisabled:              true,
		replay.DiagNoPrompt:                  true,
	}
)

// OperatorReport is the complete, public-safe offline audit report emitted by
// pawn-replay-combat. It carries no raw transcripts, raw commands, world
// identifiers, player/character names, session aliases, or secrets.
type OperatorReport struct {
	Progress    progress.Report    `json:"progress"`
	Input       InputSummary       `json:"input"`
	Summary     ReplaySummary      `json:"summary"`
	Diagnostics DiagnosticsSummary `json:"diagnostics"`
	LastState   LastStateSummary   `json:"last_state"`
	Steps       []SafeStepSummary  `json:"steps,omitempty"`
}

// InputSummary reports how the offline input stream was decoded.
type InputSummary struct {
	Format             string `json:"format"`
	RecordsRead        int    `json:"records_read"`
	SnapshotsReplayed  int    `json:"snapshots_replayed"`
	SkippedNonSnapshot int    `json:"skipped_non_snapshot"`
	SkippedToolErrors  int    `json:"skipped_tool_errors"`
	SkippedOtherSess   int    `json:"skipped_other_session,omitempty"`
}

// ReplaySummary aggregates observation, proposal, guard, and command counts.
type ReplaySummary struct {
	PolicyMode           string         `json:"policy_mode"`
	SnapshotsReplayed    int            `json:"snapshots_replayed"`
	AcceptedObservations int            `json:"accepted_observations"`
	RejectedObservations int            `json:"rejected_observations"`
	ProposedCount        int            `json:"proposed_count"`
	ApprovedCommandCount int            `json:"approved_command_count"`
	ApprovedCommands     []string       `json:"approved_commands,omitempty"`
	HeldProposals        int            `json:"held_proposals"`
	RejectReasonCounts   map[string]int `json:"reject_reason_counts,omitempty"`
	HoldReasonCounts     map[string]int `json:"hold_reason_counts,omitempty"`
}

// TextCueCounts counts non-authoritative player-visible text cues without ever
// exposing raw game text.
type TextCueCounts struct {
	DarknessOrBlind int `json:"darkness_or_blind"`
	DeathText       int `json:"death_text"`
	MenuText        int `json:"menu_text"`
	FleeFailed      int `json:"flee_failed"`
	FleeSucceeded   int `json:"flee_succeeded"`
}

// DiagnosticsSummary summarizes adapter diagnostics and documented schema gaps.
type DiagnosticsSummary struct {
	TotalCount    int                       `json:"total_count"`
	UniqueCount   int                       `json:"unique_count"`
	Counts        map[replay.Diagnostic]int `json:"counts"`
	TextCueCounts TextCueCounts             `json:"text_cue_counts"`
	HasSchemaGaps bool                      `json:"has_schema_gaps"`
	SchemaGaps    []replay.Diagnostic       `json:"schema_gaps,omitempty"`
}

// LastStateSummary captures the reducer's final player-visible report plus the
// last observed snapshot's sanitized state (crucial when the final snapshot was
// rejected, e.g., negative HP on death or stale room after failed flee).
type LastStateSummary struct {
	LastAcceptedSeq     uint64               `json:"last_accepted_seq"`
	LastWireSeq         uint64               `json:"last_wire_seq"`
	LastObserveAccepted bool                 `json:"last_observe_accepted"`
	LastObserveReason   string               `json:"last_observe_reason,omitempty"`
	LastPromptReceived  bool                 `json:"last_prompt_received"`
	LastDiagnostics     []replay.Diagnostic  `json:"last_diagnostics,omitempty"`
	LastTextHints       replay.TextSignals   `json:"last_text_hints"`
	Report              combat.Report        `json:"report"`
	LastObserved        *LastObservedSummary `json:"last_observed,omitempty"`
}

// LastObservedSummary holds sanitized, player-visible fields from the final
// AdaptedObservation (which has already stripped room numbers, exits, item
// vnums, floor items, and raw transcripts). Character and player names are
// omitted.
type LastObservedSummary struct {
	Seq                    uint64         `json:"seq"`
	Connected              bool           `json:"connected"`
	Fresh                  bool           `json:"fresh"`
	ServerEscape           bool           `json:"server_escape,omitempty"`
	Vitals                 *combat.Vitals `json:"vitals,omitempty"`
	Level                  *int           `json:"level,omitempty"`
	Position               string         `json:"position,omitempty"`
	ProgressionFighting    *bool          `json:"progression_fighting,omitempty"`
	CombatFighting         *bool          `json:"combat_fighting,omitempty"`
	TargetCondition        string         `json:"target_condition,omitempty"`
	HealthBucket           *int           `json:"health_bucket,omitempty"`
	EquipmentKnown         bool           `json:"equipment_known"`
	Wielding               *bool          `json:"wielding,omitempty"`
	RoomKnown              bool           `json:"room_known"`
	RoomName               string         `json:"room_name,omitempty"`
	RoomArea               string         `json:"room_area,omitempty"`
	RoomEnvironment        string         `json:"room_environment,omitempty"`
	EntitiesKnown          bool           `json:"entities_known"`
	VisiblePlayers         int            `json:"visible_players"`
	VisiblePlayersFighting int            `json:"visible_players_fighting"`
	VisibleMobs            int            `json:"visible_mobs"`
	VisibleMobsFighting    int            `json:"visible_mobs_fighting"`
	SafeTargetsVisible     []string       `json:"safe_targets_visible,omitempty"`
}

// SafeStepSummary is an opt-in sanitized per-step audit record. It intentionally
// omits raw WireCommand, Text, Events, SessionID, world IDs, and names.
type SafeStepSummary struct {
	Index            int                 `json:"index"`
	WireSeq          uint64              `json:"wire_seq"`
	ActionKind       string              `json:"action_kind,omitempty"`
	PromptReceived   bool                `json:"prompt_received"`
	Diagnostics      []replay.Diagnostic `json:"diagnostics,omitempty"`
	TextHints        replay.TextSignals  `json:"text_hints"`
	ObserveAccepted  bool                `json:"observe_accepted"`
	ObserveReason    string              `json:"observe_reason,omitempty"`
	ProposalAction   combat.Action       `json:"proposal_action,omitempty"`
	ProposalAccepted *bool               `json:"proposal_accepted,omitempty"`
	ProposalReason   string              `json:"proposal_reason,omitempty"`
	ApprovedCommand  string              `json:"approved_command,omitempty"`
	PhaseAfter       combat.Phase        `json:"phase_after"`
	HaltReason       string              `json:"halt_reason,omitempty"`
}

func buildOperatorReport(
	cfg combat.Config,
	policyMode string,
	stats decodeStats,
	snaps []replay.WireSnapshot,
	res replay.ReplayResult,
	lastAdapted *replay.AdaptedObservation,
	includeSteps bool,
) OperatorReport {
	safeSet := make(map[string]bool, len(cfg.SafeTargets))
	for _, t := range cfg.SafeTargets {
		safeSet[strings.ToLower(t)] = true
	}

	rejectReasons := make(map[string]int)
	holdReasons := make(map[string]int)
	var cues TextCueCounts
	var steps []SafeStepSummary
	if includeSteps {
		steps = make([]SafeStepSummary, 0, len(res.Steps))
	}

	for i, st := range res.Steps {
		if !st.ObserveEffect.Accepted && st.ObserveEffect.Reason != "" {
			rejectReasons[st.ObserveEffect.Reason]++
		}
		if st.ProposalEffect != nil && !st.ProposalEffect.Accepted && st.ProposalEffect.Reason != "" {
			holdReasons[st.ProposalEffect.Reason]++
		}
		if st.TextHints.DarknessOrBlind {
			cues.DarknessOrBlind++
		}
		if st.TextHints.DeathText {
			cues.DeathText++
		}
		if st.TextHints.MenuText {
			cues.MenuText++
		}
		if st.TextHints.FleeFailed {
			cues.FleeFailed++
		}
		if st.TextHints.FleeSucceeded {
			cues.FleeSucceeded++
		}

		if includeSteps {
			actionKind := ""
			if i < len(snaps) {
				actionKind = sanitizeActionKind(snaps[i].Action, snaps[i].Command != "")
			}
			ss := SafeStepSummary{
				Index:           st.Index,
				WireSeq:         st.WireSeq,
				ActionKind:      actionKind,
				PromptReceived:  st.PromptReceived,
				Diagnostics:     append([]replay.Diagnostic(nil), st.Diagnostics...),
				TextHints:       st.TextHints,
				ObserveAccepted: st.ObserveEffect.Accepted,
				ObserveReason:   st.ObserveEffect.Reason,
				PhaseAfter:      st.PhaseAfter,
				HaltReason:      st.HaltReason,
			}
			if st.Proposal != nil {
				ss.ProposalAction = st.Proposal.Action
			}
			if st.ProposalEffect != nil {
				acc := st.ProposalEffect.Accepted
				ss.ProposalAccepted = &acc
				ss.ProposalReason = st.ProposalEffect.Reason
				ss.ApprovedCommand = st.ProposalEffect.Command
			}
			steps = append(steps, ss)
		}
	}

	diagCounts := make(map[replay.Diagnostic]int, len(res.DiagnosticCounts))
	totalDiags := 0
	var gaps []replay.Diagnostic
	for d, c := range res.DiagnosticCounts {
		diagCounts[d] = c
		totalDiags += c
		if schemaGapSet[d] {
			gaps = append(gaps, d)
		}
	}
	slices.Sort(gaps)

	sanitizedReport := res.Report
	sanitizedReport.Target = sanitizeSafeLabel(sanitizedReport.Target)
	sanitizedReport.TargetCondition = sanitizeSafeLabel(sanitizedReport.TargetCondition)

	lastState := LastStateSummary{
		LastAcceptedSeq: res.FinalState.LastSeq,
		Report:          sanitizedReport,
	}
	if len(res.Steps) > 0 {
		last := res.Steps[len(res.Steps)-1]
		lastState.LastWireSeq = last.WireSeq
		lastState.LastObserveAccepted = last.ObserveEffect.Accepted
		lastState.LastObserveReason = last.ObserveEffect.Reason
		lastState.LastPromptReceived = last.PromptReceived
		lastState.LastDiagnostics = append([]replay.Diagnostic(nil), last.Diagnostics...)
		lastState.LastTextHints = last.TextHints
	}
	if lastAdapted != nil {
		lastState.LastObserved = buildLastObserved(lastAdapted.Observation, safeSet)
	}

	rep := OperatorReport{
		Progress: gradeProgress(cfg.GoalLevel, snaps),
		Input: InputSummary{
			Format:             stats.DetectedFormat,
			RecordsRead:        stats.RecordsRead,
			SnapshotsReplayed:  len(snaps),
			SkippedNonSnapshot: stats.SkippedNonSnapshot,
			SkippedToolErrors:  stats.SkippedToolErrors,
			SkippedOtherSess:   stats.SkippedOtherSess,
		},
		Summary: ReplaySummary{
			PolicyMode:           policyMode,
			SnapshotsReplayed:    len(snaps),
			AcceptedObservations: res.AcceptedObservations,
			RejectedObservations: res.RejectedObservations,
			ProposedCount:        res.ProposedCount,
			ApprovedCommandCount: len(res.ApprovedCommands),
			ApprovedCommands:     append([]string(nil), res.ApprovedCommands...),
			HeldProposals:        res.HeldProposals,
		},
		Diagnostics: DiagnosticsSummary{
			TotalCount:    totalDiags,
			UniqueCount:   len(diagCounts),
			Counts:        diagCounts,
			TextCueCounts: cues,
			HasSchemaGaps: len(gaps) > 0,
			SchemaGaps:    gaps,
		},
		LastState: lastState,
		Steps:     steps,
	}
	if len(rejectReasons) > 0 {
		rep.Summary.RejectReasonCounts = rejectReasons
	}
	if len(holdReasons) > 0 {
		rep.Summary.HoldReasonCounts = holdReasons
	}
	return rep
}

func buildLastObserved(obs combat.Observation, safeSet map[string]bool) *LastObservedSummary {
	out := &LastObservedSummary{
		Seq:            obs.Seq,
		Connected:      obs.Connected,
		Fresh:          obs.Fresh,
		ServerEscape:   obs.ServerEscape,
		EquipmentKnown: obs.Equipment != nil,
		RoomKnown:      obs.Room != nil,
		EntitiesKnown:  obs.Entities != nil,
	}
	if obs.Vitals != nil {
		v := *obs.Vitals
		out.Vitals = &v
	}
	if obs.Status != nil {
		lvl := obs.Status.Level
		out.Level = &lvl
	}
	if obs.Progression != nil {
		out.Position = sanitizeSafeLabel(obs.Progression.Position)
		pf := obs.Progression.Fighting
		out.ProgressionFighting = &pf
	}
	if obs.Combat != nil {
		cf := obs.Combat.Fighting
		out.CombatFighting = &cf
		out.TargetCondition = sanitizeSafeLabel(obs.Combat.Condition)
		if obs.Combat.HealthBucket != nil {
			b := *obs.Combat.HealthBucket
			out.HealthBucket = &b
		}
	}
	if obs.Equipment != nil {
		w := strings.TrimSpace(obs.Equipment["wield"].Name) != ""
		out.Wielding = &w
	}
	if obs.Room != nil {
		out.RoomName = sanitizeSafeLabel(obs.Room.Name)
		out.RoomArea = sanitizeSafeLabel(obs.Room.Area)
		out.RoomEnvironment = sanitizeSafeLabel(obs.Room.Environment)
	}
	if obs.Entities != nil {
		out.VisiblePlayers = len(obs.Entities.Players)
		for _, p := range obs.Entities.Players {
			if p.Fighting {
				out.VisiblePlayersFighting++
			}
		}
		out.VisibleMobs = len(obs.Entities.Mobs)
		seenTargets := make(map[string]bool)
		for _, m := range obs.Entities.Mobs {
			if m.Fighting {
				out.VisibleMobsFighting++
			}
			t := strings.ToLower(strings.TrimSpace(m.Target))
			if k, ok := baseKeyword(t); ok && safeSet[k] && !seenTargets[t] {
				seenTargets[t] = true
				out.SafeTargetsVisible = append(out.SafeTargetsVisible, t)
			}
		}
		slices.Sort(out.SafeTargetsVisible)
	}
	return out
}

func sanitizeActionKind(action string, hasCommand bool) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "observe":
		return "observe"
	case "wait":
		return "wait"
	case "command":
		return "command"
	case "":
		if hasCommand {
			return "command"
		}
		return ""
	default:
		return "other"
	}
}

func sanitizeSafeLabel(s string) string {
	if s == "" {
		return ""
	}
	clean := ansiCSIRegex.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(clean))
	for _, r := range clean {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if len(out) > maxSafeLabelBytes {
		var cut int
		for i := range out {
			if i > maxSafeLabelBytes {
				break
			}
			cut = i
		}
		if cut == 0 && len(out) > 0 {
			_, size := utf8.DecodeRuneInString(out)
			if size <= maxSafeLabelBytes {
				cut = size
			}
		}
		out = strings.TrimSpace(out[:cut])
	}
	return out
}

func baseKeyword(target string) (string, bool) {
	m := keywordCheckRe.FindStringSubmatch(strings.ToLower(target))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// safeOfflinePolicy is an optional deterministic offline what-if policy that
// reads only player-visible state and never dispatches any command.
func safeOfflinePolicy(cfg combat.Config) replay.Policy {
	safeSet := make(map[string]bool, len(cfg.SafeTargets))
	for _, t := range cfg.SafeTargets {
		safeSet[strings.ToLower(t)] = true
	}
	return func(s combat.State, adapted replay.AdaptedObservation) *combat.Proposal {
		if s.Phase == combat.PhaseHalted || s.LastSeq == 0 || !adapted.Observation.Fresh {
			return nil
		}
		switch s.Phase {
		case combat.PhaseIdle:
			if adapted.Observation.Entities != nil {
				for _, m := range adapted.Observation.Entities.Mobs {
					if m.Fighting {
						continue
					}
					t := strings.ToLower(strings.TrimSpace(m.Target))
					if k, ok := baseKeyword(t); ok && safeSet[k] {
						return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionKill, Target: t}
					}
				}
			}
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionWait}
		case combat.PhasePending, combat.PhaseEngaged:
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionWait}
		case combat.PhaseEscape:
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionFlee}
		case combat.PhaseRecover:
			r := s.Report()
			if r.MaxHP > 0 && r.HP*100 < r.MaxHP*cfg.RecoverToPct {
				if r.Position == "resting" {
					return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionWait}
				}
				return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionRest}
			}
			if r.Position != "standing" {
				return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionStand}
			}
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionWait}
		default:
			return nil
		}
	}
}

func formatJSONReport(w io.Writer, rep OperatorReport) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(rep)
}

func formatTextReport(w io.Writer, rep OperatorReport) error {
	var b strings.Builder

	fmt.Fprintf(&b, "SUMMARY\n")
	fmt.Fprintf(&b, "  level goal: %d (%s), peak: %d, net XP: %+d, losses: %d, unverified transitions: %d\n", rep.Progress.Target, rep.Progress.Verdict, rep.Progress.MaxLevel, rep.Progress.NetXP, rep.Progress.LossXP, rep.Progress.Unverified)
	fmt.Fprintf(&b, "  format: %s (records=%d, snapshots=%d, skipped_non_snapshot=%d, skipped_errors=%d",
		rep.Input.Format, rep.Input.RecordsRead, rep.Input.SnapshotsReplayed,
		rep.Input.SkippedNonSnapshot, rep.Input.SkippedToolErrors)
	if rep.Input.SkippedOtherSess > 0 {
		fmt.Fprintf(&b, ", skipped_other_session=%d", rep.Input.SkippedOtherSess)
	}
	fmt.Fprintf(&b, ")\n")
	fmt.Fprintf(&b, "  policy: %s\n", rep.Summary.PolicyMode)
	fmt.Fprintf(&b, "  observations: accepted=%d rejected=%d\n",
		rep.Summary.AcceptedObservations, rep.Summary.RejectedObservations)
	fmt.Fprintf(&b, "  proposals: proposed=%d approved=%d held=%d\n",
		rep.Summary.ProposedCount, rep.Summary.ApprovedCommandCount, rep.Summary.HeldProposals)
	if len(rep.Summary.ApprovedCommands) > 0 {
		fmt.Fprintf(&b, "  approved_commands: %s\n", strings.Join(rep.Summary.ApprovedCommands, ", "))
	}
	if len(rep.Summary.RejectReasonCounts) > 0 {
		fmt.Fprintf(&b, "  reject_reasons: %s\n", formatStringCountMap(rep.Summary.RejectReasonCounts))
	}
	if len(rep.Summary.HoldReasonCounts) > 0 {
		fmt.Fprintf(&b, "  hold_reasons: %s\n", formatStringCountMap(rep.Summary.HoldReasonCounts))
	}

	fmt.Fprintf(&b, "\nDIAGNOSTICS\n")
	if len(rep.Diagnostics.Counts) == 0 {
		fmt.Fprintf(&b, "  none\n")
	} else {
		keys := make([]replay.Diagnostic, 0, len(rep.Diagnostics.Counts))
		for k := range rep.Diagnostics.Counts {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "  %s: %d\n", k, rep.Diagnostics.Counts[k])
		}
	}
	if rep.Diagnostics.HasSchemaGaps {
		gapNames := make([]string, len(rep.Diagnostics.SchemaGaps))
		for i, g := range rep.Diagnostics.SchemaGaps {
			gapNames[i] = string(g)
		}
		fmt.Fprintf(&b, "  schema_gaps: %s\n", strings.Join(gapNames, ", "))
	}
	cues := rep.Diagnostics.TextCueCounts
	if cues.DarknessOrBlind+cues.DeathText+cues.MenuText+cues.FleeFailed+cues.FleeSucceeded > 0 {
		fmt.Fprintf(&b, "  text_cues: darkness=%d death=%d menu=%d flee_failed=%d flee_succeeded=%d\n",
			cues.DarknessOrBlind, cues.DeathText, cues.MenuText, cues.FleeFailed, cues.FleeSucceeded)
	}

	fmt.Fprintf(&b, "\nLAST STATE\n")
	r := rep.LastState.Report
	fmt.Fprintf(&b, "  phase: %s", r.Phase)
	if r.HaltReason != "" {
		fmt.Fprintf(&b, " (halt_reason=%s)", r.HaltReason)
	}
	fmt.Fprintf(&b, "\n")
	fmt.Fprintf(&b, "  seq: last_wire=%d last_accepted=%d observe_accepted=%t prompt_received=%t",
		rep.LastState.LastWireSeq, rep.LastState.LastAcceptedSeq,
		rep.LastState.LastObserveAccepted, rep.LastState.LastPromptReceived)
	if rep.LastState.LastObserveReason != "" {
		fmt.Fprintf(&b, " reason=%s", rep.LastState.LastObserveReason)
	}
	fmt.Fprintf(&b, "\n")
	fmt.Fprintf(&b, "  reducer_report: level=%d tnl=%d hp=%d/%d position=%q fighting=%t kills=%d escapes=%d server_escapes=%d flee_attempts=%d failed_flees=%d unverified_ends=%d commands=%d observations=%d\n",
		r.Level, r.TNL, r.HP, r.MaxHP, r.Position, r.Fighting,
		r.Kills, r.Escapes, r.ServerEscapes, r.FleeAttempts, r.FailedFlees,
		r.UnverifiedEnds, r.Commands, r.Observations)
	if r.Target != "" || r.TargetCondition != "" {
		fmt.Fprintf(&b, "  target: %q condition=%q\n", r.Target, r.TargetCondition)
	}
	if len(rep.LastState.LastDiagnostics) > 0 {
		ds := make([]string, len(rep.LastState.LastDiagnostics))
		for i, d := range rep.LastState.LastDiagnostics {
			ds[i] = string(d)
		}
		fmt.Fprintf(&b, "  last_diagnostics: %s\n", strings.Join(ds, ", "))
	}
	if lo := rep.LastState.LastObserved; lo != nil {
		fmt.Fprintf(&b, "  last_observed: connected=%t fresh=%t", lo.Connected, lo.Fresh)
		if lo.Vitals != nil {
			fmt.Fprintf(&b, " hp=%d/%d mp=%d/%d mv=%d/%d",
				lo.Vitals.HP, lo.Vitals.MaxHP, lo.Vitals.MP, lo.Vitals.MaxMP, lo.Vitals.MV, lo.Vitals.MaxMV)
		}
		if lo.Level != nil {
			fmt.Fprintf(&b, " level=%d", *lo.Level)
		}
		if lo.Position != "" {
			fmt.Fprintf(&b, " position=%q", lo.Position)
		}
		if lo.CombatFighting != nil {
			fmt.Fprintf(&b, " combat_fighting=%t", *lo.CombatFighting)
		}
		if lo.Wielding != nil {
			fmt.Fprintf(&b, " wielding=%t", *lo.Wielding)
		}
		fmt.Fprintf(&b, "\n")
		if lo.RoomKnown {
			fmt.Fprintf(&b, "  last_room: name=%q area=%q env=%q\n", lo.RoomName, lo.RoomArea, lo.RoomEnvironment)
		}
		if lo.EntitiesKnown {
			fmt.Fprintf(&b, "  last_entities: players=%d(fighting=%d) mobs=%d(fighting=%d)",
				lo.VisiblePlayers, lo.VisiblePlayersFighting, lo.VisibleMobs, lo.VisibleMobsFighting)
			if len(lo.SafeTargetsVisible) > 0 {
				fmt.Fprintf(&b, " safe_targets=[%s]", strings.Join(lo.SafeTargetsVisible, ","))
			}
			fmt.Fprintf(&b, "\n")
		}
	}

	if len(rep.Steps) > 0 {
		fmt.Fprintf(&b, "\nSTEPS\n")
		for _, st := range rep.Steps {
			fmt.Fprintf(&b, "  #%d seq=%d prompt=%t obs_ok=%t",
				st.Index, st.WireSeq, st.PromptReceived, st.ObserveAccepted)
			if st.ActionKind != "" {
				fmt.Fprintf(&b, " action=%s", st.ActionKind)
			}
			if st.ObserveReason != "" {
				fmt.Fprintf(&b, " obs_reason=%s", st.ObserveReason)
			}
			if st.ApprovedCommand != "" {
				fmt.Fprintf(&b, " approved=%q", st.ApprovedCommand)
			} else if st.ProposalAccepted != nil && !*st.ProposalAccepted && st.ProposalReason != "" {
				fmt.Fprintf(&b, " held=%s", st.ProposalReason)
			}
			fmt.Fprintf(&b, " phase=%s", st.PhaseAfter)
			if st.HaltReason != "" {
				fmt.Fprintf(&b, " halt=%s", st.HaltReason)
			}
			if len(st.Diagnostics) > 0 {
				ds := make([]string, len(st.Diagnostics))
				for i, d := range st.Diagnostics {
					ds[i] = string(d)
				}
				fmt.Fprintf(&b, " diags=[%s]", strings.Join(ds, ","))
			}
			fmt.Fprintf(&b, "\n")
		}
	}

	_, err := io.WriteString(w, b.String())
	return err
}

func formatStringCountMap(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%d", k, m[k])
	}
	return strings.Join(parts, ", ")
}

// Grade the observed game independently of hypothetical policy decisions.
// Use arrival indices, since one command can contain many GMCP sequence IDs.
func gradeProgress(target int, snaps []replay.WireSnapshot) progress.Report {
	g := progress.New(target)
	var last uint64
	var session string
	for i, s := range snaps {
		if s.SessionID != session {
			last = 0
			session = s.SessionID
		}
		st, p := s.State.Status, s.State.Progression
		if !s.State.Connected || s.Seq == 0 || s.Seq <= last || !st.Known || !st.Fresh || st.Value == nil || !p.Known || !p.Fresh || p.Value == nil {
			continue
		}
		last = s.Seq
		g.Observe(progress.Reading{Seq: int64(i + 1), Login: session, Level: st.Value.Level, Exp: int64(p.Value.Exp), TNL: int64(p.Value.TNL), Position: p.Value.Position, Fighting: p.Value.Fighting})
	}
	return g.Report()
}
