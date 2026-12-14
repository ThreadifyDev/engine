package registry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"threadify-go/shared/teams"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (r *Runtime) initializeStore(ctx context.Context) error {
	if r.pool == nil {
		return errors.New("Registry usage accounting requires PostgreSQL")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := r.ensureRegistrySchemaAndBinding(ctx, tx); err != nil {
		return err
	}
	if err := r.reconcileCompanyAndTeams(ctx, tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Runtime) ensureRegistrySchemaAndBinding(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('threadify:registry:schema',0))`); err != nil {
		return err
	}
	// No license key, plan, entitlement revision or quota values are persisted.
	_, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS threadify_registry_binding (
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton), account_id text NOT NULL, company_id text NOT NULL);
 CREATE TABLE IF NOT EXISTS threadify_registry_projection (singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton), epoch text NOT NULL, revision bigint NOT NULL);
 CREATE TABLE IF NOT EXISTS threadify_registry_delegations(nonce text PRIMARY KEY, expires_at timestamptz NOT NULL);
 CREATE TABLE IF NOT EXISTS threadify_registry_usage (
 account_id text NOT NULL, metric text NOT NULL, bucket_start timestamptz NOT NULL, bucket_seconds bigint NOT NULL, count bigint NOT NULL DEFAULT 0,
 PRIMARY KEY(account_id,metric,bucket_start,bucket_seconds));
 CREATE TABLE IF NOT EXISTS threadify_registry_outbox (
 report_id text PRIMARY KEY, account_id text NOT NULL, installation_id text NOT NULL, metric text NOT NULL, bucket_start timestamptz NOT NULL, bucket_seconds bigint NOT NULL, count bigint NOT NULL);`)
	if err != nil {
		return fmt.Errorf("initialize Registry accounting: %w", err)
	}
	if _, err = tx.Exec(ctx, `INSERT INTO threadify_registry_binding(singleton,account_id,company_id) VALUES(true,$1,$2) ON CONFLICT DO NOTHING`, r.accountID, r.cfg.CompanyID); err != nil {
		return err
	}
	var account, company string
	if err = tx.QueryRow(ctx, `SELECT account_id,company_id FROM threadify_registry_binding WHERE singleton=true FOR UPDATE`).Scan(&account, &company); err != nil {
		return err
	}
	if account != r.accountID || company != r.cfg.CompanyID {
		return errors.New("database is already bound to another Registry account or company")
	}
	return nil
}

func (r *Runtime) reconcileCompanyAndTeams(ctx context.Context, tx pgx.Tx) error {
	name, placeholder := companyNames(r.snapshot)
	if _, err := tx.Exec(ctx, `INSERT INTO companies(id,name) VALUES($1,$2) ON CONFLICT(id) DO NOTHING`, r.cfg.CompanyID, name); err != nil {
		return fmt.Errorf("reconcile Registry company: %w", err)
	}
	if err := renamePlaceholderCompany(ctx, tx, r.cfg.CompanyID, name, placeholder); err != nil {
		return fmt.Errorf("reconcile Registry company name: %w", err)
	}
	var hasTeams bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('teams') IS NOT NULL`).Scan(&hasTeams); err != nil {
		return fmt.Errorf("check teams table: %w", err)
	}
	if !hasTeams {
		return nil
	}
	r.hasTeamsTable.Store(true)
	if _, err := teams.EnsureDefault(ctx, tx, r.cfg.CompanyID); err != nil {
		return fmt.Errorf("reconcile Registry default team: %w", err)
	}
	if err := teams.SyncDefaultName(ctx, tx, r.cfg.CompanyID, name, "Default", placeholder); err != nil {
		return fmt.Errorf("reconcile Registry default team name: %w", err)
	}
	return nil
}

// companyNames returns the company name for an account, from the name given at
// signup, and the placeholder older Engines used before they read that name.
// Registry sends the signup name as "<name> Workspace".
func companyNames(s Snapshot) (name, placeholder string) {
	placeholder = "Threadify " + s.Email
	name = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(s.WorkspaceName), " Workspace"))
	if name == "" {
		return placeholder, placeholder
	}
	return name, placeholder
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// renamePlaceholderCompany replaces only the generated placeholder, so a name an
// administrator has set is never overwritten.
func renamePlaceholderCompany(ctx context.Context, db execer, companyID, name, placeholder string) error {
	if name == placeholder {
		return nil
	}
	_, err := db.Exec(ctx, `UPDATE companies SET name=$2, updated_at=NOW() WHERE id=$1 AND name=$3`, companyID, name, placeholder)
	return err
}

// reconcileCompanyName applies a signup name that arrives after startup.
func (r *Runtime) reconcileCompanyName(ctx context.Context) error {
	if r == nil || r.pool == nil {
		return nil
	}
	r.mu.RLock()
	snapshot := r.snapshot
	r.mu.RUnlock()
	name, placeholder := companyNames(snapshot)
	if r.hasTeamsTable.Load() {
		teamName := teams.DefaultName(name)
		candidates := make([]string, 0, 2)
		for _, prev := range []string{"Default", placeholder} {
			if p := strings.TrimSpace(prev); p != "" && p != teamName {
				candidates = append(candidates, p)
			}
		}
		_, err := r.pool.Exec(ctx, `
			WITH upd_c AS (
				UPDATE companies
				   SET name = $2, updated_at = NOW()
				 WHERE $2 <> $3 AND id = $1 AND name = $3
			)
			UPDATE teams
			   SET name = $4, updated_at = NOW()
			 WHERE $4 <> '' AND company_id = $1 AND is_default = true AND name = ANY($5)`,
			r.cfg.CompanyID, name, placeholder, teamName, candidates,
		)
		return err
	}
	if err := renamePlaceholderCompany(ctx, r.pool, r.cfg.CompanyID, name, placeholder); err != nil {
		return err
	}
	var hasTeams bool
	if err := r.pool.QueryRow(ctx, `SELECT to_regclass('teams') IS NOT NULL`).Scan(&hasTeams); err != nil || !hasTeams {
		return err
	}
	r.hasTeamsTable.Store(true)
	return teams.SyncDefaultName(ctx, r.pool, r.cfg.CompanyID, name, "Default", placeholder)
}

type usageReservation struct {
	metric           string
	n, monthly, rate int64
}

func (r *Runtime) reserve(ctx context.Context, metric string, n, monthly, rate int64, now time.Time) error {
	return r.reserveMany(ctx, []usageReservation{{metric, n, monthly, rate}}, now)
}

var errOutboxEmpty = errors.New("Registry usage outbox is empty")

// FlushUsage drains bounded batches so normal traffic cannot accumulate behind
// a single 500-record-per-heartbeat delivery. Unacknowledged rows remain durable.
func (r *Runtime) FlushUsage(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if err := r.ProjectUsage(ctx); err != nil {
		return err
	}
	cycleCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := r.pool.Exec(cycleCtx, `DELETE FROM threadify_registry_delegations WHERE expires_at < NOW()`); err != nil {
		return err
	}
	for batch := 0; batch < 32; batch++ {
		err := r.flushUsageBatch(cycleCtx)
		if errors.Is(err, errOutboxEmpty) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) flushUsageBatch(ctx context.Context) error {
	if r == nil {
		return nil
	}
	// Lock pending reports through acknowledgement. Stable IDs make retries after
	// a lost HTTP response or failed commit safe at Registry.
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	reports, ids, err := r.loadPendingUsageReports(ctx, tx)
	if err != nil {
		return err
	}
	if len(reports) == 0 {
		return errOutboxEmpty
	}
	if err := r.deliverUsageReports(ctx, reports); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `
		WITH del_outbox AS (
			DELETE FROM threadify_registry_outbox WHERE report_id = ANY($1)
		)
		DELETE FROM threadify_registry_usage
		 WHERE bucket_seconds = 1 AND bucket_start < NOW() - interval '1 minute'`, ids); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Runtime) loadPendingUsageReports(ctx context.Context, tx pgx.Tx) ([]Report, []string, error) {
	rows, err := tx.Query(ctx, `SELECT report_id,metric,bucket_start,bucket_seconds,count FROM threadify_registry_outbox WHERE account_id=$1 AND installation_id=$2 ORDER BY bucket_start,report_id LIMIT 500 FOR UPDATE SKIP LOCKED`, r.accountID, r.cfg.InstallationID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	reports := []Report{}
	ids := []string{}
	for rows.Next() {
		var report Report
		if err = rows.Scan(&report.ReportID, &report.Metric, &report.BucketStart, &report.BucketSeconds, &report.Count); err != nil {
			return nil, nil, err
		}
		reports = append(reports, report)
		ids = append(ids, report.ReportID)
	}
	return reports, ids, rows.Err()
}

func (r *Runtime) deliverUsageReports(ctx context.Context, reports []Report) error {
	body := map[string]any{"reported_at": time.Now().UTC(), "installation_id": r.cfg.InstallationID, "version": "threadify", "build_hash": "", "reports": reports}
	var response struct {
		Status   string `json:"status"`
		Accepted *int64 `json:"accepted"`
	}
	if err := r.request(ctx, "POST", "/api/threadify/usage-reports", body, &response); err != nil {
		return err
	}
	// Zero is a valid duplicate retry, but a missing or impossible count is not
	// an acknowledgement and must never cause durable reports to be deleted.
	if response.Status != "ok" || response.Accepted == nil || *response.Accepted < 0 || *response.Accepted > int64(len(reports)) {
		return errors.New("Registry did not acknowledge usage")
	}
	return nil
}

// GuardProfileCreation must execute in the same transaction as profile insertion.
// An advisory lock serializes explicit and automatic profile creation globally.
// Existing profiles can still be updated when a limit has been reduced.
func GuardProfileCreation(ctx context.Context, tx pgx.Tx, companyID string, newCount int64) error {
	r := Default()
	if r == nil {
		return nil
	}
	if err := r.CheckCompany(companyID); err != nil {
		return err
	}
	s, snapErr := r.Snapshot()
	if snapErr != nil {
		// Still acquire the advisory lock before returning the snapshot error to match prior lock behavior.
		_, _ = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "threadify:profiles:"+companyID)
		return snapErr
	}
	if newCount <= 0 || s.Entitlements.EntityProfileLimit == -1 {
		_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "threadify:profiles:"+companyID)
		return err
	}
	count, err := lockAndCountCompanyProfiles(ctx, tx, companyID)
	if err != nil {
		return err
	}
	limit := s.Entitlements.EntityProfileLimit
	if newCount > limit || count > limit-newCount {
		return ErrLimit
	}
	return nil
}

func lockAndCountCompanyProfiles(ctx context.Context, tx pgx.Tx, companyID string) (int64, error) {
	// Pipeline the advisory lock and COUNT(*) in 1 network round-trip while keeping them as
	// 2 protocol Execute messages so COUNT(*) takes its snapshot AFTER the advisory lock is acquired.
	batch := &pgx.Batch{}
	batch.Queue(`SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "threadify:profiles:"+companyID)
	batch.Queue(`SELECT COUNT(*) FROM entity_profile WHERE company_id=$1`, companyID)
	br := tx.SendBatch(ctx, batch)
	_, lockErr := br.Exec()
	var count int64
	cntErr := br.QueryRow().Scan(&count)
	closeErr := br.Close()
	if lockErr != nil {
		return 0, lockErr
	}
	if cntErr != nil {
		return 0, cntErr
	}
	if closeErr != nil {
		return 0, closeErr
	}
	return count, nil
}
