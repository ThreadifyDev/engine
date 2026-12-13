package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
)

const usageBucketName = "THREADIFY_USAGE"

// usageState keeps cumulative observations, never plan limits or license secrets.
// A compacted KV update is both the admission decision and its durable usage record.
type usageState struct {
	Version      int                   `json:"version"`
	Epoch        string                `json:"epoch"`
	Account      string                `json:"account"`
	Installation string                `json:"installation"`
	Totals       map[string]usageTotal `json:"totals"`
	RateStart    int64                 `json:"rate_start"`
	RateCount    int64                 `json:"rate_count"`
}
type usageTotal struct {
	Metric  string `json:"metric"`
	Start   int64  `json:"start"`
	Seconds int64  `json:"seconds"`
	Count   int64  `json:"count"`
}
type usageBatchWaiter struct {
	ctx          context.Context
	reservations []usageReservation
	now          time.Time
	done         chan error
}

type usageMeter struct {
	kv             jetstream.KeyValue
	key, epoch     string
	admission      chan struct{}
	state          *usageState // Protected by admission; never sufficient to allow without CAS.
	revision       uint64
	batchMu        sync.Mutex
	batchRunning   bool
	batchQueue     []*usageBatchWaiter
	lastConflictNs atomic.Int64
	projectionMu   sync.Mutex
	projected      uint64
}

// EnableJetStream binds this runtime to the shared durable coordinator before
// serving traffic. Missing state after migration is an error, never a fresh quota.
func (r *Runtime) EnableJetStream(ctx context.Context, js jetstream.JetStream) error {
	if r == nil || js == nil {
		return errors.New("JetStream is required for usage accounting")
	}
	if r.meter.Load() != nil {
		return errors.New("JetStream usage is already initialized")
	}
	kv, err := openUsageKV(ctx, js)
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(r.accountID + ":" + r.cfg.InstallationID))
	meter := &usageMeter{kv: kv, key: hex.EncodeToString(digest[:]), admission: make(chan struct{}, 1)}
	if err := r.bindUsageMeter(ctx, meter); err != nil {
		return err
	}
	if !r.meter.CompareAndSwap(nil, meter) {
		return errors.New("JetStream usage initialized concurrently")
	}
	return nil
}

func openUsageKV(ctx context.Context, js jetstream.JetStream) (jetstream.KeyValue, error) {
	kv, err := js.KeyValue(ctx, usageBucketName)
	if errors.Is(err, jetstream.ErrBucketNotFound) {
		kv, err = js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: usageBucketName, Description: "Threadify durable usage counters", History: 1, Storage: jetstream.FileStorage})
		if err != nil {
			kv, err = js.KeyValue(ctx, usageBucketName)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("open usage KV: %w", err)
	}
	status, err := kv.Status(ctx)
	if err != nil {
		return nil, err
	}
	// Expiry/eviction or memory-only storage could silently replenish an allowance.
	cfg := status.Config()
	if cfg.Storage != jetstream.FileStorage || cfg.TTL != 0 {
		return nil, errors.New("usage KV requires file storage and no TTL")
	}
	return kv, nil
}

func (r *Runtime) bindUsageMeter(ctx context.Context, meter *usageMeter) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "threadify:usage:migration:"+meter.key); err != nil {
		return err
	}
	epoch, revision, initialized, err := loadUsageProjectionCheckpoint(ctx, tx)
	if err != nil {
		return err
	}
	entry, err := r.loadOrSeedUsageKVEntry(ctx, tx, meter.kv, meter.key, initialized)
	if err != nil {
		return err
	}
	state, err := r.decodeUsage(entry.Value(), "")
	if err != nil {
		return err
	}
	if err := validateUsageBinding(initialized, epoch, revision, state.Epoch, entry.Revision()); err != nil {
		return err
	}
	if err := r.verifyUsageStateAgainstSQL(ctx, tx, state); err != nil {
		return err
	}
	if err := finalizeUsageProjection(ctx, tx, meter, state.Epoch, revision, initialized); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	meter.state, meter.revision = &state, entry.Revision()
	return nil
}

func loadUsageProjectionCheckpoint(ctx context.Context, tx pgx.Tx) (string, int64, bool, error) {
	var epoch string
	var revision int64
	// Keep the checkpoint and following KV read consistent with a concurrent projector.
	err := tx.QueryRow(ctx, `SELECT epoch,revision FROM threadify_registry_projection WHERE singleton=true FOR UPDATE`).Scan(&epoch, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return epoch, revision, true, nil
}

func (r *Runtime) loadOrSeedUsageKVEntry(ctx context.Context, tx pgx.Tx, kv jetstream.KeyValue, key string, initialized bool) (jetstream.KeyValueEntry, error) {
	entry, getErr := kv.Get(ctx, key)
	if getErr == nil {
		return entry, nil
	}
	if !errors.Is(getErr, jetstream.ErrKeyNotFound) {
		return nil, getErr
	}
	if initialized {
		return nil, errors.New("durable usage state is missing; restore the JetStream store before admitting traffic")
	}
	state, err := r.seedUsageStateFromSQL(ctx, tx)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(state)
	if _, err = kv.Create(ctx, key, raw); err != nil {
		return nil, err
	}
	return kv.Get(ctx, key)
}

func (r *Runtime) seedUsageStateFromSQL(ctx context.Context, tx pgx.Tx) (usageState, error) {
	state := usageState{Version: 1, Epoch: newID(), Account: r.accountID, Installation: r.cfg.InstallationID, Totals: map[string]usageTotal{}}
	// The one-time migration imports existing usage and keeps unsent reports intact.
	rows, err := tx.Query(ctx, `SELECT metric,bucket_start,bucket_seconds,count FROM threadify_registry_usage WHERE account_id=$1`, r.accountID)
	if err != nil {
		return state, err
	}
	defer rows.Close()
	for rows.Next() {
		var total usageTotal
		var start time.Time
		if err = rows.Scan(&total.Metric, &start, &total.Seconds, &total.Count); err != nil {
			return state, err
		}
		total.Start = start.Unix()
		if total.Seconds != 1 {
			state.Totals[totalKey(total)] = total
			continue
		}
		if total.Metric == InputRequests && total.Start > state.RateStart {
			state.RateStart = total.Start
			state.RateCount = total.Count
		}
	}
	return state, rows.Err()
}

func validateUsageBinding(initialized bool, dbEpoch string, dbRevision int64, kvEpoch string, kvRevision uint64) error {
	if !initialized {
		return nil
	}
	if kvEpoch != dbEpoch {
		return errors.New("usage state generation differs from database binding")
	}
	// An old broker backup must not undo a newer durable SQL checkpoint.
	if kvRevision < uint64(dbRevision) {
		return errors.New("usage KV is older than its database checkpoint; restore current broker state")
	}
	return nil
}

func (r *Runtime) verifyUsageStateAgainstSQL(ctx context.Context, tx pgx.Tx, state usageState) error {
	rows, err := tx.Query(ctx, `SELECT metric,bucket_start,bucket_seconds,count FROM threadify_registry_usage WHERE account_id=$1 AND bucket_seconds>1`, r.accountID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var total usageTotal
		var start time.Time
		if err := rows.Scan(&total.Metric, &start, &total.Seconds, &total.Count); err != nil {
			return err
		}
		total.Start = start.Unix()
		if total.Count < 0 || state.Totals[totalKey(total)].Count < total.Count {
			return errors.New("usage KV is behind persisted counters; restore current broker state")
		}
	}
	return rows.Err()
}

func finalizeUsageProjection(ctx context.Context, tx pgx.Tx, meter *usageMeter, stateEpoch string, revision int64, initialized bool) error {
	meter.epoch = stateEpoch
	if initialized {
		meter.projected = uint64(revision)
		return nil
	}
	// Importing old counters creates no new reporting delta. If a prior startup
	// created KV but failed its DB commit, normal projection still computes deltas.
	_, err := tx.Exec(ctx, `INSERT INTO threadify_registry_projection(singleton,epoch,revision) VALUES(true,$1,0)`, stateEpoch)
	return err
}

func totalKey(total usageTotal) string {
	return total.Metric + ":" + strconv.FormatInt(total.Start, 10)
}

// decodeUsage rejects deleted, foreign, corrupt or replaced state before spending.
func (r *Runtime) decodeUsage(raw []byte, epoch string) (usageState, error) {
	var state usageState
	if json.Unmarshal(raw, &state) != nil || !r.validUsageStateHeader(state, epoch) {
		return state, errors.New("invalid durable usage state")
	}
	for key, total := range state.Totals {
		if err := validateUsageTotal(key, total); err != nil {
			return state, err
		}
	}
	return state, nil
}

func (r *Runtime) validUsageStateHeader(state usageState, epoch string) bool {
	if state.Version != 1 || state.Epoch == "" || state.Totals == nil {
		return false
	}
	if state.Account != r.accountID || state.Installation != r.cfg.InstallationID {
		return false
	}
	if state.RateStart < 0 || state.RateCount < 0 {
		return false
	}
	return epoch == "" || state.Epoch == epoch
}

func validateUsageTotal(key string, total usageTotal) error {
	if key != totalKey(total) || total.Count < 0 || total.Seconds <= 1 {
		return errors.New("invalid durable usage counter")
	}
	switch total.Metric {
	case InputBytes, OutputBytes, InputRequests, OutputMessages:
	default:
		return errors.New("invalid durable usage metric")
	}
	start := time.Unix(total.Start, 0).UTC()
	month := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	if !start.Equal(month) || total.Seconds != int64(month.AddDate(0, 1, 0).Sub(month)/time.Second) {
		return errors.New("invalid durable usage window")
	}
	return nil
}

func applyUsageReservations(state *usageState, reservations []usageReservation, now time.Time) error {
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	monthSeconds := int64(month.AddDate(0, 1, 0).Sub(month) / time.Second)
	for _, reservation := range reservations {
		total := usageTotal{Metric: reservation.metric, Start: month.Unix(), Seconds: monthSeconds}
		key := totalKey(total)
		total.Count = state.Totals[key].Count
		if exceedsQuotaLimit(total.Count, reservation.n, reservation.monthly) {
			return ErrLimit
		}
		if reservation.metric == InputRequests {
			if err := applyRateReservation(state, reservation, now); err != nil {
				return err
			}
		}
		total.Count += reservation.n
		state.Totals[key] = total
	}
	return nil
}

func exceedsQuotaLimit(current, delta, limit int64) bool {
	if delta < 0 || current > math.MaxInt64-delta {
		return true
	}
	return limit >= 0 && (delta > limit || current > limit-delta)
}

func applyRateReservation(state *usageState, reservation usageReservation, now time.Time) error {
	second := now.Unix()
	// Clock skew or a delayed writer cannot reset a newer replica's window.
	if second > state.RateStart {
		state.RateStart = second
		state.RateCount = 0
	}
	if exceedsQuotaLimit(state.RateCount, reservation.n, reservation.rate) {
		return ErrLimit
	}
	state.RateCount += reservation.n
	return nil
}

func usageBatchContext(waiters []*usageBatchWaiter) (context.Context, context.CancelFunc) {
	if len(waiters) == 1 {
		return waiters[0].ctx, func() {}
	}
	var latestDeadline time.Time
	allHaveDeadline := true
	for _, w := range waiters {
		dl, ok := w.ctx.Deadline()
		if !ok {
			allHaveDeadline = false
			break
		}
		if dl.After(latestDeadline) {
			latestDeadline = dl
		}
	}
	if allHaveDeadline && !latestDeadline.IsZero() {
		return context.WithDeadline(context.Background(), latestDeadline)
	}
	return context.WithTimeout(context.Background(), 10*time.Second)
}

// reserveMany performs no PostgreSQL work. Concurrent local callers coalesce into
// a single group-commit KV CAS Update via a non-trapping drain worker so high-concurrency
// bursts do 1 broker write instead of N sequential ones, every caller returns immediately
// when its own batch commits, and multi-replica CAS conflicts fold newly arrived waiters
// with micro-jitter instead of lockstep collisions.
func (r *Runtime) reserveMany(ctx context.Context, reservations []usageReservation, now time.Time) error {
	meter := r.meter.Load()
	if meter == nil {
		return errors.New("JetStream usage accounting is not initialized")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	w := &usageBatchWaiter{
		ctx:          ctx,
		reservations: reservations,
		now:          now,
		done:         make(chan error, 1),
	}

	meter.batchMu.Lock()
	meter.batchQueue = append(meter.batchQueue, w)
	startWorker := !meter.batchRunning
	if startWorker {
		meter.batchRunning = true
	}
	meter.batchMu.Unlock()

	if startWorker {
		go r.drainUsageBatches(meter)
	}

	select {
	case err := <-w.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runtime) drainUsageBatches(meter *usageMeter) {
	for {
		// When another Engine replica contended on the same KV key within the last 250ms,
		// briefly coalesce local micro-bursts (250µs) so each replica sends 1 batched CAS
		// update instead of dueling per-message CAS updates. Zero delay on single-replica runs.
		if conflictAt := meter.lastConflictNs.Load(); conflictAt > 0 && time.Now().UnixNano()-conflictAt < int64(250*time.Millisecond) {
			time.Sleep(250 * time.Microsecond)
		}

		meter.batchMu.Lock()
		if len(meter.batchQueue) == 0 {
			meter.batchRunning = false
			meter.batchMu.Unlock()
			return
		}
		batch := meter.batchQueue
		meter.batchQueue = nil
		meter.batchMu.Unlock()

		r.commitUsageBatch(meter, batch)
	}
}

func (r *Runtime) commitUsageBatch(meter *usageMeter, batch []*usageBatchWaiter) {
	live := filterLiveWaiters(batch)
	if len(live) == 0 {
		return
	}
	release, ok := acquireMeterAdmission(meter, live)
	if !ok {
		return
	}
	defer release()

	for attempt := 0; attempt < 256; attempt++ {
		if attempt > 0 {
			live = foldQueuedWaiters(meter, live)
		}
		live = filterLiveWaiters(live)
		if len(live) == 0 {
			return
		}
		nextLive, done := r.commitUsageAttempt(meter, live, attempt)
		if done {
			return
		}
		live = nextLive
	}
	notifyWaiters(live, errors.New("usage coordination contention exceeded retry budget"))
}

func filterLiveWaiters(waiters []*usageBatchWaiter) []*usageBatchWaiter {
	live := waiters[:0]
	for _, w := range waiters {
		if err := w.ctx.Err(); err != nil {
			w.done <- err
			continue
		}
		live = append(live, w)
	}
	return live
}

func acquireMeterAdmission(meter *usageMeter, live []*usageBatchWaiter) (func(), bool) {
	select {
	case meter.admission <- struct{}{}:
		return func() { <-meter.admission }, true
	case <-live[0].ctx.Done():
		if len(live) == 1 {
			live[0].done <- live[0].ctx.Err()
			return nil, false
		}
		meter.admission <- struct{}{}
		return func() { <-meter.admission }, true
	}
}

func foldQueuedWaiters(meter *usageMeter, live []*usageBatchWaiter) []*usageBatchWaiter {
	// Fold in any local waiters that arrived during a cross-replica CAS conflict
	// so they commit in this retry rather than triggering another CAS collision.
	meter.batchMu.Lock()
	if len(meter.batchQueue) > 0 {
		live = append(live, meter.batchQueue...)
		meter.batchQueue = nil
	}
	meter.batchMu.Unlock()
	return live
}

func notifyWaiters(waiters []*usageBatchWaiter, err error) {
	for _, w := range waiters {
		w.done <- err
	}
}

func (r *Runtime) commitUsageAttempt(meter *usageMeter, live []*usageBatchWaiter, attempt int) ([]*usageBatchWaiter, bool) {
	opCtx, cancel := usageBatchContext(live)
	if err := r.ensureMeterState(opCtx, meter); err != nil {
		cancel()
		notifyWaiters(live, err)
		return nil, true
	}
	cumState, accepted := applyBatchWaiters(meter.state, live)
	if len(accepted) == 0 {
		cancel()
		return nil, true
	}
	raw, err := json.Marshal(cumState)
	if err != nil {
		cancel()
		notifyWaiters(accepted, err)
		return nil, true
	}
	revision, err := meter.kv.Update(opCtx, meter.key, raw, meter.revision)
	cancel()
	if err == nil {
		meter.state, meter.revision = &cumState, revision
		notifyWaiters(accepted, nil)
		return nil, true
	}
	// An uncertain acknowledgement may have committed. Discard the cache so
	// the next caller reads the durable result instead of forgetting that debit.
	meter.state = nil
	if !errors.Is(err, jetstream.ErrKeyExists) {
		notifyWaiters(accepted, fmt.Errorf("reserve durable usage: %w", err))
		return nil, true
	}
	meter.lastConflictNs.Store(time.Now().UnixNano())
	// Micro-jitter breaks lockstep Get+Update collisions across Engine replicas.
	jitterCap := min(attempt+1, 6) * 150
	time.Sleep(time.Duration(50+rand.IntN(jitterCap)) * time.Microsecond)
	return accepted, false
}

func (r *Runtime) ensureMeterState(ctx context.Context, meter *usageMeter) error {
	if meter.state != nil {
		return nil
	}
	entry, err := meter.kv.Get(ctx, meter.key)
	if err != nil {
		return fmt.Errorf("load durable usage: %w", err)
	}
	state, err := r.decodeUsage(entry.Value(), meter.epoch)
	if err != nil {
		return err
	}
	meter.state, meter.revision = &state, entry.Revision()
	return nil
}

func applyBatchWaiters(base *usageState, live []*usageBatchWaiter) (usageState, []*usageBatchWaiter) {
	// Only an acknowledged revision is cached. Another process's write forces
	// a CAS conflict and reload before admission; this is not a local quota lease.
	cumState := *base
	cumState.Totals = maps.Clone(cumState.Totals)

	accepted := make([]*usageBatchWaiter, 0, len(live))
	for _, w := range live {
		cand := cumState
		cand.Totals = maps.Clone(cumState.Totals)
		if err := applyUsageReservations(&cand, w.reservations, w.now); err != nil {
			w.done <- err
			continue
		}
		cumState = cand
		accepted = append(accepted, w)
	}
	return cumState, accepted
}

// ProjectUsage checkpoints cumulative totals and reporting deltas in one SQL
// transaction. Revision and row locks make duplicate/out-of-order workers safe.
func (r *Runtime) ProjectUsage(ctx context.Context) error {
	meter := r.meter.Load()
	if meter == nil {
		return nil
	}
	meter.projectionMu.Lock()
	defer meter.projectionMu.Unlock()
	entry, err := meter.kv.Get(ctx, meter.key)
	if err != nil {
		return err
	}
	state, err := r.decodeUsage(entry.Value(), meter.epoch)
	if err != nil {
		return err
	}
	if entry.Revision() <= meter.projected {
		return nil
	}
	return r.projectUsageState(ctx, meter, state, entry.Revision())
}

func (r *Runtime) projectUsageState(ctx context.Context, meter *usageMeter, state usageState, entryRev uint64) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	epoch, revision, priorTotals, err := r.loadProjectionStateForUpdate(ctx, tx)
	if err != nil {
		return err
	}
	if epoch != state.Epoch {
		return errors.New("usage projection generation differs")
	}
	if entryRev <= uint64(revision) {
		meter.projected = uint64(revision)
		return nil
	}
	batch, err := r.buildProjectionBatch(state, priorTotals, entryRev)
	if err != nil {
		return err
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	meter.projected = entryRev
	return nil
}

func (r *Runtime) loadProjectionStateForUpdate(ctx context.Context, tx pgx.Tx) (string, int64, map[string]int64, error) {
	// Lock singleton projection AND fetch prior monthly totals in a single SQL round-trip.
	var epoch string
	var revision int64
	var priorJSON []byte
	err := tx.QueryRow(ctx, `
		WITH proj AS (
			SELECT epoch, revision
			FROM threadify_registry_projection
			WHERE singleton = true
			FOR UPDATE
		)
		SELECT proj.epoch,
		       proj.revision,
		       COALESCE((
		           SELECT jsonb_agg(jsonb_build_object(
		               'metric', u.metric,
		               'start', EXTRACT(EPOCH FROM u.bucket_start)::bigint,
		               'seconds', u.bucket_seconds,
		               'count', u.count
		           ))
		           FROM threadify_registry_usage u
		           WHERE u.account_id = $1 AND u.bucket_seconds > 1
		       ), '[]'::jsonb)
		FROM proj`,
		r.accountID,
	).Scan(&epoch, &revision, &priorJSON)
	if err != nil {
		return "", 0, nil, err
	}
	var priorRows []usageTotal
	if err := json.Unmarshal(priorJSON, &priorRows); err != nil {
		return "", 0, nil, err
	}
	priorTotals := make(map[string]int64, len(priorRows))
	for _, total := range priorRows {
		priorTotals[totalKey(total)] = total.Count
	}
	return epoch, revision, priorTotals, nil
}

func (r *Runtime) buildProjectionBatch(state usageState, priorTotals map[string]int64, entryRev uint64) (*pgx.Batch, error) {
	keys := make([]string, 0, len(state.Totals))
	for key := range state.Totals {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	batch := &pgx.Batch{}
	for _, key := range keys {
		total := state.Totals[key]
		prior := priorTotals[key]
		if prior < 0 || total.Count < prior {
			return nil, errors.New("usage projection would roll back a durable counter")
		}
		if delta := total.Count - prior; delta > 0 {
			start := time.Unix(total.Start, 0).UTC()
			batch.Queue(`INSERT INTO threadify_registry_usage(account_id,metric,bucket_start,bucket_seconds,count) VALUES($1,$2,$3,$4,$5) ON CONFLICT(account_id,metric,bucket_start,bucket_seconds) DO UPDATE SET count=EXCLUDED.count`, r.accountID, total.Metric, start, total.Seconds, total.Count)
			batch.Queue(`INSERT INTO threadify_registry_outbox(report_id,account_id,installation_id,metric,bucket_start,bucket_seconds,count) VALUES($1,$2,$3,$4,$5,$6,$7)`, newID(), r.accountID, r.cfg.InstallationID, total.Metric, start, total.Seconds, delta)
		}
	}
	if state.RateStart > 0 {
		batch.Queue(`INSERT INTO threadify_registry_usage(account_id,metric,bucket_start,bucket_seconds,count) VALUES($1,$2,$3,1,$4) ON CONFLICT(account_id,metric,bucket_start,bucket_seconds) DO UPDATE SET count=GREATEST(threadify_registry_usage.count,EXCLUDED.count)`, r.accountID, InputRequests, time.Unix(state.RateStart, 0).UTC(), state.RateCount)
	}
	batch.Queue(`UPDATE threadify_registry_projection SET revision=$1 WHERE singleton=true`, int64(entryRev))
	return batch, nil
}

// projectLoop runs independently of request admission and Registry heartbeats.
func (r *Runtime) projectLoop(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := r.ProjectUsage(bounded)
			cancel()
			if err != nil && ctx.Err() == nil {
				r.logProjectionError(err)
			}
		}
	}
}
