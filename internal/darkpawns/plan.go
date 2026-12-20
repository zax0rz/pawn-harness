package darkpawns

import "errors"

// ErrandStop describes what to do while approaching and at a destination.
// Key identifies the task independently of its location. Here is current
// observation evidence, never a record of an earlier visit.
type ErrandStop struct {
	Key            string
	Here           bool
	Travel, Action Directive
}

// Directive is policy guidance. It cannot reserve a command or mark a task done.
type Directive struct {
	Phase       ErrandPhase
	Instruction string
}

// ErrandPlan lists tasks in order. A verified prefix is supplied by the caller
// from receipts, independently of the model, on every decision.
type ErrandPlan []ErrandStop

// Next returns the first unfinished task's instruction. The boolean means
// that a task remains. Invalid plans and skipped receipts fail closed.
func (plan ErrandPlan) Next(verified []string) (Directive, bool, error) {
	if len(plan) == 0 || len(verified) > len(plan) {
		return Directive{}, false, errors.New("invalid errand length")
	}
	seen := make(map[string]bool, len(plan))
	for i, s := range plan {
		if s.Key == "" || seen[s.Key] || s.Travel.Phase == "" || s.Action.Phase == "" || s.Travel.Instruction == "" || s.Action.Instruction == "" {
			return Directive{}, false, errors.New("invalid errand stop")
		}
		seen[s.Key] = true
		if i < len(verified) && verified[i] != s.Key {
			return Directive{}, false, errors.New("out-of-order errand receipt")
		}
	}
	if len(verified) == len(plan) {
		return Directive{}, false, nil
	}
	return plan[len(verified)].directive(), true, nil
}

func (s ErrandStop) directive() Directive {
	if s.Here {
		return s.Action
	}
	return s.Travel
}

const (
	SeekWater ErrandPhase = "SEEK_WATER"
	Refill    ErrandPhase = "REFILL"
)

// ProvisionTask reuses the bread errand with a refill between purchase and
// delivery. Drinking or visiting the fountain is not a refill receipt.
type ProvisionTask struct {
	BreadTask
	AtFountain     bool
	RefillVerified bool
}

func (t ProvisionTask) Directive() (Directive, error) {
	plan := ErrandPlan{
		breadStop(t.AtShop),
		{Key: "water", Here: t.AtFountain,
			Travel: Directive{SeekWater, "Carry the loaf to the fountain in current_leg. Follow the route if present. Choose a move toward the fountain."},
			Action: Directive{Refill, "Fill the empty water skin at the fountain so you can deliver water. Choose fill_skin."}},
		{Key: "delivery", Here: t.AtHome,
			Travel: Directive{ReturnHome, "Carry the loaf and full water skin home to current_leg. Use a return route if present, checking tentative directions against visible exits. Choose one offered move toward home."},
			Action: Directive{WaitForPlayer, "You are home with bread and water. Stay here and wait for the player. Choose wait."}},
	}
	var verified []string
	if t.PurchaseVerified {
		verified = append(verified, "bread")
	}
	if t.RefillVerified {
		verified = append(verified, "water")
	}
	next, _, err := plan.Next(verified)
	return next, err
}
