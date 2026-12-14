package database

// EntityProfileTypeSchema stores the profile definition and its published Overview.
const EntityProfileTypeSchema = `
	CREATE TABLE IF NOT EXISTS entity_profile_type (
		id VARCHAR(255) PRIMARY KEY,
		company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
		team_id VARCHAR(255) NOT NULL REFERENCES teams(id),
		slug VARCHAR(255) NOT NULL UNIQUE,
		name VARCHAR(255) NOT NULL,
		type TEXT[] NOT NULL DEFAULT '{}',
		description TEXT,
		status VARCHAR(32) NOT NULL DEFAULT 'live',
		latest_version INT NOT NULL DEFAULT 0,
		live_version INT,
		source TEXT,
		compiled TEXT,
		content_hash VARCHAR(64),
		view_definition JSONB,
		view_requests JSONB,
		view_revision BIGINT NOT NULL DEFAULT 0,
		view_updated_at TIMESTAMPTZ,
		view_updated_by TEXT,
		archived_at TIMESTAMP,
		created_at TIMESTAMP NOT NULL DEFAULT NOW(),
		updated_at TIMESTAMP NOT NULL DEFAULT NOW()
	);
	CREATE INDEX IF NOT EXISTS idx_entity_profile_type_team_id ON entity_profile_type(team_id);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_entity_profile_type_team_type
		ON entity_profile_type(team_id, type) WHERE archived_at IS NULL;
`
