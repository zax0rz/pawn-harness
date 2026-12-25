package mission

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxGoalRunes bounds a goal in the supervisor's own words.
const MaxGoalRunes = 200

// CleanGoal returns the goal as it is stored: one of the two bread and water
// errands, or a sentence in the supervisor's own words. One word is refused, so
// a mistyped errand name is an error and not a goal nobody meant.
func CleanGoal(goal string) (string, error) {
	if goal == GoalWaterBread || goal == GoalBreadWater {
		return goal, nil
	}
	goal = strings.Join(strings.Fields(sanitizeText(goal, 0)), " ")
	if !strings.Contains(goal, " ") || utf8.RuneCountInString(goal) > MaxGoalRunes {
		return "", Invalid(fmt.Sprintf("goal must be water-bread, bread-water, or 2 or more words of your own, at most %d characters", MaxGoalRunes))
	}
	return goal, nil
}

// OwnWords reports a goal the store cannot verify. Its supervisor decides when
// it is done.
func OwnWords(goal string) bool {
	return goal != "" && goal != GoalWaterBread && goal != GoalBreadWater
}
