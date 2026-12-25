package mission

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Choice is what the character had to pick from at one step. Odds is nil when
// the policy reports none.
type Choice struct {
	Options []string           `json:"options"`
	Odds    map[string]float64 `json:"odds,omitempty"`
	Model   string             `json:"model,omitempty"`
}

type choiceKey struct{}

// ReportOdds lets a policy say how it weighed the options it was offered. The
// store keeps this beside the step for the owner to look at. It changes nothing
// about what happens, and outside a step it does nothing.
func ReportOdds(ctx context.Context, model string, odds map[string]float64) {
	if c, ok := ctx.Value(choiceKey{}).(*Choice); ok {
		c.Model, c.Odds = model, odds
	}
}

func saveChoice(ctx context.Context, conn *sql.Conn, id string, seq int64, c *Choice) error {
	if c == nil {
		return nil
	}
	raw, err := marshalJSON(c)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO mission_choices(mission_id, seq, choice_json) VALUES (?, ?, ?);`, id, seq, raw)
	return err
}

// Choices returns the options and odds behind each proposed event, by its seq.
func (s *Store) Choices(ctx context.Context, id string) (map[int64]Choice, error) {
	if err := validateID(id); err != nil {
		return nil, err
	}
	out := map[int64]Choice{}
	err := s.read(ctx, func(conn *sql.Conn) error {
		clear(out)
		rows, err := conn.QueryContext(ctx, `SELECT seq, choice_json FROM mission_choices WHERE mission_id = ?;`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var seq int64
			var raw string
			if err := rows.Scan(&seq, &raw); err != nil {
				return err
			}
			var c Choice
			if err := json.Unmarshal([]byte(raw), &c); err != nil {
				return err
			}
			out[seq] = c
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// LatestAt returns the id of the character's last mission started by at.
func (s *Store) LatestAt(ctx context.Context, scope Scope, at time.Time) (string, error) {
	var id string
	err := s.read(ctx, func(conn *sql.Conn) error {
		err := conn.QueryRowContext(ctx,
			`SELECT id FROM missions WHERE world = ? AND character = ? AND julianday(created_at) <= julianday(?)
			 ORDER BY julianday(created_at) DESC, rowid DESC LIMIT 1;`, scope.World, scope.Character, formatTime(at)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return id, err
}
