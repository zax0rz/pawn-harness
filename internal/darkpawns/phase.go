package darkpawns

// BreadPhase is a policy instruction, never authorization to send a command.
type BreadPhase string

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
	switch {
	case task.PurchaseVerified && task.AtHome:
		return WaitForPlayer, "You are home with the loaf. Stay here and wait for the player. Choose wait."
	case task.PurchaseVerified:
		return ReturnHome, "Carry the loaf back to the destination in current_leg. Use a return route if present, checking tentative directions against visible exits. Choose one offered move toward home."
	case task.AtShop:
		return Purchase, "You are at the bakery. List the stock, then buy one loaf of bread at the listed price. Choose one offered action."
	default:
		return Explore, "Find the bakery in current_leg. Explore untried exits and avoid loops. Choose one offered move."
	}
}
