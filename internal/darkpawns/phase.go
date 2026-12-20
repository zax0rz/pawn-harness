package darkpawns

// ErrandPhase identifies the current policy instruction.
type ErrandPhase string

// BreadPhase preserves the bread-only API.
type BreadPhase = ErrandPhase

const (
	Explore       BreadPhase = "EXPLORE"
	Purchase      BreadPhase = "PURCHASE"
	ReturnHome    BreadPhase = "RETURN"
	WaitForPlayer BreadPhase = "WAIT"
)

// BreadTask is recomputed on each fresh observation. AtShop and AtHome
// describe the current location, not milestones reached earlier. A request
// to buy is not evidence of purchase. Stop on uncertain receipts upstream.
type BreadTask struct {
	AtShop           bool
	AtHome           bool
	PurchaseVerified bool
}

// Directive supplies only the current task. The caller retains the complete
// menu and independently verifies purchase, arrival and waiting.
func (task BreadTask) Directive() (BreadPhase, string) {
	stop := breadStop(task.AtShop)
	if task.PurchaseVerified {
		stop = ErrandStop{Key: "delivery", Here: task.AtHome,
			Travel: Directive{ReturnHome, "Carry the loaf back to the destination in current_leg. Use a return route if present, checking tentative directions against visible exits. Choose one offered move toward home."},
			Action: Directive{WaitForPlayer, "You are home with the loaf. Stay here and wait for the player. Choose wait."}}
	}
	next := stop.directive()
	return next.Phase, next.Instruction
}

func breadStop(here bool) ErrandStop {
	return ErrandStop{Key: "bread", Here: here,
		Travel: Directive{Explore, "Find the bakery in current_leg. Explore untried exits and avoid loops. Choose one offered move."},
		Action: Directive{Purchase, "You are at the bakery. List the stock, then buy one loaf of bread at the listed price. Choose one offered action."}}
}
