package main

import "github.com/usefused/harnest/sdk/go/unit"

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

type listRulebooksInput struct {
	Search string `json:"search,omitempty" desc:"Rulebook name search text; empty lists accessible rulebooks."`
	Limit  *int   `json:"limit,omitempty" desc:"Page size, bounded to 1..100."`
	Offset *int   `json:"offset,omitempty" desc:"Zero-based result offset."`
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
		register[listRulebooksInput]("list_rulebooks", `Find accessible rulebooks and their exact IDs before reading or opening one.

Args:
    search: Rulebook name search text; empty lists accessible rulebooks.
    limit: Page size, bounded to 1..100.
    offset: Zero-based result offset.`, graphqlTool),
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
