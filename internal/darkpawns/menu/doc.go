// Package menu connects Dark Pawns dp-play-mcp GMCP snapshots to
// internal/options.
//
// It maps mortal-visible GMCP state (decoded strictly by
// internal/darkpawns/combat/replay) into options.Observation, supplies a
// generic Dark Pawns verb grammar grounded in the game's help topics and
// command gates, and builds bounded, deterministic menus without world
// identifiers (room numbers, item vnums), network sockets, or goal-, route-,
// item-, or place-specific knowledge.
package menu
