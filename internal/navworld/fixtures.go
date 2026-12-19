package navworld

// Room ids of Town. Exported so tests can name targets without copying strings.
const (
	HomeID            = "r1"
	LaneID            = "r2"
	CrossroadsID      = "r3"
	BridgeID          = "r4"
	SquareID          = "r5"
	ClockTowerID      = "r6"
	FishMarketID      = "r7"
	OrchardID         = "r8"
	DecoyClockTowerID = "r9"
	HarbourID         = "r10"
)

// Room names of Town shared by more than one room or used as a target.
const (
	HomeName       = "Cottage"
	ClockTowerName = "Clock Tower"
	FishMarketName = "Fish Market"
)

// Town is a small synthetic town that is safe to publish: every name is
// generic and nothing refers to a real game.
//
//	                         ┌───────────────┐
//	                         │ r6 Clock Tower│
//	                         └───────┬───────┘
//	                                 │ north / south
//	┌────────────────────┐  east / west ┌──────────┐
//	│ r9 "Clock Tower"   ├──────────────┤ r4 Bridge│
//	│      (decoy)       │              └────┬─────┘
//	└────────────────────┘                    │ north / south
//	  ┌──────────┐   east / west   ┌───────────────┐   east / west   ┌──────────┐   east / west   ┌────────────────┐   east / west   ┌─────────────┐
//	  │r8 Orchard├──────────────────┤ r3 Crossroads ├──────────────────┤ r5 Square├──────────────────┤ r7 Fish Market ├──────────────────┤ r10 Harbour │
//	  └──────────┘                  └───────┬───────┘                  └──────────┘                  └────────────────┘                  └─────────────┘
//	                                        │ north / south
//	                                  ┌─────┴──────┐
//	                                  │  r2 Lane   │
//	                                  └─────┬──────┘
//	                                        │ north / south
//	                                  ┌─────┴──────┐
//	                                  │ r1 Cottage │ start
//	                                  └────────────┘
//
// The character starts at the Cottage. The real Clock Tower is four moves
// north through Lane, Crossroads and Bridge; the Fish Market is four moves
// away through Lane, Crossroads and Square, and four from the Clock Tower.
// Orchard and Harbour are dead ends. r9 is a decoy: also named "Clock Tower",
// with a different id, one wrong turn (east instead of north) off the Bridge
// on the route to the real one. Every edge has its reverse.
//
// Exit order follows declaration order. Two choices matter for a name-matching
// policy and are marked below; see TestSeekerCompletesTownItinerary.
func Town() Spec {
	return Spec{
		Start: HomeID,
		Rooms: []Room{
			{ID: HomeID, Name: HomeName},
			{ID: LaneID, Name: "Lane"},
			{ID: CrossroadsID, Name: "Crossroads"},
			{ID: BridgeID, Name: "Bridge"},
			{ID: SquareID, Name: "Square"},
			{ID: ClockTowerID, Name: ClockTowerName},
			{ID: FishMarketID, Name: FishMarketName},
			{ID: OrchardID, Name: "Orchard"},
			{ID: DecoyClockTowerID, Name: ClockTowerName},
			{ID: HarbourID, Name: "Harbour"},
		},
		Edges: []Edge{
			{From: HomeID, Dir: "north", To: LaneID},

			{From: LaneID, Dir: "north", To: CrossroadsID},
			{From: LaneID, Dir: "south", To: HomeID},

			// Lane is listed before Square: a walk home from the Fish Market
			// reaches the Crossroads from the Square and takes the first exit
			// that does not reverse its last move. With Lane first that is the
			// way home; with Lane last it would be the Bridge, and the walk
			// would circle the north side of town.
			{From: CrossroadsID, Dir: "north", To: BridgeID},
			{From: CrossroadsID, Dir: "south", To: LaneID},
			{From: CrossroadsID, Dir: "east", To: SquareID},
			{From: CrossroadsID, Dir: "west", To: OrchardID},

			// The real Clock Tower is listed before the decoy, so a policy
			// that takes the first exit with a matching name reaches the real
			// one. The decoy stays one wrong turn from the route.
			{From: BridgeID, Dir: "north", To: ClockTowerID},
			{From: BridgeID, Dir: "east", To: DecoyClockTowerID},
			{From: BridgeID, Dir: "south", To: CrossroadsID},

			{From: SquareID, Dir: "east", To: FishMarketID},
			{From: SquareID, Dir: "west", To: CrossroadsID},

			{From: ClockTowerID, Dir: "south", To: BridgeID},

			{From: FishMarketID, Dir: "east", To: HarbourID},
			{From: FishMarketID, Dir: "west", To: SquareID},

			{From: OrchardID, Dir: "east", To: CrossroadsID},

			{From: DecoyClockTowerID, Dir: "west", To: BridgeID},

			{From: HarbourID, Dir: "west", To: FishMarketID},
		},
	}
}
