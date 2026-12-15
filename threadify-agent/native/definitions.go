package main

import "github.com/usefused/harnest/sdk/go/unit"

type analyzeProcessInput struct {
	DesignID string `json:"design_id" desc:"Exact saved process UUID from the process designer route or user."`
	Restart  bool   `json:"restart,omitempty" desc:"Start a new analysis after completion only when the user explicitly requests reanalysis."`
}

type createProcessDesignInput struct {
	Title       string `json:"title" desc:"Short name for the business process, up to 200 characters."`
	Description string `json:"description" desc:"The user's complete process explanation, preserving details and uncertainties."`
}

type generateProcessResourcesInput struct {
	DesignID string `json:"design_id" desc:"Exact saved process UUID from the process designer route or user."`
	Restart  bool   `json:"restart,omitempty" desc:"Regenerate completed drafts only when the user explicitly asks to replace them."`
}

type getEntityProfileInput struct {
	RefKey string  `json:"refKey" desc:"The entity identifier value, for example CUST-4981 or user_123."`
	Type   string  `json:"type" desc:"The profile type paired with refKey, such as Customer profile."`
	Range  *string `json:"range,omitempty" desc:"Computed-metric window: 7d, 30d, or 90d."`
}

type getOldestThreadInput struct {
	RulebookName    string   `json:"rulebookName,omitempty" desc:"Exact rulebook name, not a thread identifier."`
	RulebookVersion *int     `json:"rulebookVersion,omitempty" desc:"Exact integer rulebook version."`
	Status          string   `json:"status,omitempty" desc:"Thread status such as ACTIVE, COMPLETED, or FAILED."`
	Actor           string   `json:"actor,omitempty" desc:"Exact actor identifier."`
	Tags            []string `json:"tags,omitempty" desc:"Tags that matching threads must contain."`
	StartedAfter    string   `json:"startedAfter,omitempty" desc:"Include starts after this ISO-8601 timestamp."`
	StartedBefore   string   `json:"startedBefore,omitempty" desc:"Include starts before this ISO-8601 timestamp."`
	CompletedAfter  string   `json:"completedAfter,omitempty" desc:"Include completions after this ISO-8601 timestamp."`
	CompletedBefore string   `json:"completedBefore,omitempty" desc:"Include completions before this ISO-8601 timestamp."`
}

type getProcessDesignInput struct {
	DesignID      string `json:"design_id" desc:"Exact saved process UUID from list_process_designs, creation, or current page context."`
	ArtifactID    string `json:"artifact_id,omitempty" desc:"Optional exact artifact ID to read that file's source; otherwise returns metadata only."`
	IncludeIntake bool   `json:"include_intake,omitempty" desc:"Read a bounded explanation and recent answers during onboarding."`
}

type getRulebookInput struct {
	ID      string `json:"id" desc:"Exact rulebook UUID from list_rulebooks or a thread's rulebookId."`
	Version *int   `json:"version,omitempty" desc:"Positive version number; omit to read the latest version."`
}

type getRulebookViolationsInput struct {
	RulebookName  string   `json:"rulebookName,omitempty" desc:"Exact rulebook name."`
	RefKey        string   `json:"refKey,omitempty" desc:"Reference field name, for example customerId or orderId."`
	RefValue      string   `json:"refValue,omitempty" desc:"Value stored under refKey, for example CUST-456."`
	Severity      []string `json:"severity,omitempty" desc:"Accepted violation severities."`
	StartedAfter  string   `json:"startedAfter,omitempty" desc:"Include violations after this ISO-8601 timestamp."`
	StartedBefore string   `json:"startedBefore,omitempty" desc:"Include violations before this ISO-8601 timestamp."`
	Limit         *int     `json:"limit,omitempty" desc:"Maximum results from 1 through 100."`
}

type getThreadInput struct {
	ID string `json:"id" desc:"Exact Threadify thread UUID returned by a Threadify search or event."`
}

type listEntityProfileTypesInput struct {
}

type listEntityProfilesInput struct {
	Type   string `json:"type" desc:"Exact profile type name returned by list_entity_profile_types."`
	Search string `json:"search,omitempty" desc:"Optional text matched against entity names and reference values."`
	Limit  *int   `json:"limit,omitempty" desc:"Page size, bounded to 1..100."`
	Offset *int   `json:"offset,omitempty" desc:"Zero-based result offset."`
}

type listProcessDesignsInput struct {
	Search string `json:"search,omitempty"`
	Limit  *int   `json:"limit,omitempty"`
}

type listRulebooksInput struct {
	Search string `json:"search,omitempty" desc:"Rulebook name search text; empty lists accessible rulebooks."`
	Limit  *int   `json:"limit,omitempty" desc:"Page size, bounded to 1..100."`
	Offset *int   `json:"offset,omitempty" desc:"Zero-based result offset."`
}

type reviseProcessDesignInput struct {
	DesignID         string `json:"design_id" desc:"Exact saved process UUID."`
	ExpectedRevision int    `json:"expected_revision" desc:"Current revision from get_process_design; stale edits are rejected."`
	Instructions     string `json:"instructions" desc:"User's requested changes, without inventing new business policy."`
	ArtifactID       string `json:"artifact_id,omitempty" desc:"Exact artifact ID to revise its code; omit to revise understanding."`
}

type searchThreadsInput struct {
	RulebookName    string   `json:"rulebookName,omitempty" desc:"Exact rulebook name, not a thread identifier."`
	RulebookVersion *int     `json:"rulebookVersion,omitempty" desc:"Exact integer rulebook version."`
	Status          string   `json:"status,omitempty" desc:"Thread status such as ACTIVE, COMPLETED, or FAILED."`
	Actor           string   `json:"actor,omitempty" desc:"Exact actor identifier."`
	Tags            []string `json:"tags,omitempty" desc:"Tags that matching threads must contain."`
	StartedAfter    string   `json:"startedAfter,omitempty" desc:"Include starts after this ISO-8601 timestamp."`
	StartedBefore   string   `json:"startedBefore,omitempty" desc:"Include starts before this ISO-8601 timestamp."`
	CompletedAfter  string   `json:"completedAfter,omitempty" desc:"Include completions after this ISO-8601 timestamp."`
	CompletedBefore string   `json:"completedBefore,omitempty" desc:"Include completions before this ISO-8601 timestamp."`
	Limit           *int     `json:"limit,omitempty" desc:"Page size from 1 through 100."`
	Offset          *int     `json:"offset,omitempty" desc:"Zero-based offset in the newest-first result set."`
}

func registrations() []unit.Registration {
	return []unit.Registration{
		register[analyzeProcessInput]("analyze_process", `Analyze source sections with parallel policy, integration, entity, and operations specialists.

Runs a bounded wave and resumes the current saved analysis. When the result
says in_progress, call this tool again with the same ID until understanding_ready.
Hierarchical synthesis reconciles all specialties before resource planning.
Never approves the resulting understanding or creates executable resources.

Args:
    design_id: Exact saved process UUID from the process designer route or user.
    restart: Start a new analysis after completion only when the user explicitly requests reanalysis.`, processTool),
		register[createProcessDesignInput]("create_process_design", `Save a new process explanation from this conversation for analysis and review.

Creates only an intake draft, never an approval or executable resource.
Use an existing design ID for follow-up work instead of creating another draft.

Args:
    title: Short name for the business process, up to 200 characters.
    description: The user's complete process explanation, preserving details and uncertainties.`, processTool),
		register[generateProcessResourcesInput]("generate_process_resources", `Draft resources concurrently from the user's approved process understanding.

Requires server-recorded understanding approval. Every specialist starts with
fresh context and real Engine SDK types. Resume in_progress results with the
same ID. Produces editable code and validation; never saves or activates resources.

Args:
    design_id: Exact saved process UUID from the process designer route or user.
    restart: Regenerate completed drafts only when the user explicitly asks to replace them.`, processTool),
		register[getEntityProfileInput]("get_entity_profile", `Get an entity profile with health, delivery metrics, and trend data.

Args:
    refKey: The entity identifier value, for example CUST-4981 or user_123.
        this is not a reference field name.
    type: The profile type paired with refKey, such as Customer profile.
    range: Computed-metric window: 7d, 30d, or 90d.`, graphqlTool),
		register[getOldestThreadInput]("get_oldest_thread", `Return the single oldest Threadify thread matching typed filters.

Args:
    rulebookName: Exact rulebook name, not a thread identifier.
    rulebookVersion: Exact integer rulebook version.
    status: Thread status such as ACTIVE, COMPLETED, or FAILED.
    actor: Exact actor identifier.
    tags: Tags that matching threads must contain.
    startedAfter: Include starts after this ISO-8601 timestamp.
    startedBefore: Include starts before this ISO-8601 timestamp.
    completedAfter: Include completions after this ISO-8601 timestamp.
    completedBefore: Include completions before this ISO-8601 timestamp.`, graphqlTool),
		register[getProcessDesignInput]("get_process_design", `Read a saved process understanding, artifacts, approval and task progress.

Args:
    design_id: Exact saved process UUID from list_process_designs, creation, or current page context.
    include_intake: Read a bounded explanation and recent answers during onboarding.
    artifact_id: Optional exact artifact ID to read that file's source; otherwise returns metadata only.`, processTool),
		register[getRulebookInput]("get_rulebook", `Read a rulebook's TypeScript source, rules and metadata, including an optional exact version.

Args:
    id: Exact rulebook UUID from list_rulebooks or a thread's rulebookId.
    version: Positive version number; omit to read the latest version.`, graphqlTool),
		register[getRulebookViolationsInput]("get_rulebook_violations", `Find rulebook violations by rulebook, reference, severity, or time.

Args:
    rulebookName: Exact rulebook name.
    refKey: Reference field name, for example customerId or orderId.
    refValue: Value stored under refKey, for example CUST-456; never put the
        field name here.
    severity: Accepted violation severities.
    startedAfter: Include violations after this ISO-8601 timestamp.
    startedBefore: Include violations before this ISO-8601 timestamp.
    limit: Maximum results from 1 through 100.`, graphqlTool),
		register[getThreadInput]("get_thread", `Deep-dive one Threadify thread, including steps, history, and violations.

Args:
    id: Exact Threadify thread UUID returned by a Threadify search or event.`, graphqlTool),
		register[listEntityProfileTypesInput]("list_entity_profile_types", `List accessible entity profile types before searching for an entity.`, graphqlTool),
		register[listEntityProfilesInput]("list_entity_profiles", `Find entity identifiers within a known profile type.

Args:
    type: Exact profile type name returned by list_entity_profile_types.
    search: Optional text matched against entity names and reference values.
    limit: Page size, bounded to 1..100.
    offset: Zero-based result offset.`, graphqlTool),
		register[listProcessDesignsInput]("list_process_designs", `Find the caller's saved process drafts by title, including after a save error.

Returns bounded metadata from the 100 most recently updated drafts. Use the
returned design_id with get_process_design or navigate_ui; never ask the user
to copy an internal ID. Search is a case-insensitive title substring.`, processTool),
		register[listRulebooksInput]("list_rulebooks", `Find accessible rulebooks and their exact IDs before reading or opening one.

Args:
    search: Rulebook name search text; empty lists accessible rulebooks.
    limit: Page size, bounded to 1..100.
    offset: Zero-based result offset.`, graphqlTool),
		register[reviseProcessDesignInput]("revise_process_design", `Revise an understanding or one resource draft while preserving concurrent user edits.

Understanding changes clear approval and need user confirmation again. Resource
changes preserve the approved plan and affect source/summary/notes only. No save/publish.

Args:
    design_id: Exact saved process UUID.
    expected_revision: Current revision from get_process_design; stale edits are rejected.
    instructions: User's requested changes, without inventing new business policy.
    artifact_id: Exact artifact ID to revise its code; omit to revise understanding.`, processTool),
		register[searchThreadsInput]("search_threads", `Search newest-first Threadify threads with typed filters and pagination.

Args:
    rulebookName: Exact rulebook name, not a thread identifier.
    rulebookVersion: Exact integer rulebook version.
    status: Thread status such as ACTIVE, COMPLETED, or FAILED.
    actor: Exact actor identifier.
    tags: Tags that matching threads must contain.
    startedAfter: Include starts after this ISO-8601 timestamp.
    startedBefore: Include starts before this ISO-8601 timestamp.
    completedAfter: Include completions after this ISO-8601 timestamp.
    completedBefore: Include completions before this ISO-8601 timestamp.
    limit: Page size from 1 through 100.
    offset: Zero-based offset in the newest-first result set.`, graphqlTool),
	}
}
