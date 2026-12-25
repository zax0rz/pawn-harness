package mission

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"
)

// helpQuestion states what a supervisor needs to answer. The decision model
// only picks options, so the question is built from the mission's own record.
// Room and exit names are game text.
func helpQuestion(row *missionRow) string {
	p := row.Progress
	water, bread := "fill the water skin", "buy one loaf of bread"
	first, second := water, bread
	firstDone, secondDone := p.WaterAt != 0, p.BreadAt != 0
	if row.Spec.Goal == GoalBreadWater {
		first, second, firstDone, secondDone = bread, water, secondDone, firstDone
	}
	task := "return to the start and finish"
	switch {
	case !firstDone:
		task = first
	case !secondDone:
		task = second
	}
	if OwnWords(row.Spec.Goal) {
		task = row.Spec.Goal
	}
	return questionAbout(row, "Stuck trying to "+strings.TrimRight(task, ".")+".")
}

// doneQuestion asks whether a goal in the supervisor's own words is reached.
func doneQuestion(row *missionRow) string {
	return questionAbout(row, "I think this is done: "+strings.TrimRight(row.Spec.Goal, ".")+".")
}

// notYet records in the history that a claim to be done was not accepted.
func notYet(row *missionRow) {
	n, h := len(row.Progress.Help), len(row.History)
	if n > 0 && row.Progress.Help[n-1].Done && h > 0 && row.History[h-1] == OptFinish {
		settleHistory(row, OptFinish, OptFinish+" (your guide says not yet)")
	}
}

func questionAbout(row *missionRow, lead string) string {
	o := *row.Current
	exits := make([]string, 0, len(o.Exits))
	for _, e := range o.Exits {
		exits = append(exits, e.Direction)
	}
	if len(exits) == 0 {
		exits = append(exits, "none seen")
	}
	loaves := "no bread"
	if o.Bread > 0 {
		loaves = fmt.Sprintf("%d bread", o.Bread)
	}
	q := fmt.Sprintf("%s In: %s. Exits: %s. Carrying: %d coins, %s, water skin %s.",
		lead, sanitizeText(o.Room, 80), strings.Join(exits, ", "), o.Gold, loaves, o.Skin)
	// The game often says why, and only the character heard it.
	if n := len(row.History); n > 0 && strings.HasSuffix(row.History[n-1], noMovement) && o.Reply != "" {
		q += fmt.Sprintf(" The game said: \"%s\"", sanitizeText(strings.ReplaceAll(o.Reply, `"`, "'"), helpReplyRunes))
	}
	if recent := tail(row.History, helpRecentCount); len(recent) > 0 {
		q += " Last tried: " + strings.Join(recent, "; ") + "."
	}
	return sanitizeText(q, maxQuestionRunes)
}

// Answer gives the waiting character its supervisor's reply and resumes the
// mission. Repeating the last answer changes nothing. It never acts in the
// world.
func (s *Store) Answer(ctx context.Context, id, text string) (Status, error) {
	if err := validateID(id); err != nil {
		return Status{}, err
	}
	text = sanitizeText(text, 0)
	if text == "" || utf8.RuneCountInString(text) > MaxAnswerRunes {
		return Status{}, Invalid(fmt.Sprintf("answer must be 1 to %d characters", MaxAnswerRunes))
	}
	var status Status
	err := s.write(ctx, func(conn *sql.Conn) error {
		row, err := loadMission(ctx, conn, id)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrNotFound
		}
		status = row.status()
		n := len(row.Progress.Help)
		if !status.NeedsHelp() || n == 0 {
			if row.State == StateActive && n > 0 && row.Progress.Help[n-1].Answer == text {
				return nil
			}
			return newError(CodeConflict, ErrNoQuestion.Message, ErrNoQuestion)
		}
		now := s.now()
		events := []Event{{Kind: KindControl, Action: ActionAnswer, Reason: text, Step: row.Steps}}
		row.Progress.Help[n-1].Answer = text
		notYet(row)
		row.State, row.Reason = StateActive, ""
		if now.After(row.Spec.Deadline) {
			events = append(events, exhaust(row, "deadline")...)
		}
		row.Revision++
		if err := saveMission(ctx, conn, row, now); err != nil {
			return err
		}
		if err := appendEvents(ctx, conn, row, events, now); err != nil {
			return err
		}
		status = row.status()
		return nil
	})
	if err != nil {
		return Status{}, err
	}
	return status, nil
}

// Confirm completes a mission whose character says its goal is reached. Only
// the supervisor can: the store cannot check a goal in someone's own words.
func (s *Store) Confirm(ctx context.Context, id string) (Status, error) {
	if err := validateID(id); err != nil {
		return Status{}, err
	}
	var status Status
	err := s.write(ctx, func(conn *sql.Conn) error {
		row, err := loadMission(ctx, conn, id)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrNotFound
		}
		status = row.status()
		if row.State == StateCompleted && OwnWords(row.Spec.Goal) {
			return nil
		}
		if !status.SaysDone() {
			return newError(CodeConflict, ErrNoQuestion.Message, ErrNoQuestion)
		}
		now := s.now()
		row.State, row.Reason = StateCompleted, StateCompleted
		row.Revision++
		if err := saveMission(ctx, conn, row, now); err != nil {
			return err
		}
		if err := appendEvents(ctx, conn, row, []Event{
			{Kind: KindControl, Action: ActionConfirm, Reason: "the supervisor agrees", Step: row.Steps},
			{Kind: KindTerminal, Action: OptFinish, Reason: StateCompleted, Step: row.Steps},
		}, now); err != nil {
			return err
		}
		status = row.status()
		return nil
	})
	if err != nil {
		return Status{}, err
	}
	return status, nil
}
