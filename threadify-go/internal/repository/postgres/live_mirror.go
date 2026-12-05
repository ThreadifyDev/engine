package postgres

import (
	"sync"
	"time"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

const liveMirrorMaxEntries = 8192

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
	seenKeys         map[string]struct{}
	seenKeysComplete bool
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
	if src.ContractID != nil {
		v := *src.ContractID
		cp.ContractID = &v
	}
	if src.ContractVersion != nil {
		v := *src.ContractVersion
		cp.ContractVersion = &v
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
		seenKeys: make(map[string]struct{}),
	}
	s.entries[threadID] = e
	return e
}

// SeedCreated caches a freshly created thread immediately after its creation
// transaction commits (0 steps, state_version=0, clean).
func (s *ThreadMirrorStore) SeedCreated(thread *domain.Thread) {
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
	if thread.ContractName != "" {
		e.steps = []rulebook.Step{}
		e.lastStepSeq = 0
		e.hasSteps = true
		e.stepsDirty = false
	}
	s.mu.Unlock()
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
	k := stepName + ":" + idempKey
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
	k := stepName + ":" + idempKey
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok {
		if e.seenKeys == nil {
			e.seenKeys = make(map[string]struct{})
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
func (s *ThreadMirrorStore) UpdateStatus(threadID, status string, at time.Time, sealJSON []byte, newVer int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[threadID]; ok && e.hasMeta {
		e.thread.Status = domain.ThreadStatus(status)
		if len(sealJSON) > 0 {
			e.thread.IntegritySeal = append([]byte(nil), sealJSON...)
		}
		if status == "completed" && e.thread.CompletedAt == nil {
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
		e.seenKeysComplete = false
	}
	s.mu.Unlock()
}
