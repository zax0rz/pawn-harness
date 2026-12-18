package darkpawns

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

const (
	// EnvOpenActions enables open-actions navigation mode in FindBread: every navigation
	// decision offers all visible exits in canonical order plus inspect_shop without
	// vetoing repeated choices.
	EnvOpenActions = "PAWN_DP_OPEN_ACTIONS"

	// Operator-only Memento v1 environment variables.
	EnvMementoWorld       = "PAWN_MEMENTO_WORLD"
	EnvMementoSource      = "PAWN_MEMENTO_SOURCE"
	EnvMementoOwner       = "PAWN_MEMENTO_OWNER"
	EnvMementoSourceWorld = "PAWN_MEMENTO_SOURCE_WORLD"

	// EnvRunJournal is the operator-configured active run journal path for pawn-mcp.
	EnvRunJournal = "PAWN_DP_RUN"

	// MementoSchemaVersion and MementoModeJournal identify the sanitized Memento v1 mode.
	MementoSchemaVersion = "memento.v1"
	MementoModeJournal   = "journal_readonly"

	maxMementoJournalBytes = 1 << 20 // 1 MiB hard cap on read-only source journal
	maxMementoJournalLines = 16
	maxMementoSteps        = 64
	maxMementoWorldLen     = 64
	maxMementoPathLen      = 16
)

// Safe machine-readable reason codes specific to open-actions and Memento v1.
const (
	ReasonOpenActionsInvalid    = "open_actions_config_invalid"
	ReasonMemoryConfigInvalid   = "memory_config_invalid"
	ReasonMemoryOwnerMismatch   = "memory_owner_mismatch"
	ReasonMemoryWorldMismatch   = "memory_world_mismatch"
	ReasonMemorySourceInvalid   = "memory_source_invalid"
	ReasonMemorySourceAmbiguous = "memory_source_ambiguous"
)

// MemoryReference identifies one sanitized provenance reference supplied from durable memory.
type MemoryReference struct {
	RefID       string `json:"ref_id"`
	Kind        string `json:"kind"`
	SourceEvent string `json:"source_event"`
	SourceSteps []int  `json:"source_steps,omitempty"`
	Confidence  string `json:"confidence"`
	Freshness   string `json:"freshness"`
	EntryDigest string `json:"entry_digest"`
}

// ExploreStepMemory records the exact memory version and entries supplied at one navigation decision.
type ExploreStepMemory struct {
	SchemaVersion string            `json:"schema_version"`
	Mode          string            `json:"mode"`
	Injected      bool              `json:"injected"`
	Conflicted    bool              `json:"conflicted,omitempty"`
	EntryDigest   string            `json:"entry_digest,omitempty"`
	References    []MemoryReference `json:"references,omitempty"`
}

// ExploreMemoryEvidence records sanitized Memento v1 metadata, digests, and provenance when active.
// It never includes file paths, credentials, raw game text, or fields from future events.
type ExploreMemoryEvidence struct {
	SchemaVersion   string            `json:"schema_version"`
	Mode            string            `json:"mode"`
	Active          bool              `json:"active"`
	World           string            `json:"world"`
	OwnerVerified   bool              `json:"owner_verified"`
	SourceDigest    string            `json:"source_digest"`
	MemoryDigest    string            `json:"memory_digest"`
	SourceModTime   string            `json:"source_mod_time,omitempty"`
	ExtractedEdges  int               `json:"extracted_edges"`
	VerifiedReceipt bool              `json:"verified_receipt"`
	SuppliedSteps   int               `json:"supplied_steps"`
	References      []MemoryReference `json:"references"`
}

type mementoEdge struct {
	FromRoom     int    `json:"from_room"`
	Dir          string `json:"dir"`
	ToRoom       int    `json:"to_room"`
	StepIndex    int    `json:"step_index"`
	PriorRefused bool   `json:"prior_refused,omitempty"`
}

type mementoReceipt struct {
	RoomNum     int `json:"room_num"`
	Price       int `json:"price"`
	GoldDelta   int `json:"gold_delta"`
	BreadDelta  int `json:"bread_delta"`
	InspectStep int `json:"inspect_step"`
}

type mementoStore struct {
	World         string
	SourceDigest  string
	MemoryDigest  string
	SourceModTime string
	MovedSteps    []mementoEdge
	PriorNoBread  map[int]int
	Receipt       mementoReceipt
}

type journalRecord struct {
	Event  string          `json:"event"`
	Owner  string          `json:"owner,omitempty"`
	World  string          `json:"world,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
}

// mementoOpenFile is a package-private hook so tests can assert OFF mode never opens any file.
var mementoOpenFile = os.Open

// ValidateOpenActionsEnv parses PAWN_DP_OPEN_ACTIONS ("", or "1").
func ValidateOpenActionsEnv() (bool, error) {
	switch os.Getenv(EnvOpenActions) {
	case "":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, harness.InvalidError("PAWN_DP_OPEN_ACTIONS must be unset or 1")
	}
}

// IsValidWorldID validates a sanitized Memento world identifier.
func IsValidWorldID(s string) bool {
	if s == "" || len(s) > maxMementoWorldLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-' || b == ':' {
			continue
		}
		return false
	}
	return true
}

func isValidOwnerName(s string) bool {
	return s != "" && len(s) <= maxCharNameLen && !hasControlChars(s) && strings.TrimSpace(s) == s
}

func loadMementoStore(currentCharName, currentRunPath string) (*mementoStore, string, error) {
	worldRaw := os.Getenv(EnvMementoWorld)
	sourceRaw := os.Getenv(EnvMementoSource)
	ownerRaw := os.Getenv(EnvMementoOwner)
	sourceWorldRaw := os.Getenv(EnvMementoSourceWorld)

	if worldRaw != "" && !IsValidWorldID(worldRaw) {
		return nil, ReasonMemoryConfigInvalid, harness.InvalidError("PAWN_MEMENTO_WORLD is invalid")
	}

	// Memory OFF: must not open or stat any memory source file.
	if sourceRaw == "" {
		if ownerRaw != "" || sourceWorldRaw != "" {
			return nil, ReasonMemoryConfigInvalid, harness.InvalidError("PAWN_MEMENTO_SOURCE is required when owner or source world is configured")
		}
		return nil, "", nil
	}

	// Memory ON: require explicit world, source path, owner attribution, and source world.
	if worldRaw == "" {
		return nil, ReasonMemoryConfigInvalid, harness.InvalidError("PAWN_MEMENTO_WORLD is required when memory is enabled")
	}
	if hasControlChars(sourceRaw) || strings.TrimSpace(sourceRaw) != sourceRaw || !filepath.IsAbs(sourceRaw) {
		return nil, ReasonMemoryConfigInvalid, harness.InvalidError("PAWN_MEMENTO_SOURCE must be a valid absolute path")
	}
	if !isValidOwnerName(ownerRaw) {
		return nil, ReasonMemoryConfigInvalid, harness.InvalidError("PAWN_MEMENTO_OWNER is required and must be valid")
	}
	if !IsValidWorldID(sourceWorldRaw) {
		return nil, ReasonMemoryConfigInvalid, harness.InvalidError("PAWN_MEMENTO_SOURCE_WORLD is required and must be valid")
	}
	if !isValidOwnerName(currentCharName) {
		return nil, ReasonMemoryConfigInvalid, harness.InvalidError("active character identity is required when memory is enabled")
	}

	// Prevent self-read / future-event leakage from the active run journal.
	if currentRunPath != "" && filepath.Clean(sourceRaw) == filepath.Clean(currentRunPath) {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento source cannot be the active run journal")
	}

	// Enforce explicit character and world isolation before opening source.
	if ownerRaw != currentCharName {
		return nil, ReasonMemoryOwnerMismatch, harness.DeniedError("memento owner does not match active character")
	}
	if sourceWorldRaw != worldRaw {
		return nil, ReasonMemoryWorldMismatch, harness.DeniedError("memento source world does not match active world")
	}

	f, err := mementoOpenFile(sourceRaw)
	if err != nil {
		return nil, ReasonMemorySourceInvalid, harness.UnavailableError("memento source is unavailable")
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxMementoJournalBytes {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento source must be a bounded non-empty regular file")
	}
	if currentRunPath != "" {
		if runInfo, err := os.Stat(currentRunPath); err == nil && os.SameFile(info, runInfo) {
			return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento source cannot be the active run journal")
		}
	}

	rawBytes, err := io.ReadAll(io.LimitReader(f, maxMementoJournalBytes+1))
	if err != nil {
		return nil, ReasonMemorySourceInvalid, harness.UnavailableError("memento source could not be read")
	}
	if len(rawBytes) == 0 || len(rawBytes) > maxMementoJournalBytes || !utf8.Valid(rawBytes) || bytes.IndexByte(rawBytes, 0) >= 0 {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento source is malformed or exceeds limits")
	}

	return parseMementoJournal(rawBytes, worldRaw, ownerRaw, sourceWorldRaw, info.ModTime().UTC())
}

func parseMementoJournal(rawBytes []byte, activeWorld, expectedOwner, expectedSourceWorld string, modTime time.Time) (*mementoStore, string, error) {
	trimmed := bytes.TrimSuffix(rawBytes, []byte("\n"))
	trimmed = bytes.TrimSuffix(trimmed, []byte("\r"))
	if len(trimmed) == 0 {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal is empty")
	}
	rawLines := bytes.Split(trimmed, []byte("\n"))
	if len(rawLines) > maxMementoJournalLines {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal exceeds line limit")
	}

	records := make([]journalRecord, 0, len(rawLines))
	for _, rawLine := range rawLines {
		line := bytes.TrimSuffix(rawLine, []byte("\r"))
		if len(bytes.TrimSpace(line)) == 0 {
			return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal contains empty line")
		}
		var rec journalRecord
		if err := decodeStrictJSON(line, &rec); err != nil {
			return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal contains malformed json")
		}
		if rec.Owner != "" && rec.Owner != expectedOwner {
			return nil, ReasonMemoryOwnerMismatch, harness.DeniedError("memento journal owner does not match active character")
		}
		if rec.World != "" && rec.World != expectedSourceWorld {
			return nil, ReasonMemoryWorldMismatch, harness.DeniedError("memento journal world does not match active world")
		}
		records = append(records, rec)
	}

	// Require the exact completed dp_find_bread journal lifecycle:
	// reserved -> purchase_pending -> completed (with ExploreResult).
	if len(records) != 3 ||
		records[0].Event != "reserved" || !isEmptyJSON(records[0].Result) ||
		records[1].Event != "purchase_pending" || !isEmptyJSON(records[1].Result) ||
		records[2].Event != "completed" || isEmptyJSON(records[2].Result) {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal must be a completed dp_find_bread purchase run")
	}

	var prev ExploreResult
	if err := decodeStrictJSON(records[2].Result, &prev); err != nil {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal result is malformed")
	}

	if prev.Status != StatusSucceeded || prev.Reason != ReasonObjectiveCompleted || prev.PurchaseDecisions != 1 {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal does not represent a completed bread purchase")
	}
	if !prev.Movement.BakeryFound || !prev.Movement.StartRoomKnown || !prev.Movement.EndRoomKnown {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal movement bounds are incomplete")
	}
	if prev.Movement.MaxNavCalls <= 0 || prev.Movement.NavCalls < 0 || prev.Movement.NavCalls > prev.Movement.MaxNavCalls {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal navigation budget accounting is invalid")
	}
	if len(prev.Movement.Steps) == 0 || len(prev.Movement.Steps) > maxMementoSteps {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal step count is invalid")
	}

	// Require an actual, balanced bread purchase receipt with known before/after values.
	shop := prev.Shop
	if shop == nil || shop.Status != StatusSucceeded || shop.Reason != ReasonObjectiveCompleted || !shop.BuySent {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal lacks verified purchase receipt")
	}
	if !shop.PriceKnown || shop.Price <= 0 ||
		!shop.GoldBeforeKnown || !shop.GoldAfterKnown || shop.GoldBefore < shop.Price || shop.GoldAfter < 0 ||
		!shop.BreadBeforeKnown || !shop.BreadAfterKnown || shop.BreadBefore < 0 ||
		!shop.RoomBeforeKnown || !shop.RoomAfterKnown {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal receipt fields are incomplete")
	}
	if shop.BreadAfter != shop.BreadBefore+1 || shop.GoldAfter != shop.GoldBefore-shop.Price ||
		shop.RoomBefore != shop.RoomAfter || shop.RoomBefore != prev.Movement.EndRoom {
		return nil, ReasonMemorySourceAmbiguous, harness.InvalidError("memento journal purchase receipt is unbalanced or room-mismatched")
	}

	curRoom := prev.Movement.StartRoom
	movedCount := 0
	breadFoundStep := 0
	breadFoundRoom := -1
	seenDest := make(map[exploreEdgeKey]int)
	seenRefused := make(map[exploreEdgeKey]bool)
	priorNoBread := make(map[int]int)
	movedSteps := make([]mementoEdge, 0, len(prev.Movement.Steps))

	for i, st := range prev.Movement.Steps {
		if st.Index != i+1 {
			return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal step indices are not sequential")
		}
		if !st.RoomBeforeKnown || st.RoomBefore != curRoom {
			return nil, ReasonMemorySourceAmbiguous, harness.InvalidError("memento journal room sequence is discontinuous")
		}
		if !st.RoomAfterKnown {
			return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal step lacks room_after")
		}

		switch st.Outcome {
		case "moved":
			if !st.Moved || st.ChosenBy != ChosenByModel || st.RoomAfter == st.RoomBefore {
				return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal moved step is invalid")
			}
			dir, ok := canonicalDirection(st.Action)
			if !ok || dir != st.Action || st.Command != dir {
				return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal move direction is invalid")
			}
			if len(st.VisibleExits) > 0 && !slices.Contains(st.VisibleExits, dir) {
				return nil, ReasonMemorySourceAmbiguous, harness.InvalidError("memento journal move direction not in visible exits")
			}
			key := exploreEdgeKey{room: st.RoomBefore, dir: dir}
			if prevDest, exists := seenDest[key]; exists && prevDest != st.RoomAfter {
				return nil, ReasonMemorySourceAmbiguous, harness.InvalidError("memento journal contains conflicting edge destinations")
			}
			seenDest[key] = st.RoomAfter
			movedSteps = append(movedSteps, mementoEdge{
				FromRoom:  st.RoomBefore,
				Dir:       dir,
				ToRoom:    st.RoomAfter,
				StepIndex: st.Index,
			})
			movedCount++
			curRoom = st.RoomAfter

		case "refused":
			if st.Moved || st.ChosenBy != ChosenByModel || st.RoomAfter != st.RoomBefore {
				return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal refused step is invalid")
			}
			dir, ok := canonicalDirection(st.Action)
			if !ok || dir != st.Action || st.Command != dir {
				return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal refused direction is invalid")
			}
			seenRefused[exploreEdgeKey{room: st.RoomBefore, dir: dir}] = true

		case "no_bread":
			if st.Moved || (st.ChosenBy != ChosenByModel && st.ChosenBy != ChosenByHarness) ||
				st.Action != ActionInspectShop || st.Command != "list" || st.RoomAfter != st.RoomBefore {
				return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal no_bread step is invalid")
			}
			priorNoBread[st.RoomBefore] = st.Index

		case "bread_found":
			if st.Moved || (st.ChosenBy != ChosenByModel && st.ChosenBy != ChosenByHarness) ||
				st.Action != ActionInspectShop || st.Command != "list" || st.RoomAfter != st.RoomBefore {
				return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal bread_found step is invalid")
			}
			if breadFoundStep != 0 {
				return nil, ReasonMemorySourceAmbiguous, harness.InvalidError("memento journal has multiple bread_found steps")
			}
			breadFoundStep = st.Index
			breadFoundRoom = st.RoomBefore

		default:
			return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento journal contains non-verified step outcome")
		}
	}

	if curRoom != prev.Movement.EndRoom || movedCount != prev.Movement.Moves {
		return nil, ReasonMemorySourceAmbiguous, harness.InvalidError("memento journal movement summary does not match steps")
	}
	if breadFoundStep == 0 || breadFoundStep != len(prev.Movement.Steps) || breadFoundRoom != prev.Movement.EndRoom {
		return nil, ReasonMemorySourceAmbiguous, harness.InvalidError("memento journal bread discovery step is inconsistent")
	}
	if nbStep, ok := priorNoBread[breadFoundRoom]; ok && nbStep > breadFoundStep {
		return nil, ReasonMemorySourceAmbiguous, harness.InvalidError("memento journal has contradictory shop outcomes")
	}

	for i := range movedSteps {
		key := exploreEdgeKey{room: movedSteps[i].FromRoom, dir: movedSteps[i].Dir}
		if seenRefused[key] {
			movedSteps[i].PriorRefused = true
		}
	}

	receipt := mementoReceipt{
		RoomNum:     shop.RoomBefore,
		Price:       shop.Price,
		GoldDelta:   shop.GoldBefore - shop.GoldAfter,
		BreadDelta:  shop.BreadAfter - shop.BreadBefore,
		InspectStep: breadFoundStep,
	}

	sourceSum := sha256.Sum256(rawBytes)
	sourceDigest := "sha256:" + hex.EncodeToString(sourceSum[:])

	canonicalMem, err := json.Marshal(struct {
		SchemaVersion string         `json:"schema_version"`
		World         string         `json:"world"`
		MovedSteps    []mementoEdge  `json:"moved_steps"`
		PriorNoBread  map[int]int    `json:"prior_no_bread"`
		Receipt       mementoReceipt `json:"receipt"`
	}{
		SchemaVersion: MementoSchemaVersion,
		World:         activeWorld,
		MovedSteps:    movedSteps,
		PriorNoBread:  priorNoBread,
		Receipt:       receipt,
	})
	if err != nil {
		return nil, ReasonMemorySourceInvalid, harness.InvalidError("memento digest calculation failed")
	}
	memSum := sha256.Sum256(canonicalMem)
	memoryDigest := "sha256:" + hex.EncodeToString(memSum[:])

	modTimeStr := ""
	if !modTime.IsZero() {
		modTimeStr = modTime.UTC().Format(time.RFC3339)
	}

	return &mementoStore{
		World:         activeWorld,
		SourceDigest:  sourceDigest,
		MemoryDigest:  memoryDigest,
		SourceModTime: modTimeStr,
		MovedSteps:    movedSteps,
		PriorNoBread:  priorNoBread,
		Receipt:       receipt,
	}, "", nil
}

func (m *mementoStore) initialEvidence() *ExploreMemoryEvidence {
	if m == nil {
		return nil
	}
	return &ExploreMemoryEvidence{
		SchemaVersion:   MementoSchemaVersion,
		Mode:            MementoModeJournal,
		Active:          true,
		World:           m.World,
		OwnerVerified:   true,
		SourceDigest:    m.SourceDigest,
		MemoryDigest:    m.MemoryDigest,
		SourceModTime:   m.SourceModTime,
		ExtractedEdges:  len(m.MovedSteps),
		VerifiedReceipt: true,
		SuppliedSteps:   0,
		References:      []MemoryReference{},
	}
}

// recallForRoom extracts relevant fallible past facts for currentRoom without exposing
// numeric room IDs, file paths, credentials, or raw game text.
func (m *mementoStore) recallForRoom(
	currentRoom int,
	visibleExits []string,
	inspectedNoBread bool,
	triedEdges map[exploreEdgeKey]exploreEdgeOutcome,
) (string, ExploreStepMemory) {
	stepMem := ExploreStepMemory{
		SchemaVersion: MementoSchemaVersion,
		Mode:          MementoModeJournal,
		Injected:      false,
	}
	if m == nil {
		return "", stepMem
	}

	// Case 1: Current location is the room where bread was previously bought.
	if currentRoom == m.Receipt.RoomNum {
		if inspectedNoBread {
			ref := MemoryReference{
				RefID:       fmt.Sprintf("receipt:step-%d", m.Receipt.InspectStep),
				Kind:        "stale_conflict",
				SourceEvent: "completed.shop",
				SourceSteps: []int{m.Receipt.InspectStep},
				Confidence:  "contradicted_by_current_observation",
				Freshness:   "stale_conflicted",
				EntryDigest: sha256String(fmt.Sprintf("stale_receipt|price=%d|step=%d", m.Receipt.Price, m.Receipt.InspectStep)),
			}
			var b strings.Builder
			b.WriteString("<<<CHARACTER MEMORY (fallible prior-run facts; may be stale; current observations take precedence)>>>\n")
			b.WriteString("Conflicting/stale past facts for this location (prior run; contradicted by current observations):\n")
			fmt.Fprintf(&b, "- Prior run bought 1 loaf of bread for %d gold at this location, but current shop inspection here found no bread sold.\n", m.Receipt.Price)
			b.WriteString("<<<END CHARACTER MEMORY>>>")
			block := b.String()
			stepMem.Injected = true
			stepMem.Conflicted = true
			stepMem.EntryDigest = sha256String(block)
			stepMem.References = []MemoryReference{ref}
			return block, stepMem
		}

		ref := MemoryReference{
			RefID:       fmt.Sprintf("receipt:step-%d", m.Receipt.InspectStep),
			Kind:        "bread_receipt",
			SourceEvent: "completed.shop",
			SourceSteps: []int{m.Receipt.InspectStep},
			Confidence:  "fallible_prior_observation",
			Freshness:   "prior_run",
			EntryDigest: sha256String(fmt.Sprintf("receipt|price=%d|bread_delta=%d|step=%d", m.Receipt.Price, m.Receipt.BreadDelta, m.Receipt.InspectStep)),
		}
		var b strings.Builder
		b.WriteString("<<<CHARACTER MEMORY (fallible prior-run facts; may be stale; current observations take precedence)>>>\n")
		b.WriteString("Supported past facts for this location (prior run, unverified now):\n")
		fmt.Fprintf(&b, "- Prior verified bread receipt at this location: 1 loaf bought for %d gold.\n", m.Receipt.Price)
		b.WriteString("- Current shop stock here has not been inspected in this run.\n")
		b.WriteString("<<<END CHARACTER MEMORY>>>")
		block := b.String()
		stepMem.Injected = true
		stepMem.EntryDigest = sha256String(block)
		stepMem.References = []MemoryReference{ref}
		return block, stepMem
	}

	// Case 2: Extract loop-erased prior successful path suffix from the last matching visit.
	suffix := m.pathSuffixFromLastVisit(currentRoom)
	if len(suffix) == 0 {
		return "", stepMem
	}

	dirs := make([]string, len(suffix))
	stepNums := make([]int, len(suffix))
	anyPriorRefused := false
	for i, e := range suffix {
		dirs[i] = e.Dir
		stepNums[i] = e.StepIndex
		if e.PriorRefused {
			anyPriorRefused = true
		}
	}

	firstDir := suffix[0].Dir
	exitMissing := !slices.Contains(visibleExits, firstDir)
	triedOutcome, wasTried := triedEdges[exploreEdgeKey{room: currentRoom, dir: firstDir}]
	currentlyRefused := wasTried && triedOutcome.refused

	if exitMissing || currentlyRefused {
		ref := MemoryReference{
			RefID:       "path:steps-" + joinIntSlice(stepNums, ","),
			Kind:        "stale_conflict",
			SourceEvent: "completed.movement.steps",
			SourceSteps: stepNums,
			Confidence:  "contradicted_by_current_observation",
			Freshness:   "stale_conflicted",
			EntryDigest: sha256String(fmt.Sprintf("conflict|first_dir=%s|steps=%s", firstDir, joinIntSlice(stepNums, ","))),
		}
		var b strings.Builder
		b.WriteString("<<<CHARACTER MEMORY (fallible prior-run facts; may be stale; current observations take precedence)>>>\n")
		b.WriteString("Conflicting/stale past facts for this location (prior run; contradicted by current observations):\n")
		fmt.Fprintf(&b, "- Prior run moved %s from here along a path to a bread purchase, but %s is currently unavailable or blocked here.\n", firstDir, firstDir)
		b.WriteString("<<<END CHARACTER MEMORY>>>")
		block := b.String()
		stepMem.Injected = true
		stepMem.Conflicted = true
		stepMem.EntryDigest = sha256String(block)
		stepMem.References = []MemoryReference{ref}
		return block, stepMem
	}

	pathConfidence := "fallible_prior_observation"
	if anyPriorRefused {
		pathConfidence = "uncertain_prior_observation"
	}
	pathRef := MemoryReference{
		RefID:       "path:steps-" + joinIntSlice(stepNums, ","),
		Kind:        "path_suffix",
		SourceEvent: "completed.movement.steps",
		SourceSteps: stepNums,
		Confidence:  pathConfidence,
		Freshness:   "prior_run",
		EntryDigest: sha256String(fmt.Sprintf("path|dirs=%s|steps=%s", strings.Join(dirs, ">"), joinIntSlice(stepNums, ","))),
	}
	receiptRef := MemoryReference{
		RefID:       fmt.Sprintf("receipt:step-%d", m.Receipt.InspectStep),
		Kind:        "bread_receipt",
		SourceEvent: "completed.shop",
		SourceSteps: []int{m.Receipt.InspectStep},
		Confidence:  "fallible_prior_observation",
		Freshness:   "prior_run",
		EntryDigest: sha256String(fmt.Sprintf("receipt|price=%d|bread_delta=%d|step=%d", m.Receipt.Price, m.Receipt.BreadDelta, m.Receipt.InspectStep)),
	}
	refs := []MemoryReference{pathRef, receiptRef}

	moveWord := "moves"
	if len(dirs) == 1 {
		moveWord = "move"
	}

	var b strings.Builder
	b.WriteString("<<<CHARACTER MEMORY (fallible prior-run facts; may be stale; current observations take precedence)>>>\n")
	b.WriteString("Supported past facts for this location (prior run, unverified now):\n")
	fmt.Fprintf(&b, "- Prior successful path from last matching visit here to a bread purchase (%d %s): %s.\n", len(dirs), moveWord, strings.Join(dirs, " -> "))
	fmt.Fprintf(&b, "- Prior verified bread receipt at end of that path: 1 loaf bought for %d gold.\n", m.Receipt.Price)
	if nbStep, ok := m.PriorNoBread[currentRoom]; ok && !inspectedNoBread {
		fmt.Fprintf(&b, "- Prior run shop inspection here found no bread sold.\n")
		refs = append(refs, MemoryReference{
			RefID:       fmt.Sprintf("shop_no_bread:step-%d", nbStep),
			Kind:        "shop_no_bread",
			SourceEvent: "completed.movement.steps",
			SourceSteps: []int{nbStep},
			Confidence:  "fallible_prior_observation",
			Freshness:   "prior_run",
			EntryDigest: sha256String(fmt.Sprintf("shop_no_bread|step=%d", nbStep)),
		})
	}
	if anyPriorRefused {
		b.WriteString("- Uncertainty: an exit on that prior path was also observed blocked earlier in the prior run.\n")
	}
	b.WriteString("<<<END CHARACTER MEMORY>>>")
	block := b.String()

	stepMem.Injected = true
	stepMem.EntryDigest = sha256String(block)
	stepMem.References = refs
	return block, stepMem
}

// pathSuffixFromLastVisit builds the simple verified observed edge path from the last
// matching visit to startRoom in the prior run to the verified bread-purchase room.
func (m *mementoStore) pathSuffixFromLastVisit(startRoom int) []mementoEdge {
	if len(m.MovedSteps) == 0 {
		return nil
	}
	lastIdx := make(map[int]int, len(m.MovedSteps))
	for i, e := range m.MovedSteps {
		lastIdx[e.FromRoom] = i
	}
	if _, ok := lastIdx[startRoom]; !ok {
		return nil
	}

	var suffix []mementoEdge
	visited := make(map[int]bool)
	room := startRoom
	for room != m.Receipt.RoomNum {
		if visited[room] || len(suffix) >= maxMementoPathLen {
			return nil
		}
		visited[room] = true
		idx, ok := lastIdx[room]
		if !ok {
			return nil
		}
		edge := m.MovedSteps[idx]
		suffix = append(suffix, edge)
		room = edge.ToRoom
	}
	return suffix
}

func appendUniqueMemoryRefs(dst []MemoryReference, seen map[string]bool, incoming []MemoryReference) []MemoryReference {
	for _, ref := range incoming {
		key := ref.RefID + "|" + ref.Kind + "|" + ref.EntryDigest
		if seen[key] {
			continue
		}
		seen[key] = true
		dst = append(dst, ref)
	}
	return dst
}

func decodeStrictJSON(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("trailing json data")
	}
	return nil
}

func isEmptyJSON(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func sha256String(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func joinIntSlice(nums []int, sep string) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, sep)
}
