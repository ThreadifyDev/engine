package processdesign

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/service"
	sharedauth "threadify-go/shared/auth"
)

// EngineWriter reuses the same services as the CLI and dashboard. CreateOnly is
// an internal guard: onboarding cannot accidentally version an existing name.
type EngineWriter struct {
	Pool      *pgxpool.Pool
	Rulebooks *service.RulebookAPIService
	Jobs      *service.JobService
	Profiles  *service.ProfileCodeService
	Webhooks  *service.WebhookService
}

func (w *EngineWriter) Exists(ctx context.Context, company string, a Artifact) (bool, error) {
	queries := map[string]string{
		"rulebook": `SELECT EXISTS(SELECT 1 FROM rulebooks WHERE company_id=$1 AND name=$2 AND is_deleted=false)`,
		"job":      `SELECT EXISTS(SELECT 1 FROM jobs WHERE company_id=$1 AND name=$2 AND is_deleted=false)`,
		"profile":  `SELECT EXISTS(SELECT 1 FROM entity_profile_type WHERE company_id=$1 AND slug=$2)`,
		"webhook":  `SELECT EXISTS(SELECT 1 FROM webhook_handlers WHERE company_id=$1 AND name=$2)`,
	}
	q, ok := queries[a.Kind]
	if !ok {
		return false, invalid("Unsupported resource type")
	}
	var exists bool
	err := w.Pool.QueryRow(ctx, q, company, a.Name).Scan(&exists)
	return exists, err
}

// Recover recognizes only the exact draft originally created by this design.
// A crash between the service commit and receipt commit can safely be resumed;
// a same-named resource from any other operation is never adopted or changed.
func (w *EngineWriter) Recover(ctx context.Context, company, user string, c CompiledArtifact) (*Receipt, error) {
	selects := map[string]string{
		"rulebook": `SELECT 1 FROM rulebooks r JOIN rulebook_versions v ON v.rulebook_id=r.id WHERE r.id::text=$1 AND r.company_id=$2 AND v.created_by=$3 AND v.source=$4 AND v.content=$5 AND r.name=$6 AND r.latest_version=1 AND r.live_version IS NULL AND v.version=1 AND v.status='draft' AND r.is_deleted=false AND v.is_deleted=false AND ($7::boolean OR r.team_id=$8)`,
		"job":      `SELECT 1 FROM jobs r JOIN job_versions v ON v.job_id=r.id WHERE r.id::text=$1 AND r.company_id=$2 AND v.created_by=$3 AND v.source_ts=$4 AND v.compiled_js=$5 AND r.name=$6 AND r.latest_version=1 AND r.live_version IS NULL AND v.version=1 AND v.status='draft' AND r.is_deleted=false AND ($7::boolean OR r.team_id=$8)`,
		"profile":  `SELECT 1 FROM entity_profile_type r JOIN entity_profile_type_versions v ON v.profile_type_id=r.id WHERE r.id::text=$1 AND r.company_id=$2 AND v.created_by=$3 AND v.source=$4 AND v.compiled=$5 AND r.slug=$6 AND r.latest_version=1 AND r.live_version IS NULL AND v.version=1 AND v.status='draft' AND ($7::boolean OR r.team_id=$8)`,
		"webhook":  `SELECT 1 FROM webhook_handlers r JOIN webhook_handler_versions v ON v.handler_id=r.id WHERE r.id::text=$1 AND r.company_id=$2 AND v.created_by=$3 AND v.source_ts=$4 AND v.compiled_js=$5 AND r.name=$6 AND r.latest_version=1 AND r.live_version IS NULL AND v.version=1 AND v.status='draft' AND ($7::boolean OR r.team_id=$8)`,
	}
	query, ok := selects[c.Artifact.Kind]
	if !ok {
		return nil, invalid("Unsupported resource type")
	}
	team, restricted := sharedauth.CallerTeamScope(ctx)
	var matches bool
	err := w.Pool.QueryRow(ctx, "SELECT EXISTS("+query+")", c.CreationID, company, user, c.Artifact.Source, c.JavaScript, c.Artifact.Name, !restricted, team).Scan(&matches)
	if err != nil {
		return nil, err
	}
	if !matches {
		return nil, nil
	}
	return &Receipt{ID: c.CreationID, Version: 1}, nil
}
func (w *EngineWriter) Write(ctx context.Context, company, user string, c CompiledArtifact) (Receipt, error) {
	a := c.Artifact
	var code int
	var result any
	key := ""
	switch a.Kind {
	case "rulebook":
		if w.Rulebooks == nil {
			return Receipt{}, &Error{503, "Rulebook creation unavailable"}
		}
		code, result = w.Rulebooks.SyncRulebook(ctx, user, company, user, service.SyncRulebookRequest{Source: a.Source, Compiled: c.JavaScript, Origin: "generated", CreateOnly: true, CreationID: c.CreationID})
		key = "rulebook"
	case "job":
		if w.Jobs == nil {
			return Receipt{}, &Error{503, "Job creation unavailable"}
		}
		code, result = w.Jobs.SyncJob(ctx, user, company, user, service.SyncJobRequest{Source: a.Source, Compiled: c.JavaScript, Origin: "generated", CreateOnly: true, CreationID: c.CreationID})
		key = "job"
	case "profile":
		if w.Profiles == nil {
			return Receipt{}, &Error{503, "Profile creation unavailable"}
		}
		code, result = w.Profiles.SyncProfile(ctx, user, company, service.SyncProfileRequest{Source: a.Source, Compiled: c.JavaScript, Origin: "ui", CreateOnly: true, CreationID: c.CreationID})
		key = "profile"
	case "webhook":
		if w.Webhooks == nil {
			return Receipt{}, &Error{503, "Webhook creation unavailable"}
		}
		code, result = w.Webhooks.SyncWebhook(ctx, company, user, service.SyncWebhookRequest{Source: a.Source, Compiled: c.JavaScript, Origin: "generated", CreateOnly: true, CreationID: c.CreationID})
		key = "handler"
	default:
		return Receipt{}, invalid("Unsupported resource type")
	}
	b, err := json.Marshal(result)
	if err != nil {
		return Receipt{}, err
	}
	var object map[string]json.RawMessage
	if err = json.Unmarshal(b, &object); err != nil {
		return Receipt{}, err
	}
	if code < 200 || code >= 300 {
		message := "Could not create " + a.Name
		var details string
		if json.Unmarshal(object["message"], &details) == nil && details != "" {
			message = details
		}
		if code >= 500 {
			message = "Could not create " + a.Name + ". Previously created resources are saved; retry to continue."
		}
		return Receipt{}, &Error{code, message}
	}
	var resource struct {
		ID string `json:"id"`
	}
	var version struct {
		Version int `json:"version"`
	}
	_ = json.Unmarshal(object[key], &resource)
	_ = json.Unmarshal(object["version"], &version)
	if resource.ID == "" || version.Version < 1 {
		return Receipt{}, fmt.Errorf("resource creation returned no receipt")
	}
	return Receipt{ID: resource.ID, Version: version.Version}, nil
}
