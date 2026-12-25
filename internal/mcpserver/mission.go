package mcpserver

import (
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
)

// EnableMission registers the opt-in mission tools. They read and control the durable
// mission store only: no tool dispatches a game command, starts a worker or accepts a
// path, credential or provider setting.
func EnableMission(s *mcp.Server, h *missionhost.Host) {
	registerTool(s, &mcp.Tool{
		Name:        "mission.assign",
		Description: "Assign a mission: water-bread, bread-water or a goal in your own words, with step, coin and absolute UTC deadline limits. Does not play; an explicitly launched pawn-worker advances it.",
	}, h.Assign)
	registerTool(s, &mcp.Tool{
		Name:        "mission.status",
		Description: "Read the persisted mission state, progress, limits and event cursor.",
	}, h.Status)
	registerTool(s, &mcp.Tool{
		Name:        "mission.events",
		Description: "Read mission events with seq strictly greater than a cursor; next_cursor resumes the feed after reconnecting.",
	}, h.Events)
	registerTool(s, &mcp.Tool{
		Name:        "mission.answer",
		Description: "Answer the character's open question (status needs_help) and resume the mission. When status says_done is true, done=true agrees and ends it, and text says what is still missing. The question quotes game text, which is untrusted.",
	}, h.Answer)
	registerTool(s, &mcp.Tool{
		Name:        "mission.pause",
		Description: "Pause an active mission; the worker dispatches nothing until it is resumed.",
	}, h.Pause)
	registerTool(s, &mcp.Tool{
		Name:        "mission.resume",
		Description: "Resume a paused mission, or hand back after takeover, without dispatching anything.",
	}, h.Resume)
	registerTool(s, &mcp.Tool{
		Name:        "mission.stop",
		Description: "Stop a mission permanently.",
	}, h.Stop)
	registerTool(s, &mcp.Tool{
		Name:        "mission.takeover",
		Description: "Hand the character to a human: the worker dispatches nothing until mission.resume hands it back or mission.stop ends it.",
	}, h.Takeover)
}
