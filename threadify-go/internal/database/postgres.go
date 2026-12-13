package database

import (
	"context"
	"fmt"
	shareddb "threadify-go/shared/database"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresDB struct {
	Pool *pgxpool.Pool
}

func NewPostgresDB(connString string, maxConns int) (*PostgresDB, error) {
	config, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("failed to configure database connection: %w", err)
	}

	config.MaxConns = int32(maxConns)
	if minConns := maxConns / 4; minConns > 0 {
		if minConns > 10 {
			minConns = 10
		}
		config.MinConns = int32(minConns)
	}

	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to database: %w", err)
	}

	if err := pool.Ping(context.Background()); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database ping failed: %w", err)
	}

	return &PostgresDB{Pool: pool}, nil
}

func (db *PostgresDB) Close() {
	db.Pool.Close()
}

func (db *PostgresDB) InitSchema(ctx context.Context) error {
	// Pin the session: acquiring and releasing a session advisory lock through
	// Pool.Exec can use different connections and leave the lock held forever.
	// Key 1 is arbitrary but must be the same across all callers.
	const lockKey = 1
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire schema connection: %w", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
		return fmt.Errorf("failed to acquire schema lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, "SELECT pg_advisory_unlock($1)", lockKey); err != nil {
			_ = conn.Conn().Close(unlockCtx)
		}
	}()
	schema := `
	CREATE TABLE IF NOT EXISTS agent_process_designs (
		id UUID PRIMARY KEY,
		company_id TEXT NOT NULL,
		user_id TEXT NOT NULL,
		body JSONB NOT NULL,
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	CREATE INDEX IF NOT EXISTS agent_process_designs_owner
		ON agent_process_designs(company_id,user_id,updated_at DESC);

	-- Contract -> rulebook rename (Dec 2026). Renames tables, columns,
	-- constraints, indexes and sequences still carrying the old name, then
	-- rewrites stored permission strings and metric definitions. Idempotent:
	-- once nothing is named contract, every step is a no-op.
	DO $$
	DECLARE r record;
	BEGIN
		FOR r IN SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p') AND c.relname LIKE '%contract%' LOOP
			IF to_regclass(quote_ident(replace(r.relname, 'contract', 'rulebook'))) IS NULL THEN
				EXECUTE format('ALTER TABLE %I RENAME TO %I', r.relname, replace(r.relname, 'contract', 'rulebook'));
			END IF;
		END LOOP;
		FOR r IN SELECT table_name, column_name FROM information_schema.columns
			WHERE table_schema = current_schema() AND column_name LIKE '%contract%' LOOP
			IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema()
				AND table_name = r.table_name AND column_name = replace(r.column_name, 'contract', 'rulebook')) THEN
				EXECUTE format('ALTER TABLE %I RENAME COLUMN %I TO %I', r.table_name, r.column_name, replace(r.column_name, 'contract', 'rulebook'));
			END IF;
		END LOOP;
		FOR r IN SELECT con.conname, cls.relname FROM pg_constraint con
			JOIN pg_class cls ON cls.oid = con.conrelid JOIN pg_namespace n ON n.oid = cls.relnamespace
			WHERE n.nspname = current_schema() AND con.conname LIKE '%contract%' LOOP
			IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE connamespace = (SELECT oid FROM pg_namespace WHERE nspname = current_schema())
				AND conname = replace(r.conname, 'contract', 'rulebook')) THEN
				EXECUTE format('ALTER TABLE %I RENAME CONSTRAINT %I TO %I', r.relname, r.conname, replace(r.conname, 'contract', 'rulebook'));
			END IF;
		END LOOP;
		FOR r IN SELECT c.relname, c.relkind FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = current_schema() AND c.relkind IN ('i', 'S', 'v', 'm') AND c.relname LIKE '%contract%' LOOP
			IF to_regclass(quote_ident(replace(r.relname, 'contract', 'rulebook'))) IS NULL THEN
				EXECUTE format(CASE r.relkind WHEN 'i' THEN 'ALTER INDEX %I RENAME TO %I' WHEN 'S' THEN 'ALTER SEQUENCE %I RENAME TO %I'
					WHEN 'v' THEN 'ALTER VIEW %I RENAME TO %I' ELSE 'ALTER MATERIALIZED VIEW %I RENAME TO %I' END,
					r.relname, replace(r.relname, 'contract', 'rulebook'));
			END IF;
		END LOOP;
		IF to_regclass('thread_access') IS NOT NULL THEN
			UPDATE thread_access SET permissions = ARRAY(SELECT regexp_replace(p, '^contract\.', 'rulebook.') FROM unnest(permissions) AS p)
			WHERE EXISTS (SELECT 1 FROM unnest(permissions) AS p WHERE p LIKE 'contract.%');
		END IF;
		IF to_regclass('metrics_template') IS NOT NULL THEN
			UPDATE metrics_template SET sql_content = regexp_replace(sql_content, 'contract', 'rulebook', 'g')
			WHERE sql_content LIKE '%contract%';
		END IF;

	END $$;

	-- Shared tables (also created by Web API for independence)
	CREATE TABLE IF NOT EXISTS companies (
		id VARCHAR(255) PRIMARY KEY,
		name VARCHAR(255) NOT NULL,
		industry VARCHAR(100),
		size VARCHAR(50),
		use_case TEXT,
		thread_retention_days INT NOT NULL DEFAULT 0 CHECK (thread_retention_days BETWEEN 0 AND 36500),
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		external_customer_id VARCHAR(255)
	);
	ALTER TABLE companies ADD COLUMN IF NOT EXISTS thread_retention_days INT NOT NULL DEFAULT 0;
	DO $$ BEGIN
		IF (SELECT count(*) FROM companies) > 1 THEN
			RAISE EXCEPTION 'this Engine supports one company; migrate extra company rows before upgrading';
		END IF;
	END $$;
	CREATE UNIQUE INDEX IF NOT EXISTS idx_companies_singleton ON companies ((true));
	DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='companies'::regclass AND conname='companies_thread_retention_days_check') THEN
			ALTER TABLE companies ADD CONSTRAINT companies_thread_retention_days_check CHECK (thread_retention_days BETWEEN 0 AND 36500);
		END IF;
	END $$;

	CREATE TABLE IF NOT EXISTS teams (
		id VARCHAR(255) PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		name VARCHAR(255) NOT NULL,
		slug VARCHAR(255) NOT NULL,
		description TEXT,
		is_default BOOLEAN NOT NULL DEFAULT false,
		created_by VARCHAR(255),
		deleted_at TIMESTAMP,
		deleted_by VARCHAR(255),
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		CHECK (NOT (is_default AND deleted_at IS NOT NULL))
	);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_teams_slug_active ON teams(slug) WHERE deleted_at IS NULL;
	CREATE UNIQUE INDEX IF NOT EXISTS idx_teams_one_default ON teams((true)) WHERE is_default;

	CREATE TABLE IF NOT EXISTS users (
		id VARCHAR(255) PRIMARY KEY,
		email VARCHAR(255) UNIQUE NOT NULL,
		company_id VARCHAR(255),
		team_id VARCHAR(255) REFERENCES teams(id),
		password_hash VARCHAR(255),
		auth_user_id VARCHAR(255),
		full_name VARCHAR(255),
		job_role VARCHAR(255),
		email_verified BOOLEAN DEFAULT FALSE,
		onboarding_completed BOOLEAN DEFAULT FALSE,
		first_instrumentation_done BOOLEAN DEFAULT FALSE,
		password_changed_at TIMESTAMP,
		last_login_at TIMESTAMP,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE
	);
	ALTER TABLE users ADD COLUMN IF NOT EXISTS auth_user_id VARCHAR(255);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_users_auth_user_id ON users(auth_user_id) WHERE auth_user_id IS NOT NULL;
	ALTER TABLE users ADD COLUMN IF NOT EXISTS team_id VARCHAR(255) REFERENCES teams(id);
	CREATE INDEX IF NOT EXISTS idx_users_team_id ON users(team_id);
	
	CREATE TABLE IF NOT EXISTS rulebooks (
		id UUID PRIMARY KEY,
		name VARCHAR(255) NOT NULL,
		company_id VARCHAR(255) NOT NULL,
		team_id VARCHAR(255) REFERENCES teams(id),
		description TEXT NOT NULL,
		content_hash VARCHAR(64),
		latest_version INT NOT NULL DEFAULT 1,
		owner_id VARCHAR(255) NOT NULL,
		is_public BOOLEAN NOT NULL DEFAULT FALSE,
		sharing VARCHAR(16) NOT NULL DEFAULT 'private',
		is_deleted BOOLEAN NOT NULL DEFAULT FALSE,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		FOREIGN KEY (company_id) REFERENCES companies(id)
	);
	
	-- Add company_id column if it doesn't exist (for existing databases)
	ALTER TABLE rulebooks ADD COLUMN IF NOT EXISTS company_id VARCHAR(255);
	ALTER TABLE rulebooks ADD COLUMN IF NOT EXISTS team_id VARCHAR(255) REFERENCES teams(id);
	CREATE INDEX IF NOT EXISTS idx_rulebooks_team_id ON rulebooks(team_id) WHERE is_deleted = false;

	-- Rulebook sharing (private | teams | engine)
	ALTER TABLE rulebooks ADD COLUMN IF NOT EXISTS sharing VARCHAR(16) NOT NULL DEFAULT 'private';
	DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid = 'rulebooks'::regclass AND conname = 'rulebooks_sharing_check') THEN
			ALTER TABLE rulebooks ADD CONSTRAINT rulebooks_sharing_check CHECK (sharing IN ('private', 'teams', 'engine'));
		END IF;
	END $$;

	CREATE TABLE IF NOT EXISTS rulebook_shares (
		rulebook_id UUID NOT NULL REFERENCES rulebooks(id) ON DELETE CASCADE,
		team_id     VARCHAR(255) NOT NULL REFERENCES teams(id),
		shared_by   VARCHAR(255),
		shared_at   TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (rulebook_id, team_id)
	);
	CREATE INDEX IF NOT EXISTS idx_rulebook_shares_team ON rulebook_shares(team_id);

	-- Rulebook deprecation (notice only)
	ALTER TABLE rulebooks ADD COLUMN IF NOT EXISTS deprecated_at TIMESTAMP;
	ALTER TABLE rulebooks ADD COLUMN IF NOT EXISTS deprecated_by VARCHAR(255);
	ALTER TABLE rulebooks ADD COLUMN IF NOT EXISTS deprecation_message TEXT;
	ALTER TABLE rulebooks ADD COLUMN IF NOT EXISTS deprecation_date DATE;

	-- Add live_version column and backfill once for existing rulebooks
	DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'rulebooks' AND column_name = 'live_version') THEN
			ALTER TABLE rulebooks ADD COLUMN live_version INT;
			UPDATE rulebooks SET live_version = latest_version WHERE is_deleted = false;
		END IF;
	END $$;
	
	-- Drop old constraint if it exists
	ALTER TABLE rulebooks DROP CONSTRAINT IF EXISTS unique_rulebook_name;
	DROP INDEX IF EXISTS idx_rulebooks_name_owner_active;
	
	-- Create partial unique index on (name, company_id) for non-deleted rulebooks
	CREATE UNIQUE INDEX IF NOT EXISTS idx_rulebooks_name_active
		ON rulebooks(name)
		WHERE is_deleted = false;

	CREATE TABLE IF NOT EXISTS rulebook_versions (
		id UUID PRIMARY KEY,
		version INT NOT NULL,
		content TEXT NOT NULL,
		source TEXT,
		content_hash VARCHAR(64) NOT NULL,
		rulebook_id UUID NOT NULL REFERENCES rulebooks(id) ON DELETE CASCADE,
		created_by VARCHAR(255) NOT NULL DEFAULT '',
		graph JSONB,
		status VARCHAR(32) NOT NULL DEFAULT 'live',
		origin VARCHAR(32) NOT NULL DEFAULT 'dashboard',
		git_commit VARCHAR(64),
		published_at TIMESTAMP,
		published_by VARCHAR(255),
		is_deleted BOOLEAN NOT NULL DEFAULT FALSE,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		CONSTRAINT unique_rulebook_version UNIQUE(rulebook_id, version)
	);

	DO $$ BEGIN
		IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'rulebook_versions' AND column_name = 'yaml_content') THEN
			IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'rulebook_versions' AND column_name = 'source') THEN
				ALTER TABLE rulebook_versions RENAME COLUMN yaml_content TO source;
			ELSE
				UPDATE rulebook_versions SET source = yaml_content WHERE source IS NULL;
				ALTER TABLE rulebook_versions DROP COLUMN yaml_content;
			END IF;
		END IF;
	END $$;
	ALTER TABLE rulebook_versions ADD COLUMN IF NOT EXISTS source TEXT;
	ALTER TABLE rulebook_versions ADD COLUMN IF NOT EXISTS status VARCHAR(32) NOT NULL DEFAULT 'live';
	ALTER TABLE rulebook_versions ADD COLUMN IF NOT EXISTS origin VARCHAR(32) NOT NULL DEFAULT 'dashboard';
	ALTER TABLE rulebook_versions ADD COLUMN IF NOT EXISTS git_commit VARCHAR(64);
	ALTER TABLE rulebook_versions ADD COLUMN IF NOT EXISTS published_at TIMESTAMP;
	ALTER TABLE rulebook_versions ADD COLUMN IF NOT EXISTS published_by VARCHAR(255);

	CREATE INDEX IF NOT EXISTS idx_rulebook_versions_rulebook_id ON rulebook_versions(rulebook_id);
	CREATE INDEX IF NOT EXISTS idx_rulebook_versions_graph ON rulebook_versions USING GIN (graph) WHERE graph IS NOT NULL;
	ALTER TABLE rulebook_versions ADD COLUMN IF NOT EXISTS expected_duration_ms BIGINT;

	CREATE TABLE IF NOT EXISTS rulebook_imports (
		id UUID PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL,
		importer_rulebook_id UUID NOT NULL REFERENCES rulebooks(id) ON DELETE CASCADE,
		importer_version INT NOT NULL,
		target_name VARCHAR(255) NOT NULL,
		pinned_version INT,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		CONSTRAINT unique_rulebook_import UNIQUE(importer_rulebook_id, importer_version, target_name)
	);
	CREATE INDEX IF NOT EXISTS idx_rulebook_imports_target ON rulebook_imports(company_id, target_name);

	CREATE TABLE IF NOT EXISTS threads (
		id VARCHAR(255) PRIMARY KEY,
		label VARCHAR(255),
		rulebook_id VARCHAR(255),
		rulebook_name VARCHAR(255),
		rulebook_version INT,
		owner_id VARCHAR(255),  -- Service account ID (threads are always created by service accounts)
		company_id VARCHAR(255) NOT NULL,  -- Required - every thread must belong to a company
		status VARCHAR(50) DEFAULT 'active',
		error TEXT,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		completed_at TIMESTAMP,
		closed_at TIMESTAMP,
		terminal_archived_at TIMESTAMP,
		FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE
	);

	-- Add missing columns for existing databases (migration safety)
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS label VARCHAR(255);
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS rulebook_name VARCHAR(255);
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS status VARCHAR(50) DEFAULT 'active';
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS completed_at TIMESTAMP;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS closed_at TIMESTAMP;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS terminal_archived_at TIMESTAMP;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS has_entity_refs BOOLEAN;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS last_hash VARCHAR(255) NOT NULL DEFAULT '';
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS hash_version VARCHAR(64) NOT NULL DEFAULT '';
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS hash_event_count INT NOT NULL DEFAULT 0;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS integrity_seal JSONB;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS success_order BIGINT NOT NULL DEFAULT 0;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS last_validated_success BIGINT NOT NULL DEFAULT 0;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS last_step_key VARCHAR(512) NOT NULL DEFAULT '';
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS state_version BIGINT NOT NULL DEFAULT 0;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS omitted_steps JSONB NOT NULL DEFAULT '{}'::jsonb;
	ALTER TABLE threads ADD COLUMN IF NOT EXISTS next_steps JSONB NOT NULL DEFAULT '[]'::jsonb;

	CREATE TABLE IF NOT EXISTS signing_keys (
		key_id VARCHAR(64) PRIMARY KEY,
		algorithm VARCHAR(64) NOT NULL,
		public_key JSONB NOT NULL,
		private_seed BYTEA,
		encrypted BOOLEAN NOT NULL DEFAULT false,
		status VARCHAR(32) NOT NULL DEFAULT 'active',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		retired_at TIMESTAMPTZ
	);
	CREATE INDEX IF NOT EXISTS idx_signing_keys_status ON signing_keys(status, created_at DESC);

	-- threads.owner_id is polymorphic (either service_accounts.id or users.id,
	-- matching thread_access.user_id), so drop legacy single-table FK constraints.
	DO $$
	BEGIN
		IF EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conname = 'threads_owner_id_fkey'
		) THEN
			ALTER TABLE threads DROP CONSTRAINT threads_owner_id_fkey;
		END IF;
	END $$;

	-- One company per Engine: index the actual lookup and sort keys.
	CREATE INDEX IF NOT EXISTS idx_threads_created ON threads(created_at DESC);
	CREATE INDEX IF NOT EXISTS idx_threads_status_created ON threads(status, created_at DESC);
	CREATE INDEX IF NOT EXISTS idx_threads_owner_created ON threads(owner_id, created_at DESC);
	CREATE INDEX IF NOT EXISTS idx_threads_rulebook_created ON threads(rulebook_name, created_at DESC);
	CREATE INDEX IF NOT EXISTS idx_threads_rulebook_version_created ON threads(rulebook_name, rulebook_version, created_at DESC);
	
	-- Partial index for non-active threads (completed/failed queries)
	CREATE INDEX IF NOT EXISTS idx_threads_status_completed 
		ON threads(status, created_at DESC) WHERE status != 'active';
	
	-- Keep rulebook_id index for backward compatibility
	CREATE INDEX IF NOT EXISTS idx_threads_rulebook_id ON threads(rulebook_id);
	

	-- Retained after thread deletion so delayed archival events cannot restore
	-- history that the company explicitly chose to remove.
	CREATE TABLE IF NOT EXISTS thread_retention_tombstones (
		thread_id VARCHAR(255) PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL,
		deleted_at TIMESTAMP NOT NULL DEFAULT NOW(),
		deleted_by VARCHAR(255),
		reason VARCHAR(32) NOT NULL DEFAULT 'retention',
		was_running BOOLEAN NOT NULL DEFAULT false
	);
	ALTER TABLE thread_retention_tombstones ADD COLUMN IF NOT EXISTS deleted_by VARCHAR(255);
	ALTER TABLE thread_retention_tombstones ADD COLUMN IF NOT EXISTS reason VARCHAR(32) NOT NULL DEFAULT 'retention';
	ALTER TABLE thread_retention_tombstones ADD COLUMN IF NOT EXISTS was_running BOOLEAN NOT NULL DEFAULT false;

	CREATE TABLE IF NOT EXISTS thread_refs (
		thread_id VARCHAR(255) NOT NULL,
		ref_key VARCHAR(255) NOT NULL,
		ref_value TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (thread_id, ref_key),
		FOREIGN KEY (thread_id) REFERENCES threads(id) ON DELETE CASCADE
	);

	CREATE INDEX IF NOT EXISTS idx_thread_refs_thread_id ON thread_refs(thread_id);
	CREATE INDEX IF NOT EXISTS idx_thread_refs_key ON thread_refs(ref_key);
	CREATE INDEX IF NOT EXISTS idx_thread_refs_value ON thread_refs(ref_value);
	CREATE INDEX IF NOT EXISTS idx_thread_refs_key_value ON thread_refs(ref_key, ref_value);
	
	-- Enhanced index for threadsByRef with date filtering
	CREATE INDEX IF NOT EXISTS idx_thread_refs_key_value_created 
		ON thread_refs(ref_key, ref_value, created_at DESC);
	
	CREATE INDEX IF NOT EXISTS idx_thread_refs_lookup_optimized 
		ON thread_refs(ref_key, ref_value, thread_id);

	-- Thread tags: normalised one-row-per-tag table for filtering and GROUP BY in metrics.
	-- Tags are immutable after thread creation.
	CREATE TABLE IF NOT EXISTS thread_tags (
		thread_id  VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		tag        TEXT         NOT NULL,
		company_id VARCHAR(255) NOT NULL,
		created_at TIMESTAMP    NOT NULL DEFAULT NOW(),
		PRIMARY KEY (thread_id, tag)
	);

	CREATE INDEX IF NOT EXISTS idx_thread_tags_tag ON thread_tags (tag);
	CREATE INDEX IF NOT EXISTS idx_thread_tags_tag         ON thread_tags (tag);

	CREATE TABLE IF NOT EXISTS thread_activities (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		thread_id TEXT NOT NULL,
		activity_type TEXT NOT NULL,
		step_id TEXT,
		actor TEXT NOT NULL,
		actor_service TEXT NOT NULL,
		payload JSONB NOT NULL,
		recorded_at TIMESTAMP NOT NULL DEFAULT NOW(),
		hash TEXT,
		prev_hash TEXT,
		content_hash TEXT,
		status TEXT,
		started_at TIMESTAMP,
		finished_at TIMESTAMP,
		metadata JSONB,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		FOREIGN KEY (thread_id) REFERENCES threads(id) ON DELETE CASCADE
	);

	-- Migration: Add foreign key constraint to thread_activities if it doesn't exist
	DO $$ 
	BEGIN
		IF NOT EXISTS (
			SELECT 1 FROM pg_constraint 
			WHERE conname = 'thread_activities_thread_id_fkey'
		) THEN
			ALTER TABLE thread_activities 
				ADD CONSTRAINT thread_activities_thread_id_fkey 
				FOREIGN KEY (thread_id) REFERENCES threads(id) ON DELETE CASCADE;
		END IF;
	END $$;

	-- Migration: Add content_hash column if it doesn't exist (for existing databases)
	ALTER TABLE thread_activities ADD COLUMN IF NOT EXISTS content_hash TEXT;
	
	-- Migration: Add metadata column if it doesn't exist (for SDK metadata from threadify_metadata)
	ALTER TABLE thread_activities ADD COLUMN IF NOT EXISTS metadata JSONB;

	CREATE INDEX IF NOT EXISTS idx_thread_activities_thread_id ON thread_activities(thread_id, recorded_at DESC);
	CREATE INDEX IF NOT EXISTS idx_thread_activities_activity_type ON thread_activities(activity_type);
	CREATE INDEX IF NOT EXISTS idx_thread_activities_step_id ON thread_activities(step_id) WHERE step_id IS NOT NULL;
	CREATE INDEX IF NOT EXISTS idx_thread_activities_actor ON thread_activities(actor, recorded_at DESC);
	CREATE INDEX IF NOT EXISTS idx_thread_activities_service ON thread_activities(actor_service, recorded_at DESC);
	CREATE INDEX IF NOT EXISTS idx_thread_activities_payload_gin ON thread_activities USING gin(payload);
	CREATE INDEX IF NOT EXISTS idx_thread_activities_prev_hash ON thread_activities(prev_hash);
	CREATE INDEX IF NOT EXISTS idx_thread_activities_hash ON thread_activities(hash) WHERE hash IS NOT NULL AND hash <> '';
	CREATE INDEX IF NOT EXISTS idx_thread_activities_content_hash ON thread_activities(content_hash) WHERE content_hash IS NOT NULL;
	CREATE INDEX IF NOT EXISTS idx_thread_activities_status ON thread_activities(status);
	
	-- GIN index for metadata JSONB column (for efficient querying of SDK metadata)
	CREATE INDEX IF NOT EXISTS idx_thread_activities_metadata_gin 
		ON thread_activities USING gin(metadata) 
		WHERE metadata IS NOT NULL;
	
	-- Composite indexes for actor-based thread queries (critical for GraphQL performance)
	CREATE INDEX IF NOT EXISTS idx_thread_activities_actor_thread 
		ON thread_activities(actor, thread_id, recorded_at DESC);
	
	CREATE INDEX IF NOT EXISTS idx_thread_activities_service_thread 
		ON thread_activities(actor_service, thread_id, recorded_at DESC);
	
	-- JSONB indexes for hash verification queries (step-level verification)
	CREATE INDEX IF NOT EXISTS idx_thread_activities_step_name 
		ON thread_activities ((payload->>'step_name'));
	
	CREATE INDEX IF NOT EXISTS idx_thread_activities_idempotency_key 
		ON thread_activities ((payload->>'idempotency_key'));
	
	-- Composite index for step verification (thread_id + step_name + idempotency_key)
	CREATE INDEX IF NOT EXISTS idx_thread_activities_step_verification 
		ON thread_activities (thread_id, (payload->>'step_name'), (payload->>'idempotency_key'));

	CREATE TABLE IF NOT EXISTS thread_access (
		id SERIAL PRIMARY KEY,
		thread_id VARCHAR(255) NOT NULL,
		user_id VARCHAR(255) NOT NULL,
		roles JSONB NOT NULL,
		runtime_role TEXT,
		permissions TEXT[] DEFAULT '{}',
		granted_by VARCHAR(255),
		granted_at TIMESTAMP NOT NULL DEFAULT NOW(),
		revoked_at TIMESTAMP,
		status VARCHAR(50) DEFAULT 'active',
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		UNIQUE(thread_id, user_id)
	);

	-- Migrate existing scope data to runtime_role (if any)
	DO $$ 
	BEGIN
		-- Add runtime_role column if it doesn't exist
		IF NOT EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'thread_access' AND column_name = 'runtime_role'
		) THEN
			ALTER TABLE thread_access ADD COLUMN runtime_role TEXT;
		END IF;
		
		-- Migrate scope to runtime_role if scope column exists
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'thread_access' AND column_name = 'scope'
		) THEN
			UPDATE thread_access SET runtime_role = scope WHERE scope IS NOT NULL AND runtime_role IS NULL;
			ALTER TABLE thread_access DROP COLUMN scope;
		END IF;
		
		-- Add permissions column if it doesn't exist
		IF NOT EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'thread_access' AND column_name = 'permissions'
		) THEN
			ALTER TABLE thread_access ADD COLUMN permissions TEXT[] DEFAULT '{}';
		END IF;
	END $$;

	-- Add foreign key constraint for data integrity and query optimization
	DO $$ 
	BEGIN
		IF NOT EXISTS (
			SELECT 1 FROM pg_constraint 
			WHERE conname = 'fk_thread_access_thread'
		) THEN
			ALTER TABLE thread_access 
				ADD CONSTRAINT fk_thread_access_thread 
				FOREIGN KEY (thread_id) REFERENCES threads(id) ON DELETE CASCADE;
		END IF;
	END $$;

	-- Basic indexes
	CREATE INDEX IF NOT EXISTS idx_thread_access_user_id ON thread_access(user_id);
	CREATE INDEX IF NOT EXISTS idx_thread_access_status ON thread_access(status);
	
	-- GIN index for thread roles (JSONB array) - for querying by specific thread role
	CREATE INDEX IF NOT EXISTS idx_thread_access_roles_gin ON thread_access USING GIN (roles);
	
	-- Index for runtime_role (notification/permission scope)
	CREATE INDEX IF NOT EXISTS idx_thread_access_runtime_role ON thread_access(runtime_role) WHERE runtime_role IS NOT NULL;
	
	-- GIN index for permissions array - for efficient permission-based notification queries
	CREATE INDEX IF NOT EXISTS idx_thread_access_permissions_gin ON thread_access USING GIN (permissions);
	
	-- Drop old scope index if it exists
	DROP INDEX IF EXISTS idx_thread_access_scope;

	-- Composite indexes for efficient JOIN queries with threads table
	-- For user-based thread filtering: "show me all threads user X has access to"
	CREATE INDEX IF NOT EXISTS idx_thread_access_user_active_thread 
		ON thread_access(user_id, thread_id) 
		WHERE status = 'active';

	-- For thread-based user lookup: "who has access to thread Y"
	CREATE INDEX IF NOT EXISTS idx_thread_access_thread_active_user 
		ON thread_access(thread_id, user_id) 
		WHERE status = 'active';

	-- Covering index for access checks without table lookup (PostgreSQL 11+)
	-- INCLUDE clause adds columns to index without making them part of the key
	-- Drop old covering index with permissions
	DROP INDEX IF EXISTS idx_thread_access_user_thread_covering;
	
	-- Create new covering index with runtime_role instead of permissions
	CREATE INDEX IF NOT EXISTS idx_thread_access_user_thread_runtime_covering 
		ON thread_access(user_id, thread_id) 
		INCLUDE (runtime_role, roles, status) 
		WHERE status = 'active';

	-- Detailed validation history remains queryable indefinitely.
	CREATE TABLE IF NOT EXISTS thread_validations (
		validation_id VARCHAR(255) PRIMARY KEY,
		thread_id VARCHAR(255) NOT NULL,
		step_id VARCHAR(255) NOT NULL,
		step_name VARCHAR(255) NOT NULL,
		idempotency_key VARCHAR(255),
		timestamp TIMESTAMP NOT NULL,
		validations JSONB NOT NULL,
		overall_status VARCHAR(50) NOT NULL,
		has_critical_violation BOOLEAN NOT NULL,
		critical_count INTEGER NOT NULL,
		warning_count INTEGER NOT NULL,
		minor_count INTEGER NOT NULL,
		info_count INTEGER NOT NULL,
		total_validations INTEGER NOT NULL,
		created_at TIMESTAMP NOT NULL DEFAULT NOW()
	);

	CREATE INDEX IF NOT EXISTS idx_thread_validations_thread_id ON thread_validations(thread_id);
	CREATE INDEX IF NOT EXISTS idx_thread_validations_step_id ON thread_validations(step_id);
	CREATE INDEX IF NOT EXISTS idx_thread_validations_timestamp ON thread_validations(timestamp DESC);
	CREATE INDEX IF NOT EXISTS idx_thread_validations_status ON thread_validations(overall_status);
	CREATE INDEX IF NOT EXISTS idx_thread_validations_critical ON thread_validations(has_critical_violation) WHERE has_critical_violation = true;
	
	-- Composite index for GraphQL validationResults query (thread + step lookup)
	CREATE INDEX IF NOT EXISTS idx_thread_validations_thread_step 
		ON thread_validations(thread_id, step_name, idempotency_key, timestamp DESC);

	-- Thread Notifications Table: Individual notifications from async validation system
	-- Stores full notification context (execution, validation, thread events)
	CREATE TABLE IF NOT EXISTS thread_notifications (
		notification_id VARCHAR(255) PRIMARY KEY,
		thread_id VARCHAR(255) NOT NULL,
		step_id VARCHAR(255) NOT NULL,
		step_name VARCHAR(255) NOT NULL,
		idempotency_key VARCHAR(255),
		
		-- Notification metadata
		source VARCHAR(50) NOT NULL,              -- 'execution', 'validation', 'thread'
		notification_type VARCHAR(100) NOT NULL,  -- 'step.success', 'rule.violated', etc.
		
		-- Status fields
		step_status VARCHAR(50),                  -- 'success', 'failed', 'error' (from SDK)
		validation_status VARCHAR(50),            -- 'passed', 'violated', 'none'
		
		-- Violation details (nullable for non-violation notifications)
		violation_type VARCHAR(100),
		severity VARCHAR(50),                     -- 'critical', 'warning', 'info', 'major', 'minor'
		message TEXT NOT NULL,
		details JSONB,
		
		-- Timestamps
		timestamp TIMESTAMP NOT NULL,
		created_at TIMESTAMP NOT NULL DEFAULT NOW()
	);

	-- Indexes for common query patterns
	CREATE INDEX IF NOT EXISTS idx_thread_notifications_thread ON thread_notifications(thread_id, timestamp DESC);
	CREATE INDEX IF NOT EXISTS idx_thread_notifications_step ON thread_notifications(step_id);
	CREATE INDEX IF NOT EXISTS idx_thread_notifications_source ON thread_notifications(thread_id, source);
	CREATE INDEX IF NOT EXISTS idx_thread_notifications_severity ON thread_notifications(thread_id, severity) WHERE severity IS NOT NULL;
	CREATE INDEX IF NOT EXISTS idx_thread_notifications_type ON thread_notifications(notification_type);
	
	-- Composite index for filtered queries (e.g., critical violations for a thread)
	CREATE INDEX IF NOT EXISTS idx_thread_notifications_thread_severity 
		ON thread_notifications(thread_id, severity, timestamp DESC) WHERE severity IN ('critical', 'warning');

	-- Step Sub-Steps Table: Stores sub-steps for each parent step
	-- Sub-steps are granular operations within a step (e.g., validate_inventory, calculate_tax)
	-- Note: No FK constraint on thread_id to allow substeps to arrive before thread metadata
	CREATE TABLE IF NOT EXISTS step_substeps (
		id VARCHAR(255) PRIMARY KEY,
		thread_id VARCHAR(255) NOT NULL,
		step_id VARCHAR(255) NOT NULL,
		name VARCHAR(255) NOT NULL,
		status VARCHAR(50) NOT NULL,
		payload JSONB,
		recorded_at TIMESTAMP(6) NOT NULL,
		created_at TIMESTAMP(6) DEFAULT NOW()
	);

	-- Migration: Rename substep_name to name for existing databases
	DO $$ 
	BEGIN
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'step_substeps' AND column_name = 'substep_name'
		) THEN
			ALTER TABLE step_substeps RENAME COLUMN substep_name TO name;
		END IF;
	END $$;

	-- Drop FK constraint if it exists (for existing databases)
	ALTER TABLE step_substeps DROP CONSTRAINT IF EXISTS step_substeps_thread_id_fkey;

	-- Migration: Update timestamp columns to use microsecond precision
	DO $$ 
	BEGIN
		-- Update recorded_at column type
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'step_substeps' 
			AND column_name = 'recorded_at' 
			AND data_type = 'timestamp without time zone'
			AND datetime_precision IS DISTINCT FROM 6
		) THEN
			ALTER TABLE step_substeps ALTER COLUMN recorded_at TYPE TIMESTAMP(6);
		END IF;

		-- Update created_at column type
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'step_substeps' 
			AND column_name = 'created_at' 
			AND data_type = 'timestamp without time zone'
			AND datetime_precision IS DISTINCT FROM 6
		) THEN
			ALTER TABLE step_substeps ALTER COLUMN created_at TYPE TIMESTAMP(6);
		END IF;
	END $$;

	CREATE INDEX IF NOT EXISTS idx_substeps_step_id ON step_substeps(step_id);
	CREATE INDEX IF NOT EXISTS idx_substeps_thread_id ON step_substeps(thread_id);
	CREATE INDEX IF NOT EXISTS idx_substeps_recorded_at ON step_substeps(recorded_at DESC);

	-- Step State Table: Archived snapshots of step state
	-- This provides fast queries for historical step state without reconstructing from activities
	CREATE TABLE IF NOT EXISTS thread_successful_contexts (
  thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
  step_name VARCHAR(255) NOT NULL,
  step_id VARCHAR(255) NOT NULL,
  validation_order BIGINT NOT NULL,
  context JSONB NOT NULL,
  PRIMARY KEY(thread_id,step_name)
 );

 CREATE TABLE IF NOT EXISTS thread_step_states (
		id VARCHAR(255) PRIMARY KEY,           -- Step UUID
		thread_id VARCHAR(255) NOT NULL,       -- Thread UUID
		step_name VARCHAR(255) NOT NULL,       -- Step name (e.g., 'order_placed')
		idempotency_key VARCHAR(255) NOT NULL, -- Idempotency key for deduplication
		status VARCHAR(50) NOT NULL,           -- Step status: success, failed, error
		retry_count INT NOT NULL DEFAULT 0,    -- Number of retries
		actor_service VARCHAR(255),      						-- actor service from step activities
		latest_context JSONB,      												-- latest context from step activities
		first_seen_at TIMESTAMP(6) NOT NULL,      -- First time step was seen
		last_updated_at TIMESTAMP(6) NOT NULL,    -- Last update timestamp
		started_at TIMESTAMP(6),                  -- When step execution started
		finished_at TIMESTAMP(6),                 -- When step execution finished
		previous_step VARCHAR(255),            -- Previous step name for transition tracking
		actor VARCHAR(255),                    -- User who recorded this step (for .own permission filtering)
		created_at TIMESTAMP(6) NOT NULL DEFAULT NOW(),
		UNIQUE(thread_id, step_name, idempotency_key)
	);

	-- Add actor column if it doesn't exist (migration for existing databases)
	ALTER TABLE thread_step_states ADD COLUMN IF NOT EXISTS actor VARCHAR(255);
	
	-- Add actor_service and latest_context columns (migration for step state archival)
	ALTER TABLE thread_step_states ADD COLUMN IF NOT EXISTS actor_service VARCHAR(255);
	ALTER TABLE thread_step_states ADD COLUMN IF NOT EXISTS latest_context JSONB;
	
	-- Add started_at and finished_at columns (migration for timing data)
	ALTER TABLE thread_step_states ADD COLUMN IF NOT EXISTS started_at TIMESTAMP(6);
	ALTER TABLE thread_step_states ADD COLUMN IF NOT EXISTS finished_at TIMESTAMP(6);

	-- Migration: Update existing timestamp columns to use microsecond precision
	DO $$ 
	BEGIN
		-- Update first_seen_at column type
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'thread_step_states' 
			AND column_name = 'first_seen_at' 
			AND data_type = 'timestamp without time zone'
			AND datetime_precision IS DISTINCT FROM 6
		) THEN
			ALTER TABLE thread_step_states ALTER COLUMN first_seen_at TYPE TIMESTAMP(6);
		END IF;

		-- Update last_updated_at column type
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'thread_step_states' 
			AND column_name = 'last_updated_at' 
			AND data_type = 'timestamp without time zone'
			AND datetime_precision IS DISTINCT FROM 6
		) THEN
			ALTER TABLE thread_step_states ALTER COLUMN last_updated_at TYPE TIMESTAMP(6);
		END IF;

		-- Update started_at column type
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'thread_step_states' 
			AND column_name = 'started_at' 
			AND data_type = 'timestamp without time zone'
			AND datetime_precision IS DISTINCT FROM 6
		) THEN
			ALTER TABLE thread_step_states ALTER COLUMN started_at TYPE TIMESTAMP(6);
		END IF;

		-- Update finished_at column type
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'thread_step_states' 
			AND column_name = 'finished_at' 
			AND data_type = 'timestamp without time zone'
			AND datetime_precision IS DISTINCT FROM 6
		) THEN
			ALTER TABLE thread_step_states ALTER COLUMN finished_at TYPE TIMESTAMP(6);
		END IF;

		-- Update created_at column type
		IF EXISTS (
			SELECT 1 FROM information_schema.columns 
			WHERE table_name = 'thread_step_states' 
			AND column_name = 'created_at' 
			AND data_type = 'timestamp without time zone'
			AND datetime_precision IS DISTINCT FROM 6
		) THEN
			ALTER TABLE thread_step_states ALTER COLUMN created_at TYPE TIMESTAMP(6);
		END IF;
	END $$;

	-- CRITICAL: GraphQL thread.steps() query - most common access pattern
	CREATE INDEX IF NOT EXISTS idx_step_states_thread_step 
		ON thread_step_states(thread_id, step_name);

	-- For filtering steps by status within a thread
	CREATE INDEX IF NOT EXISTS idx_step_states_thread_status 
		ON thread_step_states(thread_id, status);

	-- For retry analysis and queries filtering by retry count
	CREATE INDEX IF NOT EXISTS idx_step_states_retry 
		ON thread_step_states(retry_count) 
		WHERE retry_count > 0;

	-- For time-based queries and ordering by last update
	CREATE INDEX IF NOT EXISTS idx_step_states_thread_updated 
		ON thread_step_states(thread_id, last_updated_at DESC);

	-- For status-based analytics across all threads
	CREATE INDEX IF NOT EXISTS idx_step_states_status_updated 
		ON thread_step_states(status, last_updated_at DESC);

	-- For actor-based filtering (external user .own permission)
	CREATE INDEX IF NOT EXISTS idx_step_states_thread_actor 
		ON thread_step_states(thread_id, actor)
		WHERE actor IS NOT NULL;

	-- Enhanced indexes for thread_activities to support GraphQL stepHistory query
	-- For stepHistory query with step_id filtering (critical performance!)
	CREATE INDEX IF NOT EXISTS idx_thread_activities_step_recorded 
		ON thread_activities(thread_id, step_id, recorded_at DESC)
		WHERE step_id IS NOT NULL;

	-- For activityType filtering in stepHistory
	CREATE INDEX IF NOT EXISTS idx_thread_activities_thread_type_recorded 
		ON thread_activities(thread_id, activity_type, recorded_at DESC);

	-- Partial index for linkedThread lookups in threadChain queries
	CREATE INDEX IF NOT EXISTS idx_thread_refs_linked_threads 
		ON thread_refs(ref_value, created_at DESC)
		WHERE ref_key LIKE 'linkedThread:%';

	-- ========================================
	-- NOTIFICATION QUERY OPTIMIZATION INDEXES
	-- ========================================
	-- These indexes optimize GraphQL notification queries from thread_activities
	-- where activity_type='validation_result'

	-- 1. Composite index for base notification query (thread_id + activity_type + timestamp)
	-- Covers: WHERE thread_id = ? AND activity_type = 'validation_result' ORDER BY recorded_at DESC
	CREATE INDEX IF NOT EXISTS idx_thread_activities_notifications 
		ON thread_activities(thread_id, activity_type, recorded_at DESC)
		WHERE activity_type = 'validation_result';

	-- 2. Expression indexes for frequently filtered JSONB fields
	-- Note: source is always 'validation' for archived notifications (execution is ephemeral)
	
	-- Severity filter (critical/warning/major/minor/info)
	CREATE INDEX IF NOT EXISTS idx_thread_activities_notif_severity 
		ON thread_activities(thread_id, (payload->>'severity'), recorded_at DESC)
		WHERE activity_type = 'validation_result';

	-- Notification type filter (rule.violated, rule.passed, etc.)
	CREATE INDEX IF NOT EXISTS idx_thread_activities_notif_type 
		ON thread_activities(thread_id, (payload->>'notification_type'), recorded_at DESC)
		WHERE activity_type = 'validation_result';

	-- 3. Step-based notification queries
	-- For filtering by step_id or step_name
	CREATE INDEX IF NOT EXISTS idx_thread_activities_notif_step 
		ON thread_activities(thread_id, step_id, recorded_at DESC)
		WHERE activity_type = 'validation_result' AND step_id IS NOT NULL;

	-- 5. GIN index on payload for flexible JSONB queries (already exists globally, but add partial for notifications)
	CREATE INDEX IF NOT EXISTS idx_thread_activities_notif_payload_gin 
		ON thread_activities USING gin(payload)
		WHERE activity_type = 'validation_result';

	-- ========================================
	-- POSTGRES LIVE-STATE TABLES
	-- ========================================
	ALTER TABLE thread_access ADD COLUMN IF NOT EXISTS updated_at TIMESTAMP;

	CREATE TABLE IF NOT EXISTS thread_role_assignments (
		thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		role VARCHAR(255) NOT NULL,
		user_id VARCHAR(255) NOT NULL,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (thread_id, role)
	);

	CREATE TABLE IF NOT EXISTS thread_live_steps (
		thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		seq BIGSERIAL NOT NULL,
		step_json JSONB NOT NULL,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (thread_id, seq)
	);

	CREATE TABLE IF NOT EXISTS thread_denials (
		thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		seq BIGSERIAL NOT NULL,
		step_name VARCHAR(255) NOT NULL,
		rule_name VARCHAR(255) NOT NULL,
		message TEXT NOT NULL DEFAULT '',
		actor VARCHAR(255) NOT NULL DEFAULT '',
		count INT NOT NULL DEFAULT 1,
		first_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		last_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		PRIMARY KEY (thread_id, seq)
	);
	CREATE INDEX IF NOT EXISTS idx_thread_denials_thread_seq ON thread_denials(thread_id, seq DESC);

	CREATE TABLE IF NOT EXISTS thread_live_step_states (
		thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		step_name VARCHAR(255) NOT NULL,
		idempotency_key VARCHAR(255) NOT NULL,
		latest_step_id VARCHAR(255) NOT NULL,
		status VARCHAR(50) NOT NULL,
		retry_count INT NOT NULL DEFAULT 0,
		first_seen_at TIMESTAMP(6) NOT NULL,
		last_updated_at TIMESTAMP(6) NOT NULL,
		previous_step VARCHAR(512) NOT NULL DEFAULT '',
		actor VARCHAR(255) NOT NULL DEFAULT '',
		PRIMARY KEY (thread_id, step_name, idempotency_key)
	);
	CREATE INDEX IF NOT EXISTS idx_thread_live_step_states_status
		ON thread_live_step_states(thread_id, status);

	CREATE TABLE IF NOT EXISTS thread_step_grants (
		thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		invocation_id VARCHAR(255) NOT NULL,
		step_name VARCHAR(255) NOT NULL,
		owner_id VARCHAR(255) NOT NULL,
		decision VARCHAR(32) NOT NULL,
		bound_step_id VARCHAR(255),
		grant_order BIGINT NOT NULL DEFAULT 0,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (thread_id, invocation_id)
	);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_thread_step_grants_active_step
		ON thread_step_grants(thread_id, step_name)
		WHERE decision = 'allowed';

	CREATE TABLE IF NOT EXISTS thread_step_validations (
		thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		step_id VARCHAR(255) NOT NULL,
		step_name VARCHAR(255) NOT NULL,
		invocation_id VARCHAR(255),
		decision VARCHAR(32) NOT NULL,
		payload JSONB NOT NULL,
		pending_state VARCHAR(32),
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (thread_id, step_id)
	);
	CREATE INDEX IF NOT EXISTS idx_thread_step_validations_pending
		ON thread_step_validations(thread_id)
		WHERE pending_state IS NOT NULL;

	CREATE TABLE IF NOT EXISTS thread_step_invocation_order (
		thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		step_name VARCHAR(255) NOT NULL,
		last_order BIGINT NOT NULL DEFAULT 0,
		PRIMARY KEY (thread_id, step_name)
	);

	DO $$ BEGIN
		IF to_regclass('otel_trace_correlations') IS NOT NULL AND to_regclass('thread_key_correlations') IS NULL THEN
			ALTER TABLE otel_trace_correlations RENAME TO thread_key_correlations;
		END IF;
		IF to_regclass('thread_key_correlations') IS NOT NULL THEN
			IF EXISTS (
				SELECT 1 FROM information_schema.columns
				WHERE table_schema = current_schema()
				  AND table_name = 'thread_key_correlations'
				  AND column_name = 'trace_id'
			) THEN
				ALTER TABLE thread_key_correlations RENAME COLUMN trace_id TO thread_key;
			END IF;
			ALTER TABLE thread_key_correlations ALTER COLUMN thread_key TYPE TEXT;
			ALTER TABLE thread_key_correlations DROP COLUMN IF EXISTS completed;
		END IF;
	END $$;

	CREATE TABLE IF NOT EXISTS thread_key_correlations (
		company_id VARCHAR(255) NOT NULL,
		thread_key TEXT NOT NULL,
		thread_id VARCHAR(255) NOT NULL DEFAULT '',
		lock_token VARCHAR(255),
		lock_expires_at TIMESTAMP,
		expires_at TIMESTAMP NOT NULL,
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (company_id, thread_key)
	);

	-- OpenTelemetry ingestion moved to the standalone threadify-otel bridge binary.
	DROP TABLE IF EXISTS otel_span_states;
	DROP TABLE IF EXISTS ingestion_rules_state;
	DROP TABLE IF EXISTS otel_team_ingestion_config;
	DROP TABLE IF EXISTS otel_operation_tallies;

	-- Browser steps are declared in code; dashboard input mappings were removed.
	DROP TABLE IF EXISTS browser_action_mappings_state;

	-- ========================================
	-- WEB API TABLES
	-- ========================================
	-- Tables specific to the Web API (authentication, service accounts, etc.)

	-- OTP codes table (for email verification)
	CREATE TABLE IF NOT EXISTS otp_codes (
		id VARCHAR(255) PRIMARY KEY,
		email VARCHAR(255) NOT NULL,
		code VARCHAR(255) NOT NULL,
		expires_at TIMESTAMP NOT NULL,
		verified BOOLEAN NOT NULL DEFAULT FALSE,
		invalidated BOOLEAN NOT NULL DEFAULT FALSE,
		attempt_count INTEGER NOT NULL DEFAULT 0,
		created_at TIMESTAMP NOT NULL DEFAULT NOW()
	);
	ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS invalidated BOOLEAN NOT NULL DEFAULT FALSE;
	ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS attempt_count INTEGER NOT NULL DEFAULT 0;

	CREATE INDEX IF NOT EXISTS idx_otp_codes_email ON otp_codes(email);
	CREATE INDEX IF NOT EXISTS idx_otp_codes_expires ON otp_codes(expires_at);
	CREATE INDEX IF NOT EXISTS idx_otp_codes_active ON otp_codes(email, verified, invalidated, expires_at, created_at DESC);

	-- Service accounts table (for API access)
	CREATE TABLE IF NOT EXISTS service_accounts (
		id VARCHAR(255) PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL,
		team_id VARCHAR(255) REFERENCES teams(id),
		name VARCHAR(255) NOT NULL,
		description TEXT,
		is_active BOOLEAN DEFAULT TRUE,
		last_used_at TIMESTAMP,
		created_by VARCHAR(255),
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE,
		FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL
	);
	ALTER TABLE service_accounts ADD COLUMN IF NOT EXISTS team_id VARCHAR(255) REFERENCES teams(id);
	CREATE INDEX IF NOT EXISTS idx_service_accounts_team_id ON service_accounts(team_id);

	-- Drop legacy single-table threads_owner_id_fkey if still present (owner_id may be a user or service account).
	DO $$
	BEGIN
		IF to_regclass('public.threads') IS NOT NULL AND EXISTS (
			SELECT 1 FROM pg_constraint
			WHERE conname = 'threads_owner_id_fkey'
		) THEN
			ALTER TABLE threads DROP CONSTRAINT threads_owner_id_fkey;
		END IF;
	END $$;


	-- API keys table (for service account authentication)
	CREATE TABLE IF NOT EXISTS api_keys (
		id VARCHAR(255) PRIMARY KEY,
		service_account_id VARCHAR(255),
		user_id VARCHAR(255),
		company_id VARCHAR(255) NOT NULL,
		key_hash VARCHAR(255) NOT NULL UNIQUE,
		key_prefix VARCHAR(20) NOT NULL,
		name VARCHAR(255),
		is_active BOOLEAN DEFAULT TRUE,
		expires_at TIMESTAMP,
		last_used_at TIMESTAMP,
		revoked_at TIMESTAMP,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		FOREIGN KEY (service_account_id) REFERENCES service_accounts(id) ON DELETE CASCADE,
		FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE SET NULL,
		FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE
	);

	-- Human API keys use user_id; a service account is optional for that principal type.
	ALTER TABLE api_keys ALTER COLUMN service_account_id DROP NOT NULL;

	CREATE INDEX IF NOT EXISTS idx_api_keys_service_account ON api_keys(service_account_id);
	CREATE INDEX IF NOT EXISTS idx_api_keys_user ON api_keys(user_id);
	CREATE INDEX IF NOT EXISTS idx_api_keys_hash ON api_keys(key_hash);

	-- User roles table (for RBAC)
	-- Engine uses principal_id/principal_type for polymorphism (users + service accounts)
	CREATE TABLE IF NOT EXISTS user_roles (
		principal_id VARCHAR(255) NOT NULL,
		principal_type VARCHAR(50) NOT NULL DEFAULT 'user',
		role_name VARCHAR(100) NOT NULL,
		assigned_by VARCHAR(255) NOT NULL,
		assigned_at TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (principal_id, role_name)
	);
	ALTER TABLE user_roles DROP COLUMN IF EXISTS id;

	CREATE INDEX IF NOT EXISTS idx_user_roles_principal ON user_roles(principal_id);
	CREATE INDEX IF NOT EXISTS idx_user_roles_type ON user_roles(principal_type);

	-- Team invitations table
	CREATE TABLE IF NOT EXISTS team_invitations (
		id VARCHAR(255) PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL,
		email VARCHAR(255) NOT NULL,
		role VARCHAR(50) NOT NULL,
		invited_by VARCHAR(255) NOT NULL,
		status VARCHAR(50) NOT NULL,
		token VARCHAR(500) UNIQUE NOT NULL,
		expires_at TIMESTAMP NOT NULL,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		accepted_at TIMESTAMP,
		accepted_by_user_id VARCHAR(255),
		FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE,
		FOREIGN KEY (invited_by) REFERENCES users(id),
		FOREIGN KEY (accepted_by_user_id) REFERENCES users(id)
	);
	CREATE INDEX IF NOT EXISTS idx_team_invitations_email ON team_invitations(email);
	CREATE INDEX IF NOT EXISTS idx_team_invitations_token ON team_invitations(token);
	CREATE INDEX IF NOT EXISTS idx_team_invitations_status_expires ON team_invitations(status, expires_at);

	-- ========================================
	-- TRIGGERS FOR AUTO-UPDATED TIMESTAMPS
	-- ========================================

	-- Create trigger function for updated_at (idempotent)
	CREATE OR REPLACE FUNCTION update_updated_at_column()
	RETURNS TRIGGER AS $$
	BEGIN
		NEW.updated_at = NOW();
		RETURN NEW;
	END;
	$$ language 'plpgsql';

	-- Apply triggers to all tables with updated_at column
	DROP TRIGGER IF EXISTS update_users_updated_at ON users;
	CREATE TRIGGER update_users_updated_at BEFORE UPDATE ON users
		FOR EACH ROW EXECUTE FUNCTION update_updated_at_column();

	DROP TRIGGER IF EXISTS update_companies_updated_at ON companies;
	CREATE TRIGGER update_companies_updated_at BEFORE UPDATE ON companies
		FOR EACH ROW EXECUTE FUNCTION update_updated_at_column();

	DROP TRIGGER IF EXISTS update_teams_updated_at ON teams;
	CREATE TRIGGER update_teams_updated_at BEFORE UPDATE ON teams
		FOR EACH ROW EXECUTE FUNCTION update_updated_at_column();

	DROP TRIGGER IF EXISTS update_service_accounts_updated_at ON service_accounts;
	CREATE TRIGGER update_service_accounts_updated_at BEFORE UPDATE ON service_accounts
		FOR EACH ROW EXECUTE FUNCTION update_updated_at_column();

	-- Add updated_at column to api_keys if it doesn't exist
	ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS updated_at TIMESTAMP NOT NULL DEFAULT NOW();

	DROP TRIGGER IF EXISTS update_api_keys_updated_at ON api_keys;
	CREATE TRIGGER update_api_keys_updated_at BEFORE UPDATE ON api_keys
		FOR EACH ROW EXECUTE FUNCTION update_updated_at_column();

	-- Agent AI Chat tables
	CREATE TABLE IF NOT EXISTS agent_conversations (
		id VARCHAR(255) PRIMARY KEY,
		user_id VARCHAR(255) NOT NULL,
		company_id VARCHAR(255) NOT NULL,
		title TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL,
		updated_at TIMESTAMP NOT NULL
	);

	-- Add message_count and token_count columns if they don't exist
	DO $$ 
	BEGIN
		IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='agent_conversations' AND column_name='message_count') THEN
			ALTER TABLE agent_conversations ADD COLUMN message_count INT DEFAULT 0;
		END IF;
		IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='agent_conversations' AND column_name='token_count') THEN
			ALTER TABLE agent_conversations ADD COLUMN token_count INT DEFAULT 0;
		END IF;
		IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='agent_conversations' AND column_name='parent_conversation_id') THEN
			ALTER TABLE agent_conversations ADD COLUMN parent_conversation_id VARCHAR(255);
		END IF;
	END $$;

	CREATE TABLE IF NOT EXISTS agent_messages (
		id VARCHAR(255) PRIMARY KEY,
		conversation_id VARCHAR(255) NOT NULL,
		role VARCHAR(50) NOT NULL,
		content TEXT,
		tool_calls TEXT,
		tool_call_id VARCHAR(255),
		created_at TIMESTAMP NOT NULL,
		FOREIGN KEY (conversation_id) REFERENCES agent_conversations(id) ON DELETE CASCADE
	);

	CREATE TABLE IF NOT EXISTS agent_context (
		id VARCHAR(255) PRIMARY KEY,
		conversation_id VARCHAR(255) NOT NULL,
		context_key VARCHAR(255) NOT NULL,
		context_value TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL,
		FOREIGN KEY (conversation_id) REFERENCES agent_conversations(id) ON DELETE CASCADE
	);

	CREATE INDEX IF NOT EXISTS idx_agent_messages_conversation ON agent_messages(conversation_id);
	CREATE INDEX IF NOT EXISTS idx_agent_conversations_user ON agent_conversations(user_id);
	CREATE INDEX IF NOT EXISTS idx_agent_context_conversation ON agent_context(conversation_id);

	-- Outbox Pattern tables
	CREATE TABLE IF NOT EXISTS outbox_events (
		id UUID PRIMARY KEY,
		type VARCHAR(255) NOT NULL,
		payload BYTEA NOT NULL,
		status VARCHAR(50) NOT NULL DEFAULT 'pending',
		retry_count INT DEFAULT 0,
		max_retries INT DEFAULT 5,
		next_run_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
		error_log TEXT,
		created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
		updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
	);

	CREATE INDEX IF NOT EXISTS idx_outbox_events_status_next_run 
		ON outbox_events(status, next_run_at) 
		WHERE status IN ('pending', 'failed');	

	ALTER TABLE outbox_events ADD COLUMN IF NOT EXISTS reference_id TEXT;
	CREATE INDEX IF NOT EXISTS idx_outbox_reference_id ON outbox_events(reference_id);

	CREATE TABLE IF NOT EXISTS entity_profile_type (
		id VARCHAR(255) PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL,
		team_id VARCHAR(255) REFERENCES teams(id),
		name VARCHAR(255) NOT NULL,
		type VARCHAR(255) NOT NULL,
		description TEXT,
		archived_at TIMESTAMP,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW(),
		FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE
	);
	ALTER TABLE entity_profile_type ADD COLUMN IF NOT EXISTS team_id VARCHAR(255) REFERENCES teams(id);
	CREATE INDEX IF NOT EXISTS idx_entity_profile_type_team_id ON entity_profile_type(team_id);


	DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_name = 'entity_profile_type'
        AND column_name = 'type'
        AND data_type != 'ARRAY'
    ) THEN
        ALTER TABLE entity_profile_type
            ALTER COLUMN type TYPE TEXT[] USING ARRAY[type];
    END IF;
END $$;

	ALTER TABLE entity_profile_type
    ALTER COLUMN type SET DEFAULT '{}';

	ALTER TABLE entity_profile_type ADD COLUMN IF NOT EXISTS slug VARCHAR(255);

	UPDATE entity_profile_type
	SET slug = LOWER(REPLACE(TRIM(name), ' ', '-'))
	WHERE slug IS NULL;

	ALTER TABLE entity_profile_type ADD COLUMN IF NOT EXISTS status VARCHAR(32) NOT NULL DEFAULT 'live';
	ALTER TABLE entity_profile_type ADD COLUMN IF NOT EXISTS latest_version INT NOT NULL DEFAULT 0;
	ALTER TABLE entity_profile_type ADD COLUMN IF NOT EXISTS live_version INT;
	ALTER TABLE entity_profile_type ADD COLUMN IF NOT EXISTS source TEXT;
	ALTER TABLE entity_profile_type ADD COLUMN IF NOT EXISTS compiled TEXT;
	ALTER TABLE entity_profile_type ADD COLUMN IF NOT EXISTS content_hash VARCHAR(64);


	CREATE TABLE IF NOT EXISTS entity_profile (
		id VARCHAR(255) PRIMARY KEY,
		ref_key VARCHAR(255) NOT NULL,
		company_id VARCHAR(255) NOT NULL,
		entity_profile_type_id VARCHAR(255) NOT NULL,
		name VARCHAR(255),
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		last_active_at TIMESTAMP NOT NULL DEFAULT NOW(),
		CONSTRAINT entity_profile_type_ref_key_key UNIQUE(entity_profile_type_id, ref_key),
		FOREIGN KEY (entity_profile_type_id) REFERENCES entity_profile_type(id) ON DELETE CASCADE,
		FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE
	);

	-- Migration: Drop unused intelligence consumer tables
	DROP TABLE IF EXISTS entity_partner_compatibility CASCADE;
	DROP TABLE IF EXISTS entity_profile_metrics CASCADE;
	CREATE TABLE IF NOT EXISTS metrics_template (
		id VARCHAR(255) PRIMARY KEY,
		company_id VARCHAR(255) REFERENCES companies(id) ON DELETE CASCADE,
		metrics_name VARCHAR(255) NOT NULL,
		sql_content TEXT NOT NULL,
		description TEXT,
		is_system BOOLEAN NOT NULL DEFAULT false,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW()
	);
	ALTER TABLE metrics_template ADD COLUMN IF NOT EXISTS company_id VARCHAR(255);
	ALTER TABLE metrics_template ADD COLUMN IF NOT EXISTS is_system BOOLEAN NOT NULL DEFAULT false;
	ALTER TABLE metrics_template ADD COLUMN IF NOT EXISTS description TEXT;
	ALTER TABLE metrics_template DROP CONSTRAINT IF EXISTS metrics_template_company_id_fkey;
	ALTER TABLE metrics_template ADD CONSTRAINT metrics_template_company_id_fkey FOREIGN KEY (company_id) REFERENCES companies(id) ON DELETE CASCADE;

	CREATE TABLE IF NOT EXISTS entity_profile_type_metrics (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		entity_profile_type_id VARCHAR(255) NOT NULL REFERENCES entity_profile_type(id) ON DELETE CASCADE,
		metrics_template_id VARCHAR(255) REFERENCES metrics_template(id) ON DELETE CASCADE,
		name VARCHAR(255),
		parameters JSONB NOT NULL DEFAULT '{}',
		created_at TIMESTAMP NOT NULL DEFAULT NOW()
	);

	-- Migration: Add name column if it doesn't exist (for existing databases)
	ALTER TABLE entity_profile_type_metrics ADD COLUMN IF NOT EXISTS name VARCHAR(255);

	-- Migration: Add custom_definition column for storing sentence-builder metric config
	ALTER TABLE entity_profile_type_metrics ADD COLUMN IF NOT EXISTS custom_definition JSONB;
	ALTER TABLE entity_profile_type_metrics ADD COLUMN IF NOT EXISTS metric_key VARCHAR(120);
	ALTER TABLE entity_profile_type_metrics ADD COLUMN IF NOT EXISTS query_ast JSONB;
	ALTER TABLE entity_profile_type_metrics ADD COLUMN IF NOT EXISTS unit VARCHAR(64);

	-- Rewrite legacy metric names only after older schemas gain these columns.
		UPDATE entity_profile_type_metrics SET
			query_ast = regexp_replace(query_ast::text, '"(thread\.)?contract(Version)?"', '"\1rulebook\2"', 'g')::jsonb,
			custom_definition = regexp_replace(custom_definition::text, '"(thread\.)?contract(Version)?"', '"\1rulebook\2"', 'g')::jsonb
		WHERE query_ast::text ~ '"(thread\.)?contract(Version)?"' OR custom_definition::text ~ '"(thread\.)?contract(Version)?"';

	CREATE TABLE IF NOT EXISTS entity_profile_type_versions (
		id VARCHAR(255) PRIMARY KEY,
		profile_type_id VARCHAR(255) NOT NULL REFERENCES entity_profile_type(id) ON DELETE CASCADE,
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		slug VARCHAR(255) NOT NULL,
		version INT NOT NULL,
		status VARCHAR(32) NOT NULL DEFAULT 'draft',
		origin VARCHAR(32) NOT NULL DEFAULT 'cli',
		git_commit VARCHAR(64),
		source TEXT NOT NULL DEFAULT '',
		compiled TEXT NOT NULL DEFAULT '',
		content_hash VARCHAR(64) NOT NULL,
		manifest JSONB NOT NULL,
		created_by VARCHAR(255),
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		published_by VARCHAR(255),
		published_at TIMESTAMPTZ,
		UNIQUE(profile_type_id, version)
	);
	CREATE INDEX IF NOT EXISTS idx_entity_profile_type_versions_company_slug
		ON entity_profile_type_versions(company_id, slug, version DESC);

	-- Migration: if the table was created with the old composite PK, upgrade it
	DO $$ BEGIN
		IF EXISTS (
			SELECT 1 FROM information_schema.table_constraints
			WHERE table_name = 'entity_profile_type_metrics'
			  AND constraint_name = 'entity_profile_type_metrics_pkey'
			  AND constraint_type = 'PRIMARY KEY'
		)
		AND NOT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = 'entity_profile_type_metrics' AND column_name = 'id'
		) THEN
			ALTER TABLE entity_profile_type_metrics DROP CONSTRAINT entity_profile_type_metrics_pkey;
			ALTER TABLE entity_profile_type_metrics ADD COLUMN id UUID DEFAULT gen_random_uuid();
			UPDATE entity_profile_type_metrics SET id = gen_random_uuid() WHERE id IS NULL;
			ALTER TABLE entity_profile_type_metrics ALTER COLUMN id SET NOT NULL;
			ALTER TABLE entity_profile_type_metrics ADD PRIMARY KEY (id);
		END IF;
	END $$;
	CREATE INDEX IF NOT EXISTS idx_ept_metrics_type_id ON entity_profile_type_metrics(entity_profile_type_id);

	-- ========================================
	-- TEAMS: THREAD MEMBERSHIP, HELPERS, BACKFILL
	-- ========================================
	CREATE TABLE IF NOT EXISTS thread_teams (
		thread_id VARCHAR(255) NOT NULL REFERENCES threads(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id),
		source VARCHAR(32) NOT NULL DEFAULT 'starter',
		added_at TIMESTAMP NOT NULL DEFAULT NOW(),
		PRIMARY KEY (thread_id, team_id)
	);
	CREATE INDEX IF NOT EXISTS idx_thread_teams_team_thread ON thread_teams(team_id, thread_id);

	CREATE OR REPLACE FUNCTION threadify_principal_team(p TEXT) RETURNS TEXT LANGUAGE sql STABLE AS $$
		SELECT team_id FROM service_accounts WHERE id = p
		UNION ALL
		SELECT team_id FROM users WHERE id = p
		LIMIT 1
	$$;

	CREATE OR REPLACE FUNCTION threadify_thread_in_teams(tid TEXT, teams TEXT[]) RETURNS BOOLEAN LANGUAGE sql STABLE AS $$
		SELECT EXISTS (
			SELECT 1 FROM thread_teams WHERE thread_id = tid AND team_id = ANY(teams)
		)
	$$;

	DO $$
	DECLARE
		v_company_id VARCHAR(255);
		v_company_name VARCHAR(255);
		v_default_team_id VARCHAR(255);
		v_inserted INTEGER;
	BEGIN
		SELECT id, COALESCE(NULLIF(BTRIM(name), ''), 'Default') INTO v_company_id, v_company_name FROM companies LIMIT 1;
		SELECT id INTO v_default_team_id FROM teams WHERE is_default = true LIMIT 1;

		IF v_company_id IS NOT NULL AND v_default_team_id IS NULL THEN
			INSERT INTO teams (id, company_id, name, slug, is_default)
			VALUES (gen_random_uuid()::text, v_company_id, v_company_name, 'default', true)
			ON CONFLICT DO NOTHING;
			SELECT id INTO v_default_team_id FROM teams WHERE is_default = true LIMIT 1;
		ELSIF v_default_team_id IS NOT NULL AND v_company_name IS NOT NULL AND v_company_name <> 'Default' THEN
			UPDATE teams
			SET name = v_company_name, updated_at = NOW()
			WHERE id = v_default_team_id AND name = 'Default';
		END IF;

		IF v_default_team_id IS NOT NULL THEN
			UPDATE users SET team_id = v_default_team_id WHERE team_id IS NULL;
			UPDATE service_accounts SET team_id = v_default_team_id WHERE team_id IS NULL;
			UPDATE rulebooks SET team_id = v_default_team_id WHERE team_id IS NULL;
			UPDATE entity_profile_type SET team_id = v_default_team_id WHERE team_id IS NULL;
		END IF;

		ALTER TABLE users ALTER COLUMN team_id SET NOT NULL;
		ALTER TABLE service_accounts ALTER COLUMN team_id SET NOT NULL;
		ALTER TABLE rulebooks ALTER COLUMN team_id SET NOT NULL;
		ALTER TABLE entity_profile_type ALTER COLUMN team_id SET NOT NULL;

		IF v_default_team_id IS NOT NULL THEN
			LOOP
				INSERT INTO thread_teams (thread_id, team_id, source)
				SELECT t.id, v_default_team_id, 'backfill'
				FROM threads t
				WHERE NOT EXISTS (
					SELECT 1 FROM thread_teams tt WHERE tt.thread_id = t.id
				)
				LIMIT 10000
				ON CONFLICT DO NOTHING;

				GET DIAGNOSTICS v_inserted = ROW_COUNT;
				EXIT WHEN v_inserted = 0;
			END LOOP;
		END IF;
	END $$;

	-- ========================================
	-- HOSTED JOBS (@threadify/jobs)
	-- ========================================
	CREATE TABLE IF NOT EXISTS jobs (
		id UUID PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id),
		name VARCHAR(255) NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		latest_version INT NOT NULL DEFAULT 1,
		live_version INT,
		is_deleted BOOLEAN NOT NULL DEFAULT false,
		created_by VARCHAR(255) NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_name_active ON jobs(company_id, name) WHERE is_deleted = false;
	CREATE INDEX IF NOT EXISTS idx_jobs_team_id ON jobs(team_id) WHERE is_deleted = false;

	CREATE TABLE IF NOT EXISTS job_versions (
		id UUID PRIMARY KEY,
		job_id UUID NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
		version INT NOT NULL,
		status VARCHAR(32) NOT NULL DEFAULT 'draft',
		source_ts TEXT NOT NULL DEFAULT '',
		compiled_js TEXT NOT NULL DEFAULT '',
		content_hash VARCHAR(64) NOT NULL DEFAULT '',
		origin VARCHAR(32) NOT NULL DEFAULT 'cli',
		git_commit VARCHAR(64),
		declared_steps_json JSONB NOT NULL DEFAULT '[]'::jsonb,
		created_by VARCHAR(255) NOT NULL DEFAULT '',
		published_by VARCHAR(255),
		published_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		UNIQUE(job_id, version)
	);
	CREATE INDEX IF NOT EXISTS idx_job_versions_wf_status ON job_versions(job_id, status);

	CREATE TABLE IF NOT EXISTS job_runs (
		id UUID PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id),
		job_id UUID NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
		job_name VARCHAR(255) NOT NULL,
		job_version INT NOT NULL,
		trigger_thread_id VARCHAR(255) NOT NULL,
		target_thread_id VARCHAR(255),
		trigger_type VARCHAR(64) NOT NULL,
		trigger_event_id VARCHAR(512) NOT NULL,
		trigger_payload_json JSONB NOT NULL DEFAULT '{}'::jsonb,
		causation_depth INT NOT NULL DEFAULT 0,
		status VARCHAR(32) NOT NULL DEFAULT 'queued',
		attempt_count INT NOT NULL DEFAULT 0,
		error TEXT NOT NULL DEFAULT '',
		started_at TIMESTAMPTZ,
		completed_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		UNIQUE(job_id, trigger_event_id)
	);
	CREATE INDEX IF NOT EXISTS idx_job_runs_company_created ON job_runs(company_id, created_at DESC);
	CREATE INDEX IF NOT EXISTS idx_job_runs_thread ON job_runs(trigger_thread_id, created_at DESC);
	CREATE INDEX IF NOT EXISTS idx_job_runs_wf_name ON job_runs(job_name, created_at DESC);
	-- Skipped runs for unknown jobs have no job_id; runs are keyed by
	-- (company, job name, trigger event) so every trigger records one row.
	ALTER TABLE job_runs ALTER COLUMN job_id DROP NOT NULL;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS trigger_context_json JSONB NOT NULL DEFAULT '{}'::jsonb;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS next_attempt_at TIMESTAMPTZ;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS lease_until TIMESTAMPTZ;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS kind VARCHAR(16) NOT NULL DEFAULT 'hosted';
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS output_json JSONB;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS deadline_at TIMESTAMPTZ;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS max_attempts INT NOT NULL DEFAULT 5;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS retry_backoff_ms INT NOT NULL DEFAULT 5000;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS lease_token UUID;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS worker_service VARCHAR(255) NOT NULL DEFAULT '';
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS worker_session_id VARCHAR(255) NOT NULL DEFAULT '';
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS worker_version VARCHAR(128) NOT NULL DEFAULT '';
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS version_mismatch BOOLEAN NOT NULL DEFAULT false;
	ALTER TABLE job_runs ADD COLUMN IF NOT EXISTS attempt_history_json JSONB NOT NULL DEFAULT '[]'::jsonb;
	CREATE UNIQUE INDEX IF NOT EXISTS idx_job_runs_trigger_event ON job_runs(company_id, job_name, trigger_event_id);
	CREATE INDEX IF NOT EXISTS idx_job_runs_due ON job_runs(status, next_attempt_at) WHERE status IN ('queued', 'running');
	CREATE INDEX IF NOT EXISTS idx_job_runs_deadline ON job_runs(deadline_at) WHERE status IN ('queued', 'running') AND deadline_at IS NOT NULL;
	CREATE INDEX IF NOT EXISTS idx_job_runs_target_thread ON job_runs(target_thread_id) WHERE target_thread_id IS NOT NULL;

	CREATE TABLE IF NOT EXISTS app_job_registrations (
		id UUID PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id),
		name VARCHAR(255) NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		service_name VARCHAR(255) NOT NULL,
		version VARCHAR(128) NOT NULL DEFAULT '',
		input_schema_json JSONB,
		schema_hash VARCHAR(64) NOT NULL DEFAULT '',
		timeout_ms INT NOT NULL DEFAULT 0,
		retry_attempts INT NOT NULL DEFAULT 0,
		retry_backoff_ms INT NOT NULL DEFAULT 0,
		first_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		UNIQUE (company_id, name, service_name)
	);
	CREATE INDEX IF NOT EXISTS idx_app_job_reg_company_name ON app_job_registrations(company_id, name);
	CREATE INDEX IF NOT EXISTS idx_app_job_reg_team ON app_job_registrations(team_id);

	CREATE TABLE IF NOT EXISTS job_run_steps (
		run_id UUID NOT NULL REFERENCES job_runs(id) ON DELETE CASCADE,
		seq INT NOT NULL,
		step_name VARCHAR(255) NOT NULL,
		idempotency_key VARCHAR(512) NOT NULL,
		status VARCHAR(32) NOT NULL,
		output_json JSONB,
		context_json JSONB,
		refs_json JSONB,
		error TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		PRIMARY KEY (run_id, seq)
	);

 CREATE TABLE IF NOT EXISTS nango_connections (
  company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
  team_id VARCHAR(255) NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  base_url TEXT NOT NULL,
  secret_key_ciphertext TEXT NOT NULL,
  webhook_signing_key_ciphertext TEXT NOT NULL DEFAULT '',
  webhooks_enabled BOOLEAN NOT NULL DEFAULT false,
  updated_by VARCHAR(255) NOT NULL DEFAULT '',
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (company_id, team_id)
 );
 CREATE TABLE IF NOT EXISTS nango_webhook_deliveries (
  company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
  team_id VARCHAR(255) NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
  digest TEXT NOT NULL,
  delivery_id UUID NOT NULL DEFAULT gen_random_uuid(),
  completed BOOLEAN NOT NULL DEFAULT false,
  received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (company_id, team_id, digest)
 );

	CREATE TABLE IF NOT EXISTS fused_connections (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
		engine_url TEXT NOT NULL,
		grpc_url TEXT NOT NULL DEFAULT '',
		app_family_id VARCHAR(255) NOT NULL DEFAULT '',
		app_name VARCHAR(255) NOT NULL DEFAULT '',
		active_version_id VARCHAR(255) NOT NULL DEFAULT '',
		active_version_label VARCHAR(255) NOT NULL DEFAULT '',
		execution_token_ciphertext TEXT NOT NULL DEFAULT '',
		execution_token_preview VARCHAR(64) NOT NULL DEFAULT '',
		oauth_client_id TEXT NOT NULL DEFAULT '',
		oauth_client_secret_ciphertext TEXT NOT NULL DEFAULT '',
		oauth_access_token_ciphertext TEXT NOT NULL DEFAULT '',
		oauth_refresh_token_ciphertext TEXT NOT NULL DEFAULT '',
		oauth_token_expires_at TIMESTAMPTZ,
		webhook_secret_ciphertext TEXT NOT NULL DEFAULT '',
		webhooks_enabled BOOLEAN NOT NULL DEFAULT false,
		cached_openapi_json JSONB,
		cached_webhooks_json JSONB,
		last_health_status VARCHAR(32) NOT NULL DEFAULT '',
		last_health_error TEXT NOT NULL DEFAULT '',
		last_health_checked_at TIMESTAMPTZ,
		created_by VARCHAR(255) NOT NULL DEFAULT '',
		updated_by VARCHAR(255) NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		UNIQUE(company_id, team_id)
	);
	CREATE INDEX IF NOT EXISTS idx_fused_connections_company ON fused_connections(company_id);

	CREATE TABLE IF NOT EXISTS fused_oauth_sessions (
		state VARCHAR(128) PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
		user_id VARCHAR(255) NOT NULL,
		engine_url TEXT NOT NULL,
		client_id TEXT NOT NULL,
		client_secret_ciphertext TEXT NOT NULL DEFAULT '',
		redirect_uri TEXT NOT NULL,
		code_verifier_ciphertext TEXT NOT NULL,
		expires_at TIMESTAMPTZ NOT NULL,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	);
	CREATE INDEX IF NOT EXISTS idx_fused_oauth_sessions_expires ON fused_oauth_sessions(expires_at);

	CREATE TABLE IF NOT EXISTS fused_event_mappings (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
		name VARCHAR(255) NOT NULL,
		service_slug VARCHAR(255) NOT NULL,
		event_name VARCHAR(255) NOT NULL,
		rulebook_name VARCHAR(255) NOT NULL DEFAULT '',
		step_name VARCHAR(255) NOT NULL DEFAULT '',
		thread_ref_key VARCHAR(255) NOT NULL DEFAULT '',
		thread_key_path TEXT NOT NULL DEFAULT '',
		ref_mappings JSONB NOT NULL DEFAULT '{}'::jsonb,
		context_mappings JSONB NOT NULL DEFAULT '{}'::jsonb,
		status VARCHAR(32) NOT NULL DEFAULT 'success',
		enabled BOOLEAN NOT NULL DEFAULT true,
		created_by VARCHAR(255) NOT NULL DEFAULT '',
		updated_by VARCHAR(255) NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		UNIQUE(company_id, team_id, name)
	);
	CREATE INDEX IF NOT EXISTS idx_fused_event_mappings_lookup ON fused_event_mappings(company_id, team_id, service_slug, event_name);

	CREATE TABLE IF NOT EXISTS fused_webhook_deliveries (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
		delivery_id VARCHAR(512) NOT NULL,
		service_slug VARCHAR(255) NOT NULL DEFAULT '',
		event_name VARCHAR(255) NOT NULL DEFAULT '',
		source VARCHAR(32) NOT NULL DEFAULT 'http',
		matched_mappings INT NOT NULL DEFAULT 0,
		thread_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
		received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		UNIQUE(company_id, team_id, delivery_id)
	);
	CREATE INDEX IF NOT EXISTS idx_fused_webhook_deliveries_team_received ON fused_webhook_deliveries(company_id, team_id, received_at DESC);

	ALTER TABLE fused_connections ADD COLUMN IF NOT EXISTS cached_webhooks_json JSONB;
	ALTER TABLE fused_event_mappings ADD COLUMN IF NOT EXISTS thread_ref_key VARCHAR(255) NOT NULL DEFAULT '';

	CREATE TABLE IF NOT EXISTS webhook_handlers (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
		name VARCHAR(255) NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		enabled BOOLEAN NOT NULL DEFAULT true,
		latest_version INT NOT NULL DEFAULT 0,
		live_version INT,
		created_by VARCHAR(255) NOT NULL DEFAULT '',
		updated_by VARCHAR(255) NOT NULL DEFAULT '',
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		UNIQUE(company_id, name)
	);
	CREATE INDEX IF NOT EXISTS idx_webhook_handlers_company_team ON webhook_handlers(company_id, team_id);

	CREATE TABLE IF NOT EXISTS webhook_handler_versions (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		handler_id UUID NOT NULL REFERENCES webhook_handlers(id) ON DELETE CASCADE,
		version INT NOT NULL,
		status VARCHAR(32) NOT NULL DEFAULT 'draft',
		events JSONB NOT NULL DEFAULT '[]'::jsonb,
		declared_steps JSONB NOT NULL DEFAULT '[]'::jsonb,
		source_ts TEXT NOT NULL DEFAULT '',
		compiled_js TEXT NOT NULL,
		content_hash VARCHAR(128) NOT NULL DEFAULT '',
		origin VARCHAR(64) NOT NULL DEFAULT 'cli',
		git_commit VARCHAR(128),
		created_by VARCHAR(255) NOT NULL DEFAULT '',
		published_by VARCHAR(255),
		published_at TIMESTAMPTZ,
		created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
		UNIQUE(handler_id, version)
	);
	CREATE INDEX IF NOT EXISTS idx_webhook_handler_versions_handler ON webhook_handler_versions(handler_id, version DESC);
	`
	if _, err = conn.Exec(ctx, schema+shareddb.ProfileViewSchema); err != nil {
		return err
	}
	return migrateSchemaIndexes(ctx, conn)
}

func migrateSchemaIndexes(ctx context.Context, conn *pgxpool.Conn) error {
	if err := dropLegacyProfileTypeIndex(ctx, conn); err != nil {
		return err
	}
	// Add replacement uniqueness before removing the old company-scoped
	// constraints. CONCURRENTLY keeps archival writes available during upgrades.
	if err := execSchemaStatements(ctx, conn, "create single-company unique index", []string{
		`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_entity_profile_type_team_type ON entity_profile_type (team_id, type) WHERE archived_at IS NULL`,
		`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS entity_profile_type_slug_key ON entity_profile_type(slug)`,
		`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS entity_profile_type_ref_key_key ON entity_profile(entity_profile_type_id,ref_key)`,
	}); err != nil {
		return err
	}
	if err := execSchemaStatements(ctx, conn, "drop company-scoped unique constraint", []string{
		`ALTER TABLE entity_profile_type DROP CONSTRAINT IF EXISTS entity_profile_type_type_key`,
		`ALTER TABLE entity_profile_type DROP CONSTRAINT IF EXISTS entity_profile_type_company_id_type_key`,
		`ALTER TABLE entity_profile_type DROP CONSTRAINT IF EXISTS uq_entity_profile_type_company_slug`,
		`ALTER TABLE entity_profile DROP CONSTRAINT IF EXISTS entity_profile_company_id_entity_profile_type_id_ref_key_key`,
	}); err != nil {
		return err
	}
	return dropRedundantAccessIndexes(ctx, conn)
}

func dropLegacyProfileTypeIndex(ctx context.Context, conn *pgxpool.Conn) error {
	// Replace any legacy non-partial idx_entity_profile_type_team_type with a
	// partial index so archived profile types never block recreating or moving
	// active profile types with the same ref keys.
	var hasNonPartialProfileTypeIdx bool
	if err := conn.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM pg_indexes
			 WHERE schemaname = current_schema()
			   AND tablename = 'entity_profile_type'
			   AND indexname = 'idx_entity_profile_type_team_type'
			   AND indexdef NOT LIKE '%WHERE%'
		)`).Scan(&hasNonPartialProfileTypeIdx); err != nil {
		return fmt.Errorf("check entity_profile_type team/type index: %w", err)
	}
	if hasNonPartialProfileTypeIdx {
		if _, err := conn.Exec(ctx, `DROP INDEX CONCURRENTLY IF EXISTS idx_entity_profile_type_team_type`); err != nil {
			return fmt.Errorf("drop non-partial entity_profile_type team/type index: %w", err)
		}
	}
	return nil
}

func execSchemaStatements(ctx context.Context, conn *pgxpool.Conn, errPrefix string, statements []string) error {
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", errPrefix, err)
		}
	}
	return nil
}

func dropRedundantAccessIndexes(ctx context.Context, conn *pgxpool.Conn) error {
	// The unique (thread_id, user_id) index covers exact grants and thread-prefix
	// lookups. Drop the older overlapping indexes online for existing databases.
	// CONCURRENTLY requires its own statement outside the schema transaction.
	for _, index := range []string{
		"entity_profile_type_type_key",
		"idx_thread_access_thread_id", "idx_thread_access_thread_user_status",
		"idx_rulebooks_name_company_active", "idx_threads_company_created",
		"idx_threads_company_status_created", "idx_threads_company_owner",
		"idx_threads_company_rulebook", "idx_threads_company_rulebook_version",
		"idx_threads_company_id", "idx_thread_tags_company_tag",
		"idx_service_accounts_company", "idx_service_accounts_company_id",
		"idx_api_keys_company", "idx_team_invitations_company_email",
		"idx_entity_profile_type_company", "idx_entity_profile_type_slug",
	} {
		if _, err := conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+index); err != nil {
			return fmt.Errorf("drop redundant access index %s: %w", index, err)
		}
	}
	return nil
}

// InitDefaultMetrics inserts the core metrics templates if they don't already exist.
func (db *PostgresDB) InitDefaultMetrics(ctx context.Context) error {
	query := `
	INSERT INTO metrics_template (id, company_id, metrics_name, description, sql_content, is_system) VALUES
	(
		'metric_outcome_rate',
		NULL,
		'Outcome Rate',
		'Percentage of threads matching a specific outcome status.',
		'-- @param status enum(active, completed, cancelled, failed) Thread status to measure against
SELECT
    COUNT(CASE WHEN t.status = @status THEN 1 END) AS matched_threads,
    COUNT(*) AS total_threads,
    ROUND(
        (COUNT(CASE WHEN t.status = @status THEN 1 END)::numeric / NULLIF(COUNT(*), 0)) * 100,
        2
    ) AS outcome_rate_percentage
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))',
		false
	),
	(
		'metric_avg_delivery_time',
		NULL,
		'Avg Delivery Time per Rulebook',
		'Average time taken from thread creation to completion vs expected SLA.',
		'SELECT
    t.rulebook_name,
    ROUND(AVG(EXTRACT(EPOCH FROM (t.completed_at - t.created_at)) * 1000)::numeric, 2) AS avg_duration_ms,
    cv.expected_duration_ms
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
JOIN rulebook_versions cv
  ON cv.rulebook_id::text = t.rulebook_id
  AND cv.version = t.rulebook_version
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.status = ''completed''
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))
  AND cv.expected_duration_ms IS NOT NULL
GROUP BY t.rulebook_name, cv.expected_duration_ms',
		false
	),
	(
		'metric_frequent_failure_point',
		NULL,
		'Top Failure Points',
		'Steps where threads most frequently fail or error.',
		'-- @param thread_status enum(active, completed, cancelled, failed) Filter by thread outcome
-- @param step_status enum(success, failed, error, pending, completed, in_progress) Filter by step status
-- @param limit number Maximum results to return
SELECT
    tss.step_name,
    COUNT(*) AS failure_count
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
JOIN thread_step_states tss ON t.id = tss.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.status = @thread_status
  AND tss.status = @step_status
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))
GROUP BY tss.step_name
ORDER BY failure_count DESC
LIMIT @limit::int',
		false
	),
	(
		'metric_thread_volume',
		NULL,
		'Volume Over Time',
		'Volume of thread activity bucketed over time.',
		'-- @param granularity enum(15m, 1h, 1d, 1w, 1M) Time bucket size
WITH bucketed AS (
    SELECT
        CASE @granularity::text
            WHEN ''15m'' THEN DATE_BIN(INTERVAL ''15 minutes'', t.created_at, TIMESTAMP ''1970-01-01'')
            WHEN ''1h'' THEN DATE_TRUNC(''hour'', t.created_at)
            WHEN ''1d'' THEN DATE_TRUNC(''day'', t.created_at)
            WHEN ''1w'' THEN DATE_TRUNC(''week'', t.created_at)
            WHEN ''1M'' THEN DATE_TRUNC(''month'', t.created_at)
            ELSE DATE_TRUNC(''day'', t.created_at)
        END AS period,
        t.status AS thread_outcome
    FROM threads t
    WHERE EXISTS (
        SELECT 1 FROM thread_refs tr
        WHERE tr.thread_id = t.id
          AND tr.ref_value = @ref_value
          AND tr.ref_key = ANY(@ref_keys)
    )
      AND t.created_at >= @start_time
      AND t.created_at <= @end_time
      AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))
)
SELECT period, thread_outcome, COUNT(*) AS thread_count
FROM bucketed
GROUP BY period, thread_outcome
ORDER BY period ASC, thread_outcome',
		false
	),
	(
		'system_total_thread_count',
		NULL,
		'Total Thread Count',
		'Volume of activity for this entity over time. Simple count of all threads.',
		'SELECT COUNT(*) AS value
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))',
		true
	),
	(
		'system_overall_failure_rate',
		NULL,
		'Overall Failure Rate',
		'Proportion of threads that failed or were cancelled. Represents delivery failures.',
		'SELECT 
    ROUND(
        (COUNT(CASE WHEN t.status IN (''failed'', ''cancelled'') THEN 1 END)::numeric / NULLIF(COUNT(*), 0)) * 100,
        2
    ) AS value
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))',
		true
	),
	(
		'system_success_rate',
		NULL,
		'Success Rate',
		'Proportion of threads that completed successfully.',
		'SELECT 
    ROUND(
        (COUNT(CASE WHEN t.status = ''completed'' THEN 1 END)::numeric / NULLIF(COUNT(*), 0)) * 100,
        2
    ) AS value
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))',
		true
	),
	(
		'system_avg_thread_duration',
		NULL,
		'Average Thread Duration',
		'How long delivery typically takes for this entity (completed threads only).',
		'SELECT 
    ROUND(AVG(EXTRACT(EPOCH FROM (t.completed_at - t.created_at)) * 1000)::numeric, 2) AS value
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.status = ''completed''
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))',
		true
	),
	(
		'system_error_rate',
		NULL,
		'Error Rate',
		'System errors specifically, separate from business logic failures. Signals infrastructure problems.',
		'SELECT 
    ROUND(
        (COUNT(CASE WHEN t.error IS NOT NULL AND t.error != '''' THEN 1 END)::numeric / NULLIF(COUNT(*), 0)) * 100,
        2
    ) AS value
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))',
		true
	),
	(
		'system_recovery_rate',
		NULL,
		'Recovery Rate',
		'When delivery fails for this entity, how often do they eventually succeed on retry.',
		'WITH failed_threads AS (
    SELECT t.id, t.rulebook_name, t.created_at
    FROM thread_refs tr
    JOIN threads t ON t.id = tr.thread_id
    WHERE tr.ref_value = @ref_value
      AND tr.ref_key = ANY(@ref_keys)
      AND t.status IN (''failed'', ''error'')
      AND t.created_at >= @start_time
      AND t.created_at <= @end_time
      AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))
),
recovered_threads AS (
    SELECT DISTINCT ft.id
    FROM failed_threads ft
    JOIN thread_refs tr_rec ON tr_rec.ref_value = @ref_value AND tr_rec.ref_key = ANY(@ref_keys)
    JOIN threads t_rec ON t_rec.id = tr_rec.thread_id
    WHERE t_rec.status = ''completed''
      AND t_rec.rulebook_name = ft.rulebook_name
      AND t_rec.created_at > ft.created_at
      AND EXISTS (SELECT 1 FROM thread_teams _tt_rec WHERE _tt_rec.thread_id = t_rec.id AND _tt_rec.team_id = ANY(@team_ids))
)
SELECT 
    ROUND(
        (COUNT(rt.id)::numeric / NULLIF(COUNT(ft.id), 0)) * 100,
        2
    ) AS value
FROM failed_threads ft
LEFT JOIN recovered_threads rt ON ft.id = rt.id;',
		true
	),
	(
		'system_most_common_errors',
		NULL,
		'Most Common Errors',
		'Which error messages surface most frequently for this entity.',
		'SELECT
    tss.error AS error_message,
    COUNT(*) AS count
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
JOIN thread_step_states tss ON t.id = tss.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND tss.status IN (''failed'', ''error'')
  AND tss.error IS NOT NULL
  AND tss.error != ''''
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))
GROUP BY tss.error
ORDER BY count DESC
LIMIT 5;',
		true
	),
	(
		'system_step_failure_breadth',
		NULL,
		'Step Failure Breadth',
		'How widespread failures are across this entity''s process. High ratio = failures spreading.',
		'WITH step_stats AS (
    SELECT 
        COUNT(DISTINCT CASE WHEN tss.status IN (''failed'', ''error'') THEN tss.step_name END) as failed_steps,
        COUNT(DISTINCT tss.step_name) as total_steps
    FROM thread_refs tr
    JOIN threads t ON t.id = tr.thread_id
    JOIN thread_step_states tss ON t.id = tss.thread_id
    WHERE tr.ref_value = @ref_value
      AND tr.ref_key = ANY(@ref_keys)
      AND t.created_at >= @start_time
      AND t.created_at <= @end_time
      AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))
)
SELECT 
    ROUND(
        (failed_steps::numeric / NULLIF(total_steps, 0)) * 100,
        2
    ) AS value
FROM step_stats;',
		true
	)
	ON CONFLICT (id) DO UPDATE SET
		company_id = EXCLUDED.company_id,
		metrics_name = EXCLUDED.metrics_name,
		description = EXCLUDED.description,
		sql_content = EXCLUDED.sql_content,
		is_system = EXCLUDED.is_system;
	`
	_, err := db.Pool.Exec(ctx, query)
	if err != nil {
		return fmt.Errorf("failed to insert default metrics templates: %w", err)
	}
	_, err = db.Pool.Exec(ctx, `
		UPDATE metrics_template
		SET sql_content = REPLACE(
			sql_content,
			't.created_at <= @end_time',
			't.created_at <= @end_time AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))'
		),
		    updated_at = NOW()
		WHERE id LIKE 'custom_%'
		  AND sql_content NOT LIKE '%@team_ids%'
		  AND sql_content LIKE '%t.created_at <= @end_time%'
	`)
	if err != nil {
		return fmt.Errorf("failed to migrate custom metrics templates for teams: %w", err)
	}
	_, err = db.Pool.Exec(ctx, `
		UPDATE metrics_template
		SET sql_content = REPLACE(
			sql_content,
			'threadify_thread_in_teams(t.id, @team_ids)',
			'EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))'
		),
		    updated_at = NOW()
		WHERE id LIKE 'custom_%'
		  AND sql_content LIKE '%threadify_thread_in_teams(t.id, @team_ids)%'
	`)
	if err != nil {
		return fmt.Errorf("failed to migrate custom metrics templates to inline team EXISTS: %w", err)
	}
	return nil
}
