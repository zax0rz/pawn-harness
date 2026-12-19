package navworld_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/navworld"
)

func mustObserve(t *testing.T, w *navworld.World) harness.NavObservation {
	t.Helper()
	obs, err := w.Observe(context.Background())
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	return obs
}

func mustSend(t *testing.T, w *navworld.World, command string) {
	t.Helper()
	if err := w.Send(context.Background(), command); err != nil {
		t.Fatalf("Send(%q): %v", command, err)
	}
}

func roomIndex(spec navworld.Spec) map[string]navworld.Room {
	rooms := make(map[string]navworld.Room, len(spec.Rooms))
	for _, r := range spec.Rooms {
		rooms[r.ID] = r
	}
	return rooms
}

// adjacency returns exits per room in declaration order: from -> dir -> to.
func adjacency(spec navworld.Spec) map[string][]navworld.Edge {
	exits := make(map[string][]navworld.Edge, len(spec.Rooms))
	for _, e := range spec.Edges {
		exits[e.From] = append(exits[e.From], e)
	}
	return exits
}

// distances is a BFS over directed edges from start.
func distances(spec navworld.Spec, start string) map[string]int {
	exits := adjacency(spec)
	dist := map[string]int{start: 0}
	queue := []string{start}
	for len(queue) > 0 {
		here := queue[0]
		queue = queue[1:]
		for _, e := range exits[here] {
			if _, seen := dist[e.To]; !seen {
				dist[e.To] = dist[here] + 1
				queue = append(queue, e.To)
			}
		}
	}
	return dist
}

func exitList(obs harness.NavObservation) []string {
	out := make([]string, 0, len(obs.Exits))
	for _, e := range obs.Exits {
		out = append(out, e.Direction+"→"+e.Name)
	}
	return out
}

func TestObserveSeqMonotonicAndExitOrder(t *testing.T) {
	w := navworld.New(navworld.Town())
	var seqs []uint64
	for i := 1; i <= 3; i++ {
		obs := mustObserve(t, w)
		seqs = append(seqs, obs.Seq)
		if obs.Seq != uint64(i) {
			t.Fatalf("Observe #%d Seq = %d, want %d", i, obs.Seq, i)
		}
		if obs.RoomID != navworld.HomeID || obs.RoomName != navworld.HomeName {
			t.Fatalf("Observe #%d room = %q/%q, want %q/%q", i, obs.RoomID, obs.RoomName, navworld.HomeID, navworld.HomeName)
		}
		if want := []string{"north→Lane"}; !reflect.DeepEqual(exitList(obs), want) {
			t.Fatalf("Cottage exits = %v, want %v", exitList(obs), want)
		}
	}
	if got := w.ObserveCount(); got != 3 {
		t.Fatalf("ObserveCount = %d, want 3", got)
	}
	if got := w.Position(); got != navworld.HomeID {
		t.Fatalf("Position = %q, want %q", got, navworld.HomeID)
	}

	// Exits follow declaration order, with the destination name on each.
	mustSend(t, w, "move north")
	mustSend(t, w, "move north")
	obs := mustObserve(t, w)
	if obs.Seq != 4 || obs.RoomID != navworld.CrossroadsID {
		t.Fatalf("after two moves observation = seq %d room %q, want 4 %q", obs.Seq, obs.RoomID, navworld.CrossroadsID)
	}
	want := []string{"north→Bridge", "south→Lane", "east→Square", "west→Orchard"}
	if !reflect.DeepEqual(exitList(obs), want) {
		t.Fatalf("Crossroads exits = %v, want %v", exitList(obs), want)
	}
}

func TestSendMovesAndRecords(t *testing.T) {
	w := navworld.New(navworld.Town())
	mustObserve(t, w)
	mustSend(t, w, "move north")
	if got := w.Position(); got != navworld.LaneID {
		t.Fatalf("Position after move north = %q, want %q", got, navworld.LaneID)
	}
	obs := mustObserve(t, w)
	if obs.Seq != 2 || obs.RoomID != navworld.LaneID || obs.RoomName != "Lane" {
		t.Fatalf("observation after move = %+v", obs)
	}
	want := []string{"north→Crossroads", "south→Cottage"}
	if !reflect.DeepEqual(exitList(obs), want) {
		t.Fatalf("Lane exits = %v, want %v", exitList(obs), want)
	}
	if got := w.Commands(); !reflect.DeepEqual(got, []string{"move north"}) {
		t.Fatalf("Commands = %v, want [move north]", got)
	}
	if got := w.Observations(); len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
		t.Fatalf("Observations = %+v, want two entries with Seq 1 and 2", got)
	}
}

func TestSendUnknownDirectionDoesNotMove(t *testing.T) {
	w := navworld.New(navworld.Town())
	before := mustObserve(t, w)
	// The Cottage has only a north exit.
	if err := w.Send(context.Background(), "move west"); err != nil {
		t.Fatalf("Send(move west) error = %v, want nil (\"you can't go that way\")", err)
	}
	if got := w.Position(); got != navworld.HomeID {
		t.Fatalf("Position after unknown direction = %q, want %q", got, navworld.HomeID)
	}
	after := mustObserve(t, w)
	if after.Seq != before.Seq+1 || after.RoomID != before.RoomID || !reflect.DeepEqual(after.Exits, before.Exits) {
		t.Fatalf("observation after refused move = %+v, want same room with Seq %d", after, before.Seq+1)
	}
	if got := w.Commands(); !reflect.DeepEqual(got, []string{"move west"}) {
		t.Fatalf("Commands = %v, want the refused command to be recorded", got)
	}
	if got := w.PendingFaults(); len(got) != 0 {
		t.Fatalf("PendingFaults = %v, want none", got)
	}
}

func TestSendMalformedRecordsAndErrors(t *testing.T) {
	commands := []string{"", "move", "move ", " north", "north", "go north", "MOVE north", "Move north", "move  north", "move north ", "move\tnorth", "look"}
	for _, command := range commands {
		w := navworld.New(navworld.Town())
		mustObserve(t, w)
		w.InjectSendErrorNoMove()
		err := w.Send(context.Background(), command)
		if !errors.Is(err, navworld.ErrMalformedCommand) {
			t.Fatalf("Send(%q) error = %v, want ErrMalformedCommand", command, err)
		}
		if got := w.Position(); got != navworld.HomeID {
			t.Fatalf("Send(%q): Position = %q, want unchanged %q", command, got, navworld.HomeID)
		}
		if got := w.Commands(); !reflect.DeepEqual(got, []string{command}) {
			t.Fatalf("Send(%q): Commands = %q, want the malformed command recorded", command, got)
		}
		// A malformed command never reaches the game, so it must not consume
		// the fault queued for the next real Send.
		if got := w.PendingFaults(); !reflect.DeepEqual(got, []navworld.Fault{navworld.FaultSendErrorNoMove}) {
			t.Fatalf("Send(%q): PendingFaults = %v, want the send fault still queued", command, got)
		}
		if got := w.ObserveCount(); got != 1 {
			t.Fatalf("ObserveCount = %d, want 1", got)
		}
	}
}

func TestStaleFaultRepeatsPreviousObservation(t *testing.T) {
	w := navworld.New(navworld.Town())
	first := mustObserve(t, w)
	mustSend(t, w, "move north")
	w.InjectStaleNext()
	stale := mustObserve(t, w)
	if !reflect.DeepEqual(stale, first) {
		t.Fatalf("stale observation = %+v, want the previous one unchanged: %+v", stale, first)
	}
	if stale.Seq != 1 {
		t.Fatalf("stale Seq = %d, want 1 (same as the previous observation)", stale.Seq)
	}
	if got := w.Position(); got != navworld.LaneID {
		t.Fatalf("Position = %q, want %q: the character did move, only the reply is stale", got, navworld.LaneID)
	}
	fresh := mustObserve(t, w)
	if fresh.Seq != 2 || fresh.RoomID != navworld.LaneID {
		t.Fatalf("fresh observation after stale = seq %d room %q, want seq 2 room %q", fresh.Seq, fresh.RoomID, navworld.LaneID)
	}
	if got := w.ObserveCount(); got != 3 {
		t.Fatalf("ObserveCount = %d, want 3 (stale replies are counted)", got)
	}
	log := w.Observations()
	if len(log) != 3 || log[1].Seq != 1 || log[2].Seq != 2 {
		t.Fatalf("Observations seqs = %v, want [1 1 2]", []uint64{log[0].Seq, log[1].Seq, log[2].Seq})
	}
	if got := w.PendingFaults(); len(got) != 0 {
		t.Fatalf("PendingFaults after consumption = %v, want none", got)
	}

	t.Run("two stale replies queue up", func(t *testing.T) {
		w := navworld.New(navworld.Town())
		w.InjectStaleNext()
		w.InjectStaleNext()
		a := mustObserve(t, w)
		b := mustObserve(t, w)
		c := mustObserve(t, w)
		if a.Seq != 0 || b.Seq != 0 {
			t.Fatalf("stale seqs before any fresh observation = [%d %d], want [0 0]", a.Seq, b.Seq)
		}
		if a.RoomID != navworld.HomeID || b.RoomID != navworld.HomeID {
			t.Fatalf("stale observations before any fresh one should still describe the current room: %+v %+v", a, b)
		}
		if c.Seq != 1 {
			t.Fatalf("first fresh Seq = %d, want 1: stale replies must not advance the counter", c.Seq)
		}
	})
}

func TestFaultsQueuePerKind(t *testing.T) {
	w := navworld.New(navworld.Town())
	w.InjectStaleNext()
	w.InjectSendErrorNoMove()
	w.InjectStaleNext()
	want := []navworld.Fault{navworld.FaultStaleObserve, navworld.FaultSendErrorNoMove, navworld.FaultStaleObserve}
	if got := w.PendingFaults(); !reflect.DeepEqual(got, want) {
		t.Fatalf("PendingFaults = %v, want %v", got, want)
	}

	// The next Send fails even though a stale fault was queued after the send
	// fault: each fault applies to the next operation of its kind.
	// Both stale faults go to the next two Observes; the send fault queued
	// between them does not hold them up.
	for i := 0; i < 2; i++ {
		a := mustObserve(t, w) // stale: nothing fresh has been observed yet
		if a.Seq != 0 || a.RoomID != navworld.HomeID {
			t.Fatalf("stale reply #%d = seq %d room %q, want seq 0 at the start room", i+1, a.Seq, a.RoomID)
		}
	}
	fresh := mustObserve(t, w) // fresh: seq 1
	if fresh.Seq != 1 {
		t.Fatalf("first fresh Seq = %d, want 1: stale replies must not advance the counter", fresh.Seq)
	}
	err := w.Send(context.Background(), "move north")
	if !errors.Is(err, navworld.ErrSendFault) {
		t.Fatalf("Send error = %v, want ErrSendFault", err)
	}
	if got := w.Position(); got != navworld.HomeID {
		t.Fatalf("Position after send fault = %q, want %q", got, navworld.HomeID)
	}
	if c := mustObserve(t, w); c.Seq != 2 { // fresh
		t.Fatalf("Observe after the stale replies Seq = %d, want 2", c.Seq)
	}
	if got := w.PendingFaults(); len(got) != 0 {
		t.Fatalf("PendingFaults = %v, want none", got)
	}
	mustSend(t, w, "move north")
	if got := w.Position(); got != navworld.LaneID {
		t.Fatalf("Position after clean Send = %q, want %q", got, navworld.LaneID)
	}
	if got := w.ObserveCount(); got != 4 {
		t.Fatalf("ObserveCount = %d, want 4 (two stale, two fresh)", got)
	}
}

func TestSendFaults(t *testing.T) {
	t.Run("error after move", func(t *testing.T) {
		w := navworld.New(navworld.Town())
		mustObserve(t, w)
		w.InjectSendErrorAfterMove()
		err := w.Send(context.Background(), "move north")
		if !errors.Is(err, navworld.ErrSendFault) {
			t.Fatalf("Send error = %v, want ErrSendFault", err)
		}
		if got := w.Position(); got != navworld.LaneID {
			t.Fatalf("Position = %q, want %q: the effect happened", got, navworld.LaneID)
		}
		obs := mustObserve(t, w)
		if obs.Seq != 2 || obs.RoomID != navworld.LaneID {
			t.Fatalf("observation after lost reply = seq %d room %q, want 2 %q", obs.Seq, obs.RoomID, navworld.LaneID)
		}
		// Consumed once.
		mustSend(t, w, "move north")
		if got := w.Position(); got != navworld.CrossroadsID {
			t.Fatalf("Position after second Send = %q, want %q", got, navworld.CrossroadsID)
		}
		if got := w.Commands(); !reflect.DeepEqual(got, []string{"move north", "move north"}) {
			t.Fatalf("Commands = %v, want both sends including the failed one", got)
		}
	})

	t.Run("error without move", func(t *testing.T) {
		w := navworld.New(navworld.Town())
		w.InjectSendErrorNoMove()
		err := w.Send(context.Background(), "move north")
		if !errors.Is(err, navworld.ErrSendFault) {
			t.Fatalf("Send error = %v, want ErrSendFault", err)
		}
		if got := w.Position(); got != navworld.HomeID {
			t.Fatalf("Position = %q, want %q: no effect", got, navworld.HomeID)
		}
		if got := w.PendingFaults(); len(got) != 0 {
			t.Fatalf("PendingFaults = %v, want none", got)
		}
		mustSend(t, w, "move north")
		if got := w.Position(); got != navworld.LaneID {
			t.Fatalf("Position after clean Send = %q, want %q", got, navworld.LaneID)
		}
	})

	t.Run("error after move with unknown direction", func(t *testing.T) {
		w := navworld.New(navworld.Town())
		w.InjectSendErrorAfterMove()
		err := w.Send(context.Background(), "move west")
		if !errors.Is(err, navworld.ErrSendFault) {
			t.Fatalf("Send error = %v, want ErrSendFault", err)
		}
		if got := w.Position(); got != navworld.HomeID {
			t.Fatalf("Position = %q, want %q: there was no move to perform", got, navworld.HomeID)
		}
		if got := w.PendingFaults(); len(got) != 0 {
			t.Fatalf("PendingFaults = %v, want the fault consumed", got)
		}
	})
}

func TestHideNames(t *testing.T) {
	spec := navworld.Town()
	spec.HideNames = true
	w := navworld.New(spec)
	mustSend(t, w, "move north")
	mustSend(t, w, "move north")
	obs := mustObserve(t, w)
	if obs.RoomName != "Crossroads" {
		t.Fatalf("RoomName = %q, want the room's own name to stay visible", obs.RoomName)
	}
	if want := []string{"north→", "south→", "east→", "west→"}; !reflect.DeepEqual(exitList(obs), want) {
		t.Fatalf("exits with hidden names = %v, want %v", exitList(obs), want)
	}
}

func TestPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	w, err := navworld.Open(path, navworld.Town())
	if err != nil {
		t.Fatalf("Open (fresh): %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh Open must not write the state file yet, stat error = %v", err)
	}
	first := mustObserve(t, w) // seq 1 at Cottage
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("first Observe must create the state file: %v", err)
	} else if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("state file mode = %o, want 600", mode)
	}
	for _, command := range []string{"move north", "move north", "move west"} {
		mustSend(t, w, command) // Cottage → Lane → Crossroads → Orchard
	}
	if err := w.Send(context.Background(), "bogus"); !errors.Is(err, navworld.ErrMalformedCommand) {
		t.Fatalf("Send(bogus) error = %v, want ErrMalformedCommand", err)
	}
	w.InjectStaleNext()
	w.InjectSendErrorAfterMove()
	if got := w.PendingFaults(); len(got) != 2 {
		t.Fatalf("PendingFaults = %v, want two", got)
	}

	// A "restart": reopen from the same file.
	r, err := navworld.Open(path, navworld.Town())
	if err != nil {
		t.Fatalf("Open (reopen): %v", err)
	}
	if got := r.Position(); got != navworld.OrchardID {
		t.Fatalf("Position after reopen = %q, want %q", got, navworld.OrchardID)
	}
	if got := r.ObserveCount(); got != 1 {
		t.Fatalf("ObserveCount after reopen = %d, want 1", got)
	}
	if got := r.Commands(); !reflect.DeepEqual(got, []string{"move north", "move north", "move west", "bogus"}) {
		t.Fatalf("Commands after reopen = %q, want all four including the malformed one", got)
	}
	if got := r.PendingFaults(); !reflect.DeepEqual(got, []navworld.Fault{navworld.FaultStaleObserve, navworld.FaultSendErrorAfterMove}) {
		t.Fatalf("PendingFaults after reopen = %v, want stale then after-move", got)
	}

	// Pending faults still fire after the restart.
	stale := mustObserve(t, r)
	if !reflect.DeepEqual(stale, first) {
		t.Fatalf("stale observation after reopen = %+v, want the saved last observation %+v", stale, first)
	}
	err = r.Send(context.Background(), "move east")
	if !errors.Is(err, navworld.ErrSendFault) {
		t.Fatalf("Send after reopen error = %v, want ErrSendFault", err)
	}
	if got := r.Position(); got != navworld.CrossroadsID {
		t.Fatalf("Position after after-move fault = %q, want %q", got, navworld.CrossroadsID)
	}
	fresh := mustObserve(t, r)
	if fresh.Seq != 2 || fresh.RoomID != navworld.CrossroadsID {
		t.Fatalf("fresh observation after reopen = seq %d room %q, want seq 2 (continuing) room %q", fresh.Seq, fresh.RoomID, navworld.CrossroadsID)
	}
	if got := r.PendingFaults(); len(got) != 0 {
		t.Fatalf("PendingFaults = %v, want none", got)
	}

	// Exactly one file, mode 0600, no temp files left behind.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("state directory = %v, want only state.json", names)
	}
	if info, err := entries[0].Info(); err != nil {
		t.Fatalf("Info: %v", err)
	} else if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("state file mode = %o, want 600", mode)
	}

	// The saved state is plain JSON a reviewer can read.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var saved struct {
		Version  int      `json:"version"`
		Room     string   `json:"room"`
		Seq      uint64   `json:"seq"`
		Commands []string `json:"commands"`
		Faults   []string `json:"faults"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("state file is not JSON: %v", err)
	}
	if saved.Version != 1 || saved.Room != navworld.CrossroadsID || saved.Seq != 2 || len(saved.Faults) != 0 {
		t.Fatalf("saved state = %+v", saved)
	}

	// Declaration order does not change the map, so a reordered spec reopens.
	reordered := navworld.Town()
	slices.Reverse(reordered.Edges)
	slices.Reverse(reordered.Rooms)
	if _, err := navworld.Open(path, reordered); err != nil {
		t.Fatalf("Open with reordered spec: %v", err)
	}
	// A different map does not.
	changed := navworld.Town()
	changed.Rooms = append(changed.Rooms, navworld.Room{ID: "r99", Name: "Annex"})
	if _, err := navworld.Open(path, changed); !errors.Is(err, navworld.ErrStateMismatch) {
		t.Fatalf("Open with a different map error = %v, want ErrStateMismatch", err)
	}
}

func TestOpenRejectsBadState(t *testing.T) {
	write := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		return path
	}
	cases := map[string]string{
		"not json":       "{not json",
		"empty":          "",
		"wrong version":  `{"version":99}`,
		"no fingerprint": `{"version":1}`,
	}
	for name, content := range cases {
		_, err := navworld.Open(write(t, content), navworld.Town())
		if err == nil {
			t.Fatalf("%s: Open error = nil, want a decode/version/mismatch error", name)
		}
	}

	// A file with the right fingerprint but an unknown room or fault is rejected.
	path := filepath.Join(t.TempDir(), "state.json")
	w, err := navworld.Open(path, navworld.Town())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	w.InjectStaleNext()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	edit := func(mutate func(map[string]any)) {
		t.Helper()
		copy := make(map[string]any, len(saved))
		for k, v := range saved {
			copy[k] = v
		}
		mutate(copy)
		raw, err := json.Marshal(copy)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		p := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if _, err := navworld.Open(p, navworld.Town()); err == nil {
			t.Fatalf("Open with edited state error = nil, want an error")
		}
	}
	edit(func(m map[string]any) { m["room"] = "r99" })
	edit(func(m map[string]any) { m["faults"] = []string{"teleport"} })

	// Empty path and a missing directory are rejected up front.
	if _, err := navworld.Open("", navworld.Town()); err == nil {
		t.Fatalf("Open(\"\") error = nil, want an error")
	}
	if _, err := navworld.Open(filepath.Join(t.TempDir(), "missing", "state.json"), navworld.Town()); err == nil {
		t.Fatalf("Open into a missing directory error = nil, want an error")
	}
}

func TestContextCancelled(t *testing.T) {
	w := navworld.New(navworld.Town())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.Observe(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Observe with cancelled ctx error = %v, want context.Canceled", err)
	}
	if err := w.Send(ctx, "move north"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send with cancelled ctx error = %v, want context.Canceled", err)
	}
	if got := w.ObserveCount(); got != 0 {
		t.Fatalf("ObserveCount = %d, want 0: a cancelled call must not observe", got)
	}
	if got := w.Commands(); len(got) != 0 {
		t.Fatalf("Commands = %v, want none: a cancelled call never reached the world", got)
	}
	if got := w.Position(); got != navworld.HomeID {
		t.Fatalf("Position = %q, want %q", got, navworld.HomeID)
	}
}

func TestInvalidSpec(t *testing.T) {
	rooms := []navworld.Room{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}}
	edge := navworld.Edge{From: "a", Dir: "north", To: "b"}
	cases := map[string]navworld.Spec{
		"no rooms":        {},
		"empty room id":   {Rooms: []navworld.Room{{ID: "", Name: "A"}}, Start: "a"},
		"duplicate id":    {Rooms: []navworld.Room{{ID: "a", Name: "A"}, {ID: "a", Name: "A2"}}, Start: "a"},
		"unknown start":   {Rooms: rooms, Start: "c"},
		"edge from ghost": {Rooms: rooms, Start: "a", Edges: []navworld.Edge{{From: "z", Dir: "north", To: "a"}}},
		"edge to ghost":   {Rooms: rooms, Start: "a", Edges: []navworld.Edge{{From: "a", Dir: "north", To: "z"}}},
		"empty direction": {Rooms: rooms, Start: "a", Edges: []navworld.Edge{{From: "a", Dir: "", To: "b"}}},
		"duplicate exit":  {Rooms: rooms, Start: "a", Edges: []navworld.Edge{edge, edge}},
	}
	for name, spec := range cases {
		err := navworld.Validate(spec)
		if !errors.Is(err, navworld.ErrInvalidSpec) {
			t.Fatalf("%s: Validate error = %v, want ErrInvalidSpec", name, err)
		}
		// New defers the error to the first call.
		w := navworld.New(spec)
		if _, err := w.Observe(context.Background()); !errors.Is(err, navworld.ErrInvalidSpec) {
			t.Fatalf("%s: New(spec).Observe error = %v, want ErrInvalidSpec", name, err)
		}
		if err := w.Send(context.Background(), "move north"); !errors.Is(err, navworld.ErrInvalidSpec) {
			t.Fatalf("%s: New(spec).Send error = %v, want ErrInvalidSpec", name, err)
		}
		// Open reports it eagerly.
		if _, err := navworld.Open(filepath.Join(t.TempDir(), "state.json"), spec); !errors.Is(err, navworld.ErrInvalidSpec) {
			t.Fatalf("%s: Open error = %v, want ErrInvalidSpec", name, err)
		}
	}
	if err := navworld.Validate(navworld.Town()); err != nil {
		t.Fatalf("Validate(Town()) = %v, want nil", err)
	}
	// A room with no exits is a valid (if dull) map.
	if err := navworld.Validate(navworld.Spec{Rooms: rooms, Start: "a"}); err != nil {
		t.Fatalf("Validate(no edges) = %v, want nil", err)
	}
	obs := mustObserve(t, navworld.New(navworld.Spec{Rooms: rooms, Start: "a"}))
	if obs.Exits == nil || len(obs.Exits) != 0 {
		t.Fatalf("Exits of a room without exits = %v, want an empty non-nil list", obs.Exits)
	}
}

func TestConcurrentUse(t *testing.T) {
	for _, backend := range []string{"memory", "file"} {
		t.Run(backend, func(t *testing.T) {
			var w *navworld.World
			if backend == "file" {
				var err error
				if w, err = navworld.Open(filepath.Join(t.TempDir(), "state.json"), navworld.Town()); err != nil {
					t.Fatalf("Open: %v", err)
				}
			} else {
				w = navworld.New(navworld.Town())
			}
			const goroutines, iters = 8, 40
			var wg sync.WaitGroup
			seqs := make(chan uint64, goroutines*iters)
			var observes, sends atomic.Int64
			for g := 0; g < goroutines; g++ {
				wg.Add(1)
				go func(g int) {
					defer wg.Done()
					for i := 0; i < iters; i++ {
						switch (g + i) % 3 {
						case 0, 1:
							obs, err := w.Observe(context.Background())
							if err != nil {
								t.Errorf("Observe: %v", err)
								return
							}
							seqs <- obs.Seq
							observes.Add(1)
						default:
							if err := w.Send(context.Background(), "move north"); err != nil {
								t.Errorf("Send: %v", err)
								return
							}
							sends.Add(1)
						}
					}
				}(g)
			}
			wg.Wait()
			close(seqs)
			seen := make(map[uint64]bool)
			for seq := range seqs {
				if seen[seq] {
					t.Fatalf("Seq %d handed out twice", seq)
				}
				seen[seq] = true
			}
			if n := observes.Load(); uint64(len(seen)) != uint64(n) {
				t.Fatalf("distinct Seqs = %d, want %d observes", len(seen), n)
			}
			for seq := uint64(1); seq <= uint64(observes.Load()); seq++ {
				if !seen[seq] {
					t.Fatalf("Seq %d missing: fresh observations must be numbered 1..N", seq)
				}
			}
			if got := w.ObserveCount(); got != int(observes.Load()) {
				t.Fatalf("ObserveCount = %d, want %d", got, observes.Load())
			}
			if got := len(w.Commands()); got != int(sends.Load()) {
				t.Fatalf("len(Commands) = %d, want %d", got, sends.Load())
			}
		})
	}
}

func TestAccessorsReturnCopies(t *testing.T) {
	w := navworld.New(navworld.Town())
	mustObserve(t, w)
	mustSend(t, w, "move north")
	w.InjectStaleNext()

	commands := w.Commands()
	commands[0] = "edited"
	if got := w.Commands(); !reflect.DeepEqual(got, []string{"move north"}) {
		t.Fatalf("Commands changed through the returned slice: %v", got)
	}
	observations := w.Observations()
	observations[0].Exits[0].Name = "edited"
	observations[0].RoomID = "edited"
	if got := w.Observations(); got[0].RoomID != navworld.HomeID || got[0].Exits[0].Name != "Lane" {
		t.Fatalf("Observations changed through the returned slice: %+v", got[0])
	}
	// The stale reply must hand out a copy too.
	stale := mustObserve(t, w)
	stale.Exits[0].Name = "edited"
	if got := w.Observations(); got[1].Exits[0].Name != "Lane" {
		t.Fatalf("stale observation shares memory with the log: %+v", got[1])
	}
}

func TestTownLayout(t *testing.T) {
	spec := navworld.Town()
	if err := navworld.Validate(spec); err != nil {
		t.Fatalf("Validate(Town()) = %v", err)
	}
	rooms := roomIndex(spec)
	if spec.Start != navworld.HomeID {
		t.Fatalf("Start = %q, want %q", spec.Start, navworld.HomeID)
	}
	if len(rooms) < 9 || len(rooms) > 12 {
		t.Fatalf("Town has %d rooms, want 9..12", len(rooms))
	}
	if len(rooms) != len(spec.Rooms) {
		t.Fatalf("duplicate room ids: %d rooms, %d unique", len(spec.Rooms), len(rooms))
	}
	for i, r := range spec.Rooms {
		if want := fmt.Sprintf("r%d", i+1); r.ID != want {
			t.Fatalf("room %d id = %q, want %q", i, r.ID, want)
		}
	}
	if got := rooms[navworld.HomeID].Name; got != navworld.HomeName {
		t.Fatalf("home name = %q, want %q", got, navworld.HomeName)
	}
	if got := rooms[navworld.ClockTowerID].Name; got != navworld.ClockTowerName {
		t.Fatalf("clock tower name = %q, want %q", got, navworld.ClockTowerName)
	}
	if got := rooms[navworld.FishMarketID].Name; got != navworld.FishMarketName {
		t.Fatalf("fish market name = %q, want %q", got, navworld.FishMarketName)
	}

	// The decoy carries the landmark's name but not its id.
	if navworld.DecoyClockTowerID == navworld.ClockTowerID {
		t.Fatalf("decoy id must differ from the real Clock Tower id")
	}
	if got := rooms[navworld.DecoyClockTowerID].Name; got != navworld.ClockTowerName {
		t.Fatalf("decoy name = %q, want %q", got, navworld.ClockTowerName)
	}

	// Every edge has its reverse: the town is walkable in both directions.
	exits := adjacency(spec)
	opposite := map[string]string{"north": "south", "south": "north", "east": "west", "west": "east"}
	for _, e := range spec.Edges {
		found := false
		for _, back := range exits[e.To] {
			if back.Dir == opposite[e.Dir] && back.To == e.From {
				found = true
			}
		}
		if !found {
			t.Fatalf("edge %q --%s--> %q has no reverse %q --%s--> %q", e.From, e.Dir, e.To, e.To, opposite[e.Dir], e.From)
		}
	}

	// Connected from home.
	dist := distances(spec, navworld.HomeID)
	if len(dist) != len(rooms) {
		t.Fatalf("BFS from home reaches %d of %d rooms", len(dist), len(rooms))
	}
	if d := dist[navworld.ClockTowerID]; d < 2 {
		t.Fatalf("home → Clock Tower = %d moves, want at least 2", d)
	}
	if d := dist[navworld.FishMarketID]; d < 2 {
		t.Fatalf("home → Fish Market = %d moves, want at least 2", d)
	}
	if d := distances(spec, navworld.ClockTowerID)[navworld.FishMarketID]; d < 2 {
		t.Fatalf("Clock Tower → Fish Market = %d moves, want at least 2", d)
	}

	// Dead ends exist.
	deadEnds := 0
	for id := range rooms {
		if len(exits[id]) == 1 {
			deadEnds++
		}
	}
	if deadEnds == 0 {
		t.Fatalf("Town has no dead end")
	}

	// The decoy is one wrong turn off the route home → Clock Tower: it hangs
	// off the Bridge, which lies on a shortest path, through an exit that is
	// not the route's.
	if dist[navworld.BridgeID] >= dist[navworld.ClockTowerID] {
		t.Fatalf("Bridge (d=%d) is not on the route to the Clock Tower (d=%d)", dist[navworld.BridgeID], dist[navworld.ClockTowerID])
	}
	if got := exits[navworld.BridgeID]; len(got) != 3 {
		t.Fatalf("Bridge exits = %+v, want three: route, decoy and back", got)
	}

	// Observations: from the Bridge both Clock Towers are visible under the
	// same name; only the room id tells them apart. The real one is listed first.
	w := navworld.New(navworld.Spec{Rooms: spec.Rooms, Edges: spec.Edges, Start: navworld.BridgeID})
	obs := mustObserve(t, w)
	if want := []string{"north→Clock Tower", "east→Clock Tower", "south→Crossroads"}; !reflect.DeepEqual(exitList(obs), want) {
		t.Fatalf("Bridge exits = %v, want %v", exitList(obs), want)
	}
	w.InjectSendErrorAfterMove()
	if err := w.Send(context.Background(), "move east"); !errors.Is(err, navworld.ErrSendFault) {
		t.Fatalf("Send(move east) error = %v, want ErrSendFault", err)
	}
	decoy := mustObserve(t, w)
	if decoy.RoomID != navworld.DecoyClockTowerID || decoy.RoomName != navworld.ClockTowerName {
		t.Fatalf("decoy observation = %q/%q, want %q/%q", decoy.RoomID, decoy.RoomName, navworld.DecoyClockTowerID, navworld.ClockTowerName)
	}
	mustSend(t, w, "move west")
	mustSend(t, w, "move north")
	real := mustObserve(t, w)
	if real.RoomID != navworld.ClockTowerID || real.RoomName != navworld.ClockTowerName {
		t.Fatalf("real observation = %q/%q, want %q/%q", real.RoomID, real.RoomName, navworld.ClockTowerID, navworld.ClockTowerName)
	}
	if real.RoomName != decoy.RoomName || real.RoomID == decoy.RoomID {
		t.Fatalf("decoy and real Clock Tower must share a name and differ in id: %+v vs %+v", decoy, real)
	}
	// Nothing in the fixture names a real game or a private asset.
	raw := fmt.Sprintf("%v", spec)
	for _, forbidden := range []string{"dark pawn", "pippin", "bread", "bakery"} {
		if strings.Contains(strings.ToLower(raw), forbidden) {
			t.Fatalf("Town must not mention %q", forbidden)
		}
	}
}
