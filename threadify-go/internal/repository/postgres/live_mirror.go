package postgres

import (
	"sync"
	"time"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

const liveMirrorMaxEntries = 8192

type seenStepKey struct{ name, idempotencyKey string }

type threadMirrorEntry struct {
	thread           domain.Thread
	stateVer         int64
	hashEventCount   int
	hasMeta          bool
	metaDirty        bool
	steps            []rulebook.Step
	lastStepSeq      int64
	hasSteps         bool
	stepsDirty       bool
	denials          []rulebook.StepDenial
	hasDenials       bool
	denialsDirty     bool
	omittedSteps     map[string]int64
	hasOmitted       bool
	omittedDirty     bool
	nextSteps        []rulebook.NextStepExpectation
	hasNextSteps     bool
	nextStepsDirty   bool
	seenKeys         map[seenStepKey]struct{}
	seenKeysComplete bool
	access           map[string]domain.UserAccess
	hasAccess        bool
	accessDirty      bool
	allTeams         map[string]struct{}
	writeTeams       map[string]struct{}
	hasTeams         bool
	teamsDirty       bool
}

// MirrorThreadTeam describes one thread_teams membership row for ThreadMirrorStore caching.
type MirrorThreadTeam struct {
	TeamID string `json:"id"`
	Write  bool   `json:"w"`
}

// ThreadMirrorStore keeps an Engine-local copy of active threads (metadata,
// latest hash, refs, rulebook step log, and seen idempotency keys) so the
// Engine that handles a thread does zero DB reads on the steady-state hot path.
//
// Multi-instance safety:
//   - Any remote Engine's pg_notify marks metaDirty=true and stepsDirty=true.
//   - On LISTEN reconnect, MarkAllDirty marks every entry dirty.
//   - Writes still guard against stale state via optimistic CAS (last_hash / state_version) in PostgreSQL.
type ThreadMirrorStore struct {
	mu      sync.RWMutex
	epoch   uint64
	entries map[string]*threadMirrorEntry
}

func NewThreadMirrorStore() *ThreadMirrorStore {
	return &ThreadMirrorStore{
		entries: make(map[string]*threadMirrorEntry),
	}
}

// Epoch returns the monotonic remote-invalidation generation counter.
// Readers capture it before querying PostgreSQL so a NOTIFY arriving while a
// read is in flight cannot be overwritten as clean.
func (s *ThreadMirrorStore) Epoch() uint64 {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	ep := s.epoch
	s.mu.RUnlock()
	return ep
}

func cloneThread(src domain.Thread) domain.Thread {
	cp := src
	if src.Tags != nil {
		cp.Tags = append([]string(nil), src.Tags...)
	}
	if src.Refs != nil {
		cp.Refs = make(map[string]string, len(src.Refs))
		for k, v := range src.Refs {
			cp.Refs[k] = v
		}
	} else {
		cp.Refs = make(map[string]string)
	}
	if src.RulebookID != nil {
		v := *src.RulebookID
		cp.RulebookID = &v
	}
	if src.RulebookVersion != nil {
		v := *src.RulebookVersion
		cp.RulebookVersion = &v
	}
	if src.CompletedAt != nil {
		v := *src.CompletedAt
		cp.CompletedAt = &v
	}
	if len(src.IntegritySeal) > 0 {
		cp.IntegritySeal = append([]byte(nil), src.IntegritySeal...)
	}
	return cp
}

func (s *ThreadMirrorStore) ensureEntryLocked(threadID string) *threadMirrorEntry {
	if e, ok := s.entries[threadID]; ok {
		return e
	}
	if len(s.entries) >= liveMirrorMaxEntries {
		n := 0
		for k := range s.entries {
			delete(s.entries, k)
			n++
			if n >= liveMirrorMaxEntries/4 {
				break
			}
		}
	}
	e := &threadMirrorEntry{
		seenKeys: make(map[seenStepKey]struct{}),
	}
	s.entries[threadID] = e
	return e
}

// SeedCreatedWithAccess caches a freshly created thread and its creator's UserAccess.
func (s *ThreadMirrorStore) SeedCreatedWithAccess(thread *domain.Thread, creatorID string, access *domain.UserAccess, teams ...MirrorThreadTeam) {
	if s == nil || thread == nil {
		return
	}
	s.mu.Lock()
	e := s.ensureEntryLocked(thread.ID)
	e.thread = cloneThread(*thread)
	e.stateVer = 0
	e.hashEventCount = 0
	e.hasMeta = true
	e.metaDirty = false
	e.seenKeysComplete = true
	if thread.RulebookName != "" {
		e.steps = []rulebook.Step{}
		e.lastStepSeq = 0
		e.hasSteps = true
		e.stepsDirty = false
	}
	e.denials = []rulebook.StepDenial{}
	e.hasDenials = true
	e.denialsDirty = false
	e.omittedSteps = map[string]int64{}
	e.hasOmitted = true
	e.omittedDirty = false
	e.nextSteps = []rulebook.NextStepExpectation{}
	e.hasNextSteps = true
	e.nextStepsDirty = false
	if creatorID != "" && access != nil {
		e.access = map[string]domain.UserAccess{
			creatorID: cloneUserAccess(*access),
		}
		e.hasAccess = true
		e.accessDirty = false
	}
	if len(teams) > 0 {
		all := make(map[string]struct{}, len(teams))
		write := make(map[string]struct{}, len(teams))
		for _, tm := range teams {
			if tm.TeamID == "" {
				continue
			}
			all[tm.TeamID] = struct{}{}
			if tm.Write {
				write[tm.TeamID] = struct{}{}
			}
		}
		e.allTeams = all
		e.writeTeams = write
		e.hasTeams = true
		e.teamsDirty = false
	}
	s.mu.Unlock()
}

func cloneUserAccess(src domain.UserAccess) domain.UserAccess {
	cp := src
	if src.Roles != nil {
		cp.Roles = append([]string(nil), src.Roles...)
	}
	if src.Permissions != nil {
		cp.Permissions = append([]string(nil), src.Permissions...)
	}
	if src.UpdatedAt != nil {
		t := *src.UpdatedAt
		cp.UpdatedAt = &t
	}
	return cp
}

// GetCleanAccess returns a shallow map of cloned UserAccess rows if cached and clean.
func (s *ThreadMirrorStore) GetCleanAccess(threadID string) (map[string]domain.UserAccess, bool) {
	if s == nil || threadID == "" {
		return nil, false
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasAccess || e.accessDirty {
		s.mu.RUnlock()
		return nil, false
	}
	out := make(map[string]domain.UserAccess, len(e.access))
	for uid, acc := range e.access {
		out[uid] = cloneUserAccess(acc)
	}
	s.mu.RUnlock()
	return out, true
}

// StoreAccess caches all UserAccess entries for a thread if no remote invalidation occurred since startEpoch.
func (s *ThreadMirrorStore) StoreAccess(threadID string, all map[string]*domain.UserAccess, startEpoch uint64) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	e := s.ensureEntryLocked(threadID)
	copied := make(map[string]domain.UserAccess, len(all))
	for uid, acc := range all {
		if acc != nil {
			copied[uid] = cloneUserAccess(*acc)
		}
	}
	e.access = copied
	e.hasAccess = true
	e.accessDirty = s.epoch != startEpoch
	s.mu.Unlock()
}

// UpsertCachedAccess updates one user's cached access entry when the thread's access map is already clean,
// or marks accessDirty=true so the next reader reloads the full map.
func (s *ThreadMirrorStore) UpsertCachedAccess(threadID, userID string, access *domain.UserAccess) {
	if s == nil || threadID == "" || userID == "" {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok {
		if e.hasAccess && !e.accessDirty && access != nil {
			if e.access == nil {
				e.access = make(map[string]domain.UserAccess, 2)
			}
			e.access[userID] = cloneUserAccess(*access)
		} else {
			e.accessDirty = true
		}
	}
	s.mu.Unlock()
}

// InvalidateAccess marks cached thread_access entries dirty for threadID.
func (s *ThreadMirrorStore) InvalidateAccess(threadID string) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok {
		e.accessDirty = true
		e.teamsDirty = true
	}
	s.mu.Unlock()
}

// StoreTeams caches a thread's team memberships if no remote invalidation occurred since startEpoch.
func (s *ThreadMirrorStore) StoreTeams(threadID string, teams []MirrorThreadTeam, startEpoch uint64) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	e := s.ensureEntryLocked(threadID)
	all := make(map[string]struct{}, len(teams))
	write := make(map[string]struct{}, len(teams))
	for _, tm := range teams {
		if tm.TeamID == "" {
			continue
		}
		all[tm.TeamID] = struct{}{}
		if tm.Write {
			write[tm.TeamID] = struct{}{}
		}
	}
	e.allTeams = all
	e.writeTeams = write
	e.hasTeams = true
	e.teamsDirty = s.epoch != startEpoch
	s.mu.Unlock()
}

// AddCachedTeam updates a clean cached team set after a local join/access grant, or marks teamsDirty.
func (s *ThreadMirrorStore) AddCachedTeam(threadID, teamID string, writeEligible bool) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok {
		if teamID != "" && e.hasTeams && !e.teamsDirty {
			if e.allTeams == nil {
				e.allTeams = make(map[string]struct{}, 2)
			}
			e.allTeams[teamID] = struct{}{}
			if writeEligible {
				if e.writeTeams == nil {
					e.writeTeams = make(map[string]struct{}, 2)
				}
				e.writeTeams[teamID] = struct{}{}
			}
		} else {
			e.teamsDirty = true
		}
	}
	s.mu.Unlock()
}

// CheckThreadTeam reports whether teamID belongs to threadID from clean cached mirror state.
// ok == false means the mirror does not hold an authoritative team set for threadID.
func (s *ThreadMirrorStore) CheckThreadTeam(threadID, teamID string, requireWrite bool) (inTeam bool, ok bool) {
	if s == nil || threadID == "" || teamID == "" {
		return false, false
	}
	s.mu.RLock()
	e, exists := s.entries[threadID]
	if !exists || !e.hasTeams || e.teamsDirty {
		s.mu.RUnlock()
		return false, false
	}
	if requireWrite {
		_, inTeam = e.writeTeams[teamID]
	} else {
		_, inTeam = e.allTeams[teamID]
	}
	s.mu.RUnlock()
	return inTeam, true
}

// GetCleanMeta returns a copy of the thread and its state_version if the local
// mirror is present and clean.
func (s *ThreadMirrorStore) GetCleanMeta(threadID string) (*domain.Thread, int64, bool) {
	if s == nil {
		return nil, 0, false
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasMeta || e.metaDirty {
		s.mu.RUnlock()
		return nil, 0, false
	}
	cp := cloneThread(e.thread)
	ver := e.stateVer
	s.mu.RUnlock()
	return &cp, ver, true
}

// StoreMeta records a freshly queried thread snapshot from PostgreSQL.
// If a remote invalidation arrived after startEpoch, the entry stays dirty.
func (s *ThreadMirrorStore) StoreMeta(thread *domain.Thread, stateVer int64, hashEventCount int, startEpoch uint64) {
	if s == nil || thread == nil {
		return
	}
	s.mu.Lock()
	e := s.ensureEntryLocked(thread.ID)
	e.thread = cloneThread(*thread)
	if stateVer >= e.stateVer {
		e.stateVer = stateVer
	}
	e.hashEventCount = hashEventCount
	e.hasMeta = true
	e.metaDirty = s.epoch != startEpoch
	s.mu.Unlock()
}

// GetHashHint returns the cached (lastHash, status, eventCount, ok) for optimistic hash CAS.
func (s *ThreadMirrorStore) GetHashHint(threadID string) (string, string, int, bool) {
	if s == nil {
		return "", "", 0, false
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasMeta || e.metaDirty {
		s.mu.RUnlock()
		return "", "", 0, false
	}
	h, st, cnt := e.thread.LastHash, string(e.thread.Status), e.hashEventCount
	s.mu.RUnlock()
	return h, st, cnt, true
}

// UpdateHash advances the cached hash, event count, integrity seal, and state_version after a committed write.
func (s *ThreadMirrorStore) UpdateHash(threadID, newHash string, eventCount int, sealJSON []byte, newVer int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok && e.hasMeta {
		e.thread.LastHash = newHash
		e.thread.HashEventCount = eventCount
		if len(sealJSON) > 0 {
			e.thread.IntegritySeal = append([]byte(nil), sealJSON...)
		}
		e.hashEventCount = eventCount
		if newVer > e.stateVer {
			e.stateVer = newVer
		}
	}
	s.mu.Unlock()
}

// CheckSeenKey checks local idempotency memory.
// Returns (isDuplicate, authoritative): a positive hit is always authoritative,
// while a miss is authoritative ONLY when this Engine created the thread locally
// and no remote Engine has mutated it (seenKeysComplete && !metaDirty).
func (s *ThreadMirrorStore) CheckSeenKey(threadID, stepName, idempKey string) (isDup bool, authoritative bool) {
	if s == nil {
		return false, false
	}
	k := seenStepKey{stepName, idempKey}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok {
		s.mu.RUnlock()
		return false, false
	}
	if _, dup := e.seenKeys[k]; dup {
		s.mu.RUnlock()
		return true, true
	}
	auth := e.hasMeta && !e.metaDirty && e.seenKeysComplete
	s.mu.RUnlock()
	return false, auth
}

// RecordSeenKey marks (stepName, idempKey) as recorded on this thread.
func (s *ThreadMirrorStore) RecordSeenKey(threadID, stepName, idempKey string) {
	if s == nil || idempKey == "" {
		return
	}
	k := seenStepKey{stepName, idempKey}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok {
		if e.seenKeys == nil {
			e.seenKeys = make(map[seenStepKey]struct{})
		}
		e.seenKeys[k] = struct{}{}
	}
	s.mu.Unlock()
}

// HasExactRefs returns true if the clean mirror already contains every key/value in refs.
func (s *ThreadMirrorStore) HasExactRefs(threadID string, refs map[string]string) bool {
	if s == nil || len(refs) == 0 {
		return false
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasMeta || e.metaDirty {
		s.mu.RUnlock()
		return false
	}
	for k, v := range refs {
		if cur, exists := e.thread.Refs[k]; !exists || cur != v {
			s.mu.RUnlock()
			return false
		}
	}
	s.mu.RUnlock()
	return true
}

// MergeRefs updates cached refs and state_version after a committed ref write.
func (s *ThreadMirrorStore) MergeRefs(threadID string, refs map[string]string, newVer int64) {
	if s == nil || len(refs) == 0 {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok && e.hasMeta {
		if e.thread.Refs == nil {
			e.thread.Refs = make(map[string]string, len(refs))
		}
		for k, v := range refs {
			e.thread.Refs[k] = v
		}
		if newVer > e.stateVer {
			e.stateVer = newVer
		}
	}
	s.mu.Unlock()
}

// UpdateStatus updates cached thread status and terminal integrity seal after a committed transition.
func (s *ThreadMirrorStore) UpdateStatus(threadID string, status domain.ThreadStatus, at time.Time, sealJSON []byte, newVer int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok && e.hasMeta {
		e.thread.Status = status
		if len(sealJSON) > 0 {
			e.thread.IntegritySeal = append([]byte(nil), sealJSON...)
		}
		if status == domain.ThreadStatusCompleted && e.thread.CompletedAt == nil {
			t := at
			e.thread.CompletedAt = &t
		}
		if newVer > e.stateVer {
			e.stateVer = newVer
		}
	}
	s.mu.Unlock()
}

// GetCleanSteps returns a copy of the thread's rulebook step log if clean.
func (s *ThreadMirrorStore) GetCleanSteps(threadID string) ([]rulebook.Step, bool) {
	if s == nil {
		return nil, false
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasSteps || e.stepsDirty {
		s.mu.RUnlock()
		return nil, false
	}
	out := make([]rulebook.Step, len(e.steps))
	copy(out, e.steps)
	s.mu.RUnlock()
	return out, true
}

// GetStepsWatermark returns the cached (lastStepSeq, stepsCopy) for delta fetching.
func (s *ThreadMirrorStore) GetStepsWatermark(threadID string) (int64, []rulebook.Step) {
	if s == nil {
		return 0, nil
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasSteps {
		s.mu.RUnlock()
		return 0, nil
	}
	cp := make([]rulebook.Step, len(e.steps))
	copy(cp, e.steps)
	seq := e.lastStepSeq
	s.mu.RUnlock()
	return seq, cp
}

// StoreSteps stores the delta-synced step slice and marks steps clean only if
// no remote invalidation occurred while the query was in flight.
func (s *ThreadMirrorStore) StoreSteps(threadID string, lastSeq int64, steps []rulebook.Step, startEpoch uint64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	e := s.ensureEntryLocked(threadID)
	if !e.hasSteps || lastSeq >= e.lastStepSeq {
		cp := make([]rulebook.Step, len(steps))
		copy(cp, steps)
		e.steps = cp
		e.lastStepSeq = lastSeq
		e.hasSteps = true
		e.stepsDirty = s.epoch != startEpoch
	}
	s.mu.Unlock()
}

// AppendStep appends a step written by this Engine directly into its clean local mirror.
func (s *ThreadMirrorStore) AppendStep(threadID string, seq int64, step rulebook.Step, newVer int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	e, ok := s.entries[threadID]
	if ok && e.hasSteps && !e.stepsDirty && seq > e.lastStepSeq {
		e.steps = append(e.steps, step)
		if len(e.steps) > liveMaxRuleSteps {
			e.steps = e.steps[len(e.steps)-liveMaxRuleSteps:]
		}
		e.lastStepSeq = seq
		if newVer > e.stateVer {
			e.stateVer = newVer
		}
	} else if ok {
		e.stepsDirty = true
		if newVer > e.stateVer {
			e.stateVer = newVer
		}
	}
	s.mu.Unlock()
}

// Evict removes a thread entry completely (including seenKeys) after deletion.
func (s *ThreadMirrorStore) Evict(threadID string) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	s.epoch++
	delete(s.entries, threadID)
	s.mu.Unlock()
}

// MarkDirty flags a thread as modified by a remote Engine instance.
func (s *ThreadMirrorStore) MarkDirty(threadID string) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	s.epoch++
	if e, ok := s.entries[threadID]; ok {
		e.metaDirty = true
		e.stepsDirty = true
		e.denialsDirty = true
		e.omittedDirty = true
		e.nextStepsDirty = true
		e.accessDirty = true
		e.teamsDirty = true
		e.seenKeysComplete = false
	}
	s.mu.Unlock()
}

// MarkAllDirty flags all cached threads dirty (called after LISTEN reconnect).
func (s *ThreadMirrorStore) MarkAllDirty() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.epoch++
	for _, e := range s.entries {
		e.metaDirty = true
		e.stepsDirty = true
		e.denialsDirty = true
		e.omittedDirty = true
		e.nextStepsDirty = true
		e.accessDirty = true
		e.teamsDirty = true
		e.seenKeysComplete = false
	}
	s.mu.Unlock()
}

// GetCleanDenials returns a copy of cached denials if present and clean.
func (s *ThreadMirrorStore) GetCleanDenials(threadID string) ([]rulebook.StepDenial, bool) {
	if s == nil || threadID == "" {
		return nil, false
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasDenials || e.denialsDirty {
		s.mu.RUnlock()
		return nil, false
	}
	cp := make([]rulebook.StepDenial, len(e.denials))
	copy(cp, e.denials)
	s.mu.RUnlock()
	return cp, true
}

// StoreDenials caches a thread's coalesced denials if no remote invalidation occurred since startEpoch.
func (s *ThreadMirrorStore) StoreDenials(threadID string, denials []rulebook.StepDenial, startEpoch uint64) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	e := s.ensureEntryLocked(threadID)
	cp := make([]rulebook.StepDenial, len(denials))
	copy(cp, denials)
	e.denials = cp
	e.hasDenials = true
	e.denialsDirty = s.epoch != startEpoch
	s.mu.Unlock()
}

// ApplyLocalDenial coalesces a denial written by this Engine directly into its clean local mirror.
func (s *ThreadMirrorStore) ApplyLocalDenial(threadID string, denial rulebook.StepDenial, maxRows int) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok {
		applyDenialToEntryLocked(e, denial, maxRows)
	}
	s.mu.Unlock()
}

func canCoalesceDenial(prev, next rulebook.StepDenial) bool {
	return prev.Step == next.Step && prev.Rule == next.Rule && prev.Actor == next.Actor
}

func applyDenialToEntryLocked(e *threadMirrorEntry, denial rulebook.StepDenial, maxRows int) {
	if !e.hasDenials || e.denialsDirty {
		e.denialsDirty = true
		return
	}
	n := len(e.denials)
	if n > 0 && canCoalesceDenial(e.denials[n-1], denial) {
		e.denials[n-1].Count += max(denial.Count, 1)
		if denial.Message != "" {
			e.denials[n-1].Message = denial.Message
		}
		if denial.LastAt != "" {
			e.denials[n-1].LastAt = denial.LastAt
		}
		return
	}
	if denial.Count <= 0 {
		denial.Count = 1
	}
	e.denials = append(e.denials, denial)
	if maxRows > 0 && len(e.denials) > maxRows {
		e.denials = e.denials[len(e.denials)-maxRows:]
	}
}

// GetCleanOmittedSteps returns a copy of the thread's omittedSteps counter map if clean.
func (s *ThreadMirrorStore) GetCleanOmittedSteps(threadID string) (map[string]int64, bool) {
	if s == nil || threadID == "" {
		return nil, false
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasOmitted || e.omittedDirty {
		s.mu.RUnlock()
		return nil, false
	}
	cp := make(map[string]int64, len(e.omittedSteps))
	for k, v := range e.omittedSteps {
		cp[k] = v
	}
	s.mu.RUnlock()
	return cp, true
}

// StoreOmittedSteps caches the thread's omittedSteps counter map if no remote invalidation occurred since startEpoch.
func (s *ThreadMirrorStore) StoreOmittedSteps(threadID string, omitted map[string]int64, startEpoch uint64) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	e := s.ensureEntryLocked(threadID)
	cp := make(map[string]int64, len(omitted))
	for k, v := range omitted {
		cp[k] = v
	}
	e.omittedSteps = cp
	e.hasOmitted = true
	e.omittedDirty = s.epoch != startEpoch
	s.mu.Unlock()
}

func cloneNextStepsSlice(src []rulebook.NextStepExpectation) []rulebook.NextStepExpectation {
	cp := make([]rulebook.NextStepExpectation, len(src))
	for i, item := range src {
		cp[i] = item
		if len(item.Steps) > 0 {
			cp[i].Steps = append([]string(nil), item.Steps...)
		}
	}
	return cp
}

// GetCleanNextSteps returns a copy of the thread's pending nextSteps if clean.
func (s *ThreadMirrorStore) GetCleanNextSteps(threadID string) ([]rulebook.NextStepExpectation, bool) {
	if s == nil || threadID == "" {
		return nil, false
	}
	s.mu.RLock()
	e, ok := s.entries[threadID]
	if !ok || !e.hasNextSteps || e.nextStepsDirty {
		s.mu.RUnlock()
		return nil, false
	}
	cp := cloneNextStepsSlice(e.nextSteps)
	s.mu.RUnlock()
	return cp, true
}

// StoreNextSteps caches the thread's pending nextSteps if no remote invalidation occurred since startEpoch.
func (s *ThreadMirrorStore) StoreNextSteps(threadID string, next []rulebook.NextStepExpectation, startEpoch uint64) {
	if s == nil || threadID == "" {
		return
	}
	s.mu.Lock()
	e := s.ensureEntryLocked(threadID)
	e.nextSteps = cloneNextStepsSlice(next)
	e.hasNextSteps = true
	e.nextStepsDirty = s.epoch != startEpoch
	s.mu.Unlock()
}
