package menu

import (
	"regexp"
	"slices"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/options"
)

// Dark Pawns position tiers from src/structs.h (POS_DEAD..POS_STANDING) and
// pkg/game/constants.go (PositionNames). Each verb uses the exact minimum
// posture and combat rule enforced by Dark Pawns's command table and handler.
var (
	posSleepingOrAbove = []string{"sleeping", "resting", "sitting", "fighting", "standing"}
	posRestingOrAbove  = []string{"resting", "sitting", "fighting", "standing"}
	posSittingOrAbove  = []string{"sitting", "fighting", "standing"}
	posFightingOrAbove = []string{"fighting", "standing"}
	posStanding        = []string{"standing"}
)

// baseVerbs is the generic Dark Pawns command grammar an ordinary low-level
// mortal player needs. No goal, route, item, or place knowledge appears here.
//
// Each entry documents where a mortal player learns the verb (help topic or
// in-game refusal) along with the minimum posture and combat rule enforced by
// the server.
var baseVerbs = []options.Verb{
	// Movement: learned from "help north" (NORTH SOUTH EAST WEST UP DOWN,
	// commands.hlp); standing and out of combat (POS_STANDING; refusal while
	// fighting: "No way!  You're fighting for your life!"), requires movement
	// points (refusal when exhausted: "You are too exhausted.").
	{
		Command:          "",
		Description:      "go",
		Target:           options.TargetExit,
		RequiredPostures: posStanding,
		Combat:           options.CombatForbidden,
		MinResources:     map[string]int{"mv": 1},
	},

	// Look: learned from "help look" (LOOK, commands.hlp); POS_RESTING or above,
	// allowed in or out of combat.
	{
		Command:          "look",
		Description:      "look around",
		Target:           options.TargetNone,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Examine: learned from "help examine" (EXAMINE, commands.hlp); POS_RESTING
	// or above, allowed in or out of combat; searches room items, carried items,
	// worn equipment, and room creatures.
	{
		Command:          "examine",
		Description:      "examine",
		Target:           options.TargetRoomItem,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},
	{
		Command:          "examine",
		Description:      "examine",
		Target:           options.TargetInventory,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},
	{
		Command:          "examine",
		Description:      "examine",
		Target:           options.TargetEquipment,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},
	{
		Command:          "examine",
		Description:      "examine",
		Target:           options.TargetCreature,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Consider: learned from "help consider" (CONSIDER, commands.hlp);
	// POS_RESTING or above. The game answers in words how a fight would go.
	{
		Command:          "consider",
		Description:      "judge how dangerous it is to fight",
		Target:           options.TargetCreature,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Get: learned from "help get" (GET TAKE, commands.hlp); POS_RESTING or
	// above, allowed in or out of combat.
	{
		Command:          "get",
		Description:      "get",
		Target:           options.TargetRoomItem,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Drop: learned from "help drop" (DROP, commands.hlp); POS_RESTING or above,
	// allowed in or out of combat.
	{
		Command:          "drop",
		Description:      "drop",
		Target:           options.TargetInventory,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Wear: learned from "help wear" (WEAR, commands.hlp); POS_RESTING or above,
	// allowed in or out of combat.
	{
		Command:          "wear",
		Description:      "wear",
		Target:           options.TargetInventory,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Hold: learned from "help hold" (GRAB HOLD, commands.hlp), which gives a
	// torch as its example; POS_RESTING or above, allowed in or out of combat.
	{
		Command:          "hold",
		Description:      "hold",
		Target:           options.TargetInventory,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Wield: learned from "help wield" (WIELD, commands.hlp); POS_RESTING or
	// above, allowed in or out of combat.
	{
		Command:          "wield",
		Description:      "wield",
		Target:           options.TargetInventory,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Remove: learned from "help remove" (REMOVE, commands.hlp); POS_RESTING or
	// above, allowed in or out of combat.
	{
		Command:          "remove",
		Description:      "remove",
		Target:           options.TargetEquipment,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Eat: learned from "help eat" (EAT DRINK SIP TASTE, commands.hlp);
	// POS_RESTING or above, allowed in or out of combat, carried items.
	{
		Command:          "eat",
		Description:      "eat",
		Target:           options.TargetInventory,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Drink: learned from "help drink" (EAT DRINK SIP TASTE, commands.hlp);
	// POS_RESTING or above, allowed in or out of combat; targets carried drink
	// containers or room drink sources (such as fountains).
	{
		Command:          "drink",
		Description:      "drink",
		Target:           options.TargetInventory,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},
	{
		Command:          "drink",
		Description:      "drink",
		Target:           options.TargetRoomItem,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Kill: learned from "help kill" (KILL HIT, commands.hlp); mortals delegate
	// to hit, which refuses unless standing and not already engaged ("You do the
	// best you can!"). Marked Attack so players are never targetable.
	{
		Command:          "kill",
		Description:      "attack",
		Target:           options.TargetCreature,
		RequiredPostures: posStanding,
		Combat:           options.CombatForbidden,
		Attack:           true,
	},

	// Flee: learned from "help flee" (FLEE, commands.hlp) and "help wimpy"
	// (cannot flee if not standing/fighting; refusal: "Get on your feet first!").
	// Offered while in combat.
	{
		Command:          "flee",
		Description:      "flee combat",
		Target:           options.TargetNone,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatOnly,
	},

	// Rest: learned from "help rest" (WAKE SLEEPING REST SIT STAND, commands.hlp)
	// and handler refusals ("You are already resting.", "Rest while fighting?
	// Are you MAD?"). Actionable from sitting or standing out of combat.
	{
		Command:          "rest",
		Description:      "rest",
		Target:           options.TargetNone,
		RequiredPostures: []string{"sitting", "standing"},
		Combat:           options.CombatForbidden,
	},

	// Sit: learned from "help sit" (WAKE SLEEPING REST SIT STAND, commands.hlp)
	// and handler refusals ("You're sitting already.", "Sit down while fighting?
	// are you MAD?"). Actionable from resting or standing out of combat.
	{
		Command:          "sit",
		Description:      "sit down",
		Target:           options.TargetNone,
		RequiredPostures: []string{"resting", "standing"},
		Combat:           options.CombatForbidden,
	},

	// Sleep: learned from "help sleep" (SLEEP, commands.hlp) and handler refusals
	// ("You are already sound asleep.", "Sleep while fighting?  Are you MAD?").
	// Actionable from resting, sitting, or standing out of combat.
	{
		Command:          "sleep",
		Description:      "go to sleep",
		Target:           options.TargetNone,
		RequiredPostures: []string{"resting", "sitting", "standing"},
		Combat:           options.CombatForbidden,
	},

	// Stand: learned from "help stand" (WAKE SLEEPING REST SIT STAND,
	// commands.hlp) and handler refusals ("You are already standing.", "Do you
	// not consider fighting as standing?"). Allowed during combat when knocked
	// to sitting so a bashed/tripped character can get back on their feet.
	{
		Command:          "stand",
		Description:      "stand up",
		Target:           options.TargetNone,
		RequiredPostures: []string{"resting", "sitting"},
		Combat:           options.CombatAllowed,
	},

	// Wake: learned from "help wake" (WAKE SLEEPING REST SIT STAND, commands.hlp)
	// and handler refusal ("You are already awake..."). Actionable when sleeping.
	{
		Command:          "wake",
		Description:      "wake up",
		Target:           options.TargetNone,
		RequiredPostures: []string{"sleeping"},
		Combat:           options.CombatAllowed,
	},

	// Score: learned from "help score" (SCORE, commands.hlp); POS_DEAD minimum
	// (legal in every posture, in or out of combat).
	{
		Command:     "score",
		Description: "check score",
		Target:      options.TargetNone,
		Combat:      options.CombatAllowed,
	},

	// Inventory: learned from "help inventory" (INVENTORY, commands.hlp);
	// POS_DEAD minimum (legal in every posture, in or out of combat).
	{
		Command:     "inventory",
		Description: "check inventory",
		Target:      options.TargetNone,
		Combat:      options.CombatAllowed,
	},

	// Equipment: learned from "help equipment" (EQUIPMENT, commands.hlp);
	// POS_SLEEPING or above, allowed in or out of combat.
	{
		Command:          "equipment",
		Description:      "check equipment",
		Target:           options.TargetNone,
		RequiredPostures: posSleepingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Exits: learned from "help exits" (EXITS, commands.hlp); POS_RESTING or
	// above, allowed in or out of combat.
	{
		Command:          "exits",
		Description:      "check exits",
		Target:           options.TargetNone,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// List: learned from "help list" (LIST, commands.hlp); POS_STANDING and out
	// of combat. Legal anywhere (outside a shop the game replies "Sorry, but you
	// cannot do that here!"); rooms are never tagged as shops.
	{
		Command:          "list",
		Description:      "list shop wares",
		Target:           options.TargetNone,
		RequiredPostures: posStanding,
		Combat:           options.CombatForbidden,
	},

	// Practice: learned from "help practice" (PRACTICE PRACTICE TRAIN,
	// commands.hlp); bare practice lists skills anywhere at POS_RESTING or above.
	{
		Command:          "practice",
		Description:      "list skills",
		Target:           options.TargetNone,
		RequiredPostures: posRestingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// --- Learned combat skills from Char.Skills ---
	// Each requires the exact skill name from Char.Skills (only learned entries
	// are placed in Observation.Skills; "not learned" entries are excluded).

	// Kick: learned from "help kick" (KICK, commands.hlp) and "practice";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "kick",
		Description:      "kick",
		RequiredSkill:    "kick",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Bash: learned from "help bash" (BASH, commands.hlp) and "practice";
	// POS_FIGHTING or above, usable in or out of combat; spends 10 movement
	// points (refusal: "You haven't the energy!").
	{
		Command:          "bash",
		Description:      "bash",
		RequiredSkill:    "bash",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		MinResources:     map[string]int{"mv": 10},
		Attack:           true,
	},

	// Backstab: learned from "help backstab" (BACKSTAB, commands.hlp) and
	// "practice"; POS_STANDING and out of combat (cannot backstab while fighting).
	{
		Command:          "backstab",
		Description:      "backstab",
		RequiredSkill:    "backstab",
		Target:           options.TargetCreature,
		RequiredPostures: posStanding,
		Combat:           options.CombatForbidden,
		Attack:           true,
	},

	// Trip: learned from "help trip" (TRIP, commands.hlp) and "practice";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "trip",
		Description:      "trip",
		RequiredSkill:    "trip",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Headbutt: learned from "help headbutt" (HEADBUTT, commands.hlp) and
	// "practice"; POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "headbutt",
		Description:      "headbutt",
		RequiredSkill:    "headbutt",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Circle: learned from "help circle" (CIRCLE, commands.hlp) and "practice";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "circle",
		Description:      "circle",
		RequiredSkill:    "circle",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Charge: learned from "help charge" (CHARGE, commands.hlp) and "practice";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "charge",
		Description:      "charge",
		RequiredSkill:    "charge",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Bearhug: learned from "help bearhug" (BEARHUG, commands.hlp) and "practice";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "bearhug",
		Description:      "bearhug",
		RequiredSkill:    "bearhug",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Slug: learned from "help slug" (SLUG, commands.hlp) and "practice";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "slug",
		Description:      "slug",
		RequiredSkill:    "slug",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Cutthroat: learned from "help cutthroat" (CUTTHROAT, commands.hlp) and
	// "practice"; POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "cutthroat",
		Description:      "cutthroat",
		RequiredSkill:    "cutthroat",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Groinrip: learned from "help groinrip" (GROINRIP, commands.hlp) and
	// "practice"; POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "groinrip",
		Description:      "groinrip",
		RequiredSkill:    "groinrip",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Disembowel: learned from "help disembowel" (DISEMBOWEL, commands.hlp) and
	// "practice"; POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "disembowel",
		Description:      "disembowel",
		RequiredSkill:    "disembowel",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Neckbreak: learned from "help neckbreak" (NECKBREAK, commands.hlp) and
	// "practice"; POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "neckbreak",
		Description:      "neckbreak",
		RequiredSkill:    "neckbreak",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Strike: learned from "practice" ("strike of revenge") and "commands";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "strike",
		Description:      "strike",
		RequiredSkill:    "strike of revenge",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Serpent kick: learned from "practice" ("serpent kick") and "commands";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "serpent",
		Description:      "serpent kick",
		RequiredSkill:    "serpent kick",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Dragon kick: learned from "practice" ("dragon kick") and "commands";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "dragon",
		Description:      "dragon kick",
		RequiredSkill:    "dragon kick",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Tiger punch: learned from "practice" ("tiger punch") and "commands";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "tiger",
		Description:      "tiger punch",
		RequiredSkill:    "tiger punch",
		Target:           options.TargetCreature,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           true,
	},

	// Ambush: learned from "help ambush" (AMBUSH, commands.hlp) and "practice";
	// POS_STANDING and out of combat.
	{
		Command:          "ambush",
		Description:      "ambush",
		RequiredSkill:    "ambush",
		Target:           options.TargetCreature,
		RequiredPostures: posStanding,
		Combat:           options.CombatForbidden,
		Attack:           true,
	},

	// Subdue: learned from "help subdue" (SUBDUE, commands.hlp) and "practice";
	// POS_STANDING and out of combat (handler refuses while fighting).
	{
		Command:          "subdue",
		Description:      "subdue",
		RequiredSkill:    "subdue",
		Target:           options.TargetCreature,
		RequiredPostures: posStanding,
		Combat:           options.CombatForbidden,
		Attack:           true,
	},

	// Sleeper: learned from "help sleeper" (SLEEPER, commands.hlp) and "practice";
	// POS_STANDING and out of combat (handler refuses while fighting).
	{
		Command:          "sleeper",
		Description:      "sleeper hold",
		RequiredSkill:    "sleeper",
		Target:           options.TargetCreature,
		RequiredPostures: posStanding,
		Combat:           options.CombatForbidden,
		Attack:           true,
	},

	// Disarm: learned from "help disarm" (DISARM, commands.hlp) and "practice";
	// POS_FIGHTING or above, in combat only (requires an active fighting target).
	{
		Command:          "disarm",
		Description:      "disarm opponent",
		RequiredSkill:    "disarm",
		Target:           options.TargetNone,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatOnly,
		Attack:           true,
	},

	// Berserk: learned from "help berserk" (BERSERK, commands.hlp) and "practice";
	// POS_FIGHTING or above, usable in or out of combat.
	{
		Command:          "berserk",
		Description:      "go berserk",
		RequiredSkill:    "berserk",
		Target:           options.TargetNone,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
	},

	// Parry: learned from "practice" ("parry") and refusal ("But you aren't
	// fighting anyone!"); POS_DEAD command gate, in combat only.
	{
		Command:       "parry",
		Description:   "parry attacks",
		RequiredSkill: "parry",
		Target:        options.TargetNone,
		Combat:        options.CombatOnly,
	},

	// Retreat: learned from "help retreat" (RETREAT, commands.hlp) and "practice";
	// POS_FIGHTING or above, in combat only (refusal: "Retreat from what? You
	// aren't fighting!").
	{
		Command:          "retreat",
		Description:      "retreat from combat",
		RequiredSkill:    "retreat",
		Target:           options.TargetNone,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatOnly,
	},

	// Escape: learned from "practice" ("escape of the mongoose") and "help wimpy";
	// POS_FIGHTING or above, in combat only (refusal: "Escape from what? You
	// aren't fighting!").
	{
		Command:          "escape",
		Description:      "escape from combat",
		RequiredSkill:    "escape of the mongoose",
		Target:           options.TargetNone,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatOnly,
	},

	// Rescue: learned from "help rescue" (RESCUE, commands.hlp) and "practice";
	// POS_FIGHTING or above, targets a visible player in the room (not an attack).
	{
		Command:          "rescue",
		Description:      "rescue",
		RequiredSkill:    "rescue",
		Target:           options.TargetPlayer,
		RequiredPostures: posFightingOrAbove,
		Combat:           options.CombatAllowed,
		Attack:           false,
	},
}

// Grammar returns a copy of the base Dark Pawns command grammar.
// Dynamic door verbs ("open <name> <direction>", "close <name> <direction>")
// are added per snapshot by doorVerbs because internal/options has no
// TargetDoor kind today.
func Grammar() options.Grammar {
	return options.Grammar{
		Verbs: slices.Clone(baseVerbs),
	}
}

// maxRecallLevel is the last level at which the game lets a character recall.
const maxRecallLevel = 5

// CanRecall reports whether a character of this level may use recall, which
// takes a new player back to the temple. An unknown level is 0.
func CanRecall(level int) bool { return level >= 1 && level <= maxRecallLevel }

// recallVerb is learned from "help newbie" ("If you get lost, use the RECALL
// command to put you back in the temple") and "help recall". The game refuses
// it in a fight, and above level 5 ("This command is not available for someone
// of your experience!").
var recallVerb = options.Verb{
	Command:          "recall",
	Description:      "recall to the temple",
	Target:           options.TargetNone,
	RequiredPostures: posRestingOrAbove,
	Combat:           options.CombatForbidden,
}

// lookVerbs offers a look in each of the six directions, from "help look"
// ("look <direction>"). The game hides closed doors from the exit list and
// names them to a player who looks that way. All six are always offered, so
// the menu itself never hints at a door. The game refuses this in a fight
// ("You're a little busy right now!").
func lookVerbs() []options.Verb {
	out := make([]options.Verb, 0, len(canonicalShortDirs))
	for _, d := range canonicalShortDirs {
		cmd := "look " + shortToFullDir[d]
		out = append(out, options.Verb{
			Command:          cmd,
			Description:      cmd,
			Target:           options.TargetNone,
			RequiredPostures: posRestingOrAbove,
			Combat:           options.CombatForbidden,
		})
	}
	return out
}

// doorVerbs synthesizes TargetNone verbs for doors the game explicitly showed
// in the current room.
//
// Open and close are learned from "help open" (OPEN CLOSE LOCK UNLOCK,
// commands.hlp: "Usage: open | close | lock | unlock <door> [direction]");
// Dark Pawns enforces POS_SITTING minimum and allows them in or out of combat.
//
// Closed doors get "open <name> <direction>" and open doors get
// "close <name> <direction>". Locked doors and doors with an unsafe name emit
// nothing.
func doorVerbs(doors options.Observed[[]Door]) []options.Verb {
	if !doors.Known || len(doors.Value) == 0 {
		return nil
	}
	var out []options.Verb
	for _, d := range doors.Value {
		if d.Name == "" || d.Direction == "" {
			continue
		}
		switch d.State {
		case "closed":
			cmd := "open " + d.Name + " " + d.Direction
			out = append(out, options.Verb{
				Command:          cmd,
				Description:      cmd,
				Target:           options.TargetNone,
				RequiredPostures: posSittingOrAbove,
				Combat:           options.CombatAllowed,
				Source:           "door " + d.Direction + " " + d.State,
			})
		case "open":
			cmd := "close " + d.Name + " " + d.Direction
			out = append(out, options.Verb{
				Command:          cmd,
				Description:      cmd,
				Target:           options.TargetNone,
				RequiredPostures: posSittingOrAbove,
				Combat:           options.CombatAllowed,
				Source:           "door " + d.Direction + " " + d.State,
			})
		case "locked":
			// A locked door gets no open or close option.
		}
	}
	return out
}

// doorWord matches everyday words for something that opens. They are English,
// not a list of the game's doors.
var doorWord = regexp.MustCompile(`(?i)\b(door|gate|hatch|trapdoor|grate)\b`)

// lookedToward reports the direction of a completed "look <direction>" and
// what the game printed for it, up to the first blank line.
func lookedToward(command, text string) (dir, seen string, ok bool) {
	dir, ok = strings.CutPrefix(command, "look ")
	if !ok || !slices.ContainsFunc(canonicalShortDirs, func(d string) bool { return shortToFullDir[d] == dir }) {
		return "", "", false
	}
	_, after, ok := strings.Cut(strings.ReplaceAll(text, "\r", ""), "You look "+dir+"wards.\n")
	if !ok {
		return "", "", false
	}
	if strings.HasPrefix(after, "\n") {
		return dir, "", true
	}
	seen, _, _ = strings.Cut(after, "\n\n")
	return dir, seen, true
}

// listedExits reads the directions that the exits command printed. It takes
// nothing else from the text, such as the names of the rooms beyond.
func listedExits(command, text string) ([]string, bool) {
	if command != "exits" {
		return nil, false
	}
	const heading = "Obvious exits:\n"
	text = strings.ReplaceAll(text, "\r", "")
	_, list, ok := strings.Cut("\n"+text, "\n"+heading)
	if !ok {
		return nil, false
	}
	exits := []string{}
	for line := range strings.Lines(list) {
		label, _, ok := strings.Cut(line, " - ")
		dir := strings.ToLower(strings.TrimSpace(label))
		if !ok || !slices.ContainsFunc(canonicalShortDirs, func(d string) bool { return shortToFullDir[d] == dir }) {
			break
		}
		exits = append(exits, dir)
	}
	return exits, true
}

var oppositeDir = map[string]string{
	"north": "south", "south": "north", "east": "west", "west": "east", "up": "down", "down": "up",
}

// wayBack reports the direction opposite to a step that ended in the dark. A
// passage may not lead back the same way. The game then refuses, or leads
// somewhere else, as it would for any player.
func wayBack(command, text string) (string, bool) {
	back, ok := oppositeDir[command]
	if !ok || !strings.Contains("\n"+strings.ReplaceAll(text, "\r", ""), "\nIt is too dark here to see") {
		return "", false
	}
	return back, true
}

// readDoorVerbs offers to open a door that the last look described. Some exits
// print written text instead of "The door is closed.", and the game then sends
// no door event because the text does not give the state. A wrong reading
// costs one refused command. The offer lasts until the next command.
func readDoorVerbs(dir, seen string, obs options.Observation, doors options.Observed[[]Door]) []options.Verb {
	word := strings.ToLower(doorWord.FindString(seen))
	if word == "" || !obs.Exits.Known || slices.Contains(obs.Exits.Value, dir) ||
		slices.ContainsFunc(doors.Value, func(d Door) bool { return d.Direction == dir }) {
		return nil
	}
	cmd := "open " + word + " " + dir
	return []options.Verb{{
		Command:          cmd,
		Description:      cmd,
		Target:           options.TargetNone,
		RequiredPostures: posSittingOrAbove,
		Combat:           options.CombatAllowed,
		Source:           "look " + dir + " mentioned a " + word,
	}}
}
