// Package replay provides an offline, deterministic adapter and synthetic
// replay harness from player-visible dp-play-mcp wire snapshots and GMCP delta
// streams into internal/darkpawns/combat.Observation, driven through
// combat.Reduce.
//
// Nothing in this package opens a socket, spawns a process, reads a clock,
// uses randomness, or mutates parent package state. All fixtures and tests are
// synthetic and carry no private game logs or hidden world identifiers.
//
// # Wire fidelity
//
// Wire types in wire.go mirror the actual player-visible JSON structures
// emitted by Dark Pawns's dp-play-mcp server (cmd/dp-play-mcp and
// pkg/mudclient): ObserveResult, CommandResult, TrajectoryRecord,
// StateSnapshot, Tracked[T], and Event. WireSession in delta.go mirrors
// pkg/mudclient's offline GMCP delta accumulation, room freshness invalidation
// on movement/look/flee, darkness/blindness room clearing, EOR prompt marking,
// and disconnect handling.
//
// # Information boundary
//
// World identifiers carried on the wire for Mudlet/mapper compatibility
// (Room.Info.num, Room.Info.exits destination vnums, Room.Entities.num,
// Char.Items.*.vnum, floor items) and non-combat buckets (Group.Info,
// World.Time, Comm.Channel.Text, Help.Topic) are never copied into
// combat.Observation, Diagnostic, or ReplayResult. Room.Info.num and
// Room.Entities.num are compared only internally to reject mismatched
// room/entity pairs.
//
// # Fail-closed and no-invention rules
//
// The adapter never invents missing fields, never clamps negative HP to zero,
// never fabricates health_bucket when omitted on the wire, and never overrides
// stale/unknown/contradictory GMCP buckets using free-form text. Text cues
// (death, menu prompt, failed flee, darkness/blindness) are surfaced solely as
// non-authoritative TextSignals and diagnostics; any conflict with GMCP state
// fails closed.
//
// # Documented schema gaps
//
// See README.md next to this file for the full table of verified gaps between
// Dark Pawns / dp-play-mcp wire behavior and internal/darkpawns/combat,
// including CircleMUD negative HP on downed/dead states, death-to-menu
// suppression of Char.Progression, async gmcpVitals() skew between prompts,
// mayChangeRoomView("flee") marking Room/Entities stale on failed flee,
// omitempty hiding health_bucket==0, and Room.Entities not re-emitting during
// combat.
package replay
