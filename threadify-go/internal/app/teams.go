package app

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/rbac"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/repository/postgres"
)

type teamAssignTarget struct {
	TeamID      string `json:"teamId"`
	TeamIDSnake string `json:"team_id"`
}

func (t teamAssignTarget) resolved() string {
	if id := strings.TrimSpace(t.TeamID); id != "" {
		return id
	}
	return strings.TrimSpace(t.TeamIDSnake)
}

func mountTeamRoutes(v1 *gin.RouterGroup, inf *infra, svcs *services, metricsRepo *postgres.MetricsRepository, roles *rbac.Loader) {
	guard := func(permission string) gin.HandlerFunc { return managementPermission(roles, permission) }
	pool := inf.db.Pool

	v1.POST("/teams", guard("team.create"), func(c *gin.Context) {
		var req struct {
			Name        string `json:"name"`
			Slug        string `json:"slug"`
			Description string `json:"description"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json"})
			return
		}
		team, err := teams.Create(c.Request.Context(), pool, c.GetString(sharedauth.CtxCompanyID), c.GetString(sharedauth.CtxUserID), req.Name, req.Slug, req.Description)
		if err != nil {
			writeTeamError(c, err)
			return
		}
		c.JSON(http.StatusCreated, team)
	})

	v1.PUT("/teams/:id", guard("team.update"), func(c *gin.Context) {
		var req struct {
			Name        string  `json:"name"`
			Slug        string  `json:"slug"`
			Description *string `json:"description"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json"})
			return
		}
		team, err := teams.Update(c.Request.Context(), pool, c.GetString(sharedauth.CtxCompanyID), c.Param("id"), req.Name, req.Slug, req.Description)
		if err != nil {
			writeTeamError(c, err)
			return
		}
		c.JSON(http.StatusOK, team)
	})

	v1.DELETE("/teams/:id", guard("team.delete"), func(c *gin.Context) {
		var req struct {
			MoveTo      string `json:"moveTo"`
			MoveToSnake string `json:"move_to"`
		}
		if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json"})
			return
		}
		moveTo := strings.TrimSpace(req.MoveTo)
		if moveTo == "" {
			moveTo = strings.TrimSpace(req.MoveToSnake)
		}
		if err := teams.Delete(c.Request.Context(), pool, c.GetString(sharedauth.CtxCompanyID), c.Param("id"), moveTo, c.GetString(sharedauth.CtxUserID)); err != nil {
			writeTeamError(c, err)
			return
		}
		if metricsRepo != nil {
			metricsRepo.ClearCache()
		}
		if svcs != nil && svcs.rulebookAPI != nil {
			svcs.rulebookAPI.InvalidateLiveCache()
		}
		c.JSON(http.StatusOK, gin.H{"deleted": true})
	})

	v1.PUT("/users/:id/team", guard("team.assign"), func(c *gin.Context) {
		var req teamAssignTarget
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json"})
			return
		}
		if err := teams.MoveUser(c.Request.Context(), pool, c.GetString(sharedauth.CtxCompanyID), c.Param("id"), req.resolved()); err != nil {
			writeTeamError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"updated": true})
	})

	v1.PUT("/rulebooks/:name/team", guard("team.assign"), func(c *gin.Context) {
		var req struct {
			teamAssignTarget
			MoveThreads      bool `json:"moveThreads"`
			MoveThreadsSnake bool `json:"move_threads"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json"})
			return
		}
		moveThreads := req.MoveThreads || req.MoveThreadsSnake
		if err := teams.MoveRulebook(c.Request.Context(), pool, c.GetString(sharedauth.CtxCompanyID), c.Param("name"), req.resolved(), moveThreads); err != nil {
			writeTeamError(c, err)
			return
		}
		if metricsRepo != nil {
			metricsRepo.ClearCache()
		}
		if svcs != nil && svcs.rulebookAPI != nil {
			svcs.rulebookAPI.InvalidateLiveCache()
		}
		c.JSON(http.StatusOK, gin.H{"updated": true})
	})

	v1.PUT("/entity-profile-types/:slug/team", guard("team.assign"), func(c *gin.Context) {
		var req teamAssignTarget
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json"})
			return
		}
		if err := teams.MoveEntityProfileType(c.Request.Context(), pool, c.GetString(sharedauth.CtxCompanyID), c.Param("slug"), req.resolved()); err != nil {
			writeTeamError(c, err)
			return
		}
		if metricsRepo != nil {
			metricsRepo.ClearCache()
		}
		if svcs != nil && svcs.rulebookAPI != nil {
			svcs.rulebookAPI.InvalidateLiveCache()
		}
		c.JSON(http.StatusOK, gin.H{"updated": true})
	})

	v1.POST("/threads/:id/invites", guard("thread.write"), func(c *gin.Context) {
		var req struct {
			Role        string `json:"role"`
			AccessLevel string `json:"accessLevel"`
			ExpiresIn   string `json:"expiresIn"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json"})
			return
		}
		req.Role = strings.TrimSpace(req.Role)
		if req.Role == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "role is required"})
			return
		}
		accessLevel := strings.TrimSpace(req.AccessLevel)
		if accessLevel != "" {
			if accessLevel == domain.AccessLevelOwner {
				c.JSON(http.StatusBadRequest, gin.H{"error": "owner access level cannot be assigned via invitation token"})
				return
			}
			if svcs.invitation != nil {
				if err := svcs.invitation.ValidateAccessLevel(accessLevel); err != nil {
					c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
					return
				}
			}
		}
		expiresIn := strings.TrimSpace(req.ExpiresIn)
		if expiresIn != "" && svcs.invitation != nil {
			if _, err := svcs.invitation.ParseExpiry(expiresIn); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}

		ctx := sharedauth.ContextFromGin(c)
		threadID := c.Param("id")
		callerCompanyID := c.GetString(sharedauth.CtxCompanyID)
		callerUserID := c.GetString(sharedauth.CtxUserID)

		var threadCompanyID, threadOwnerID, callerRuntimeRole string
		var writeTeamOK, isHuman bool
		seesAll := sharedauth.CallerSeesAllTeams(ctx)
		callerTeamID := sharedauth.CallerTeamID(ctx)
		knownHuman, humanKnown := classifyInviteCallerFromContext(c)

		err := pool.QueryRow(ctx, `
			SELECT
				t.company_id,
				COALESCE(t.owner_id, ''),
				CASE
					WHEN $2::bool THEN true
					WHEN $3 = '' THEN false
					ELSE EXISTS (
						SELECT 1 FROM thread_teams tt
						WHERE tt.thread_id = t.id
						  AND tt.team_id = $3
						  AND tt.source NOT IN ('joined_observer', 'joined_external')
					)
				END AS write_team_ok,
				CASE
					WHEN $4::bool THEN $5::bool
					WHEN $6 = '' OR $7 = '' THEN false
					ELSE EXISTS (
						SELECT 1 FROM users u
						WHERE u.id = $6 AND u.company_id = $7
					)
				END AS is_human,
				CASE
					WHEN ($4::bool AND $5::bool) OR $6 = '' THEN ''
					ELSE COALESCE((
						SELECT ta.runtime_role
						  FROM thread_access ta
						 WHERE ta.thread_id = t.id
						   AND ta.user_id = $6
						   AND COALESCE(ta.status, 'active') = 'active'
						 LIMIT 1
					), '')
				END AS caller_runtime_role
			FROM threads t
			WHERE t.id = $1
		`, threadID, seesAll, callerTeamID, humanKnown, knownHuman, callerUserID, callerCompanyID).Scan(
			&threadCompanyID, &threadOwnerID, &writeTeamOK, &isHuman, &callerRuntimeRole,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			c.JSON(http.StatusNotFound, gin.H{"error": shderrors.ErrThreadNotFound.Error()})
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "invite_check_failed"})
			return
		}
		if threadCompanyID != callerCompanyID || !writeTeamOK {
			c.JSON(http.StatusForbidden, gin.H{"error": "access_denied"})
			return
		}

		if !isHuman {
			if svcs.threadAccess == nil {
				c.JSON(http.StatusForbidden, gin.H{"error": "access_denied"})
				return
			}
			hasInviteAccess := threadOwnerID != "" && threadOwnerID == callerUserID
			if !hasInviteAccess && callerRuntimeRole != "" {
				hasInviteAccess = svcs.threadAccess.HasRuntimeRolePermission(callerRuntimeRole, "thread.invite")
			}
			if !hasInviteAccess {
				c.JSON(http.StatusForbidden, gin.H{"error": "access_denied"})
				return
			}
		}

		resp, err := svcs.thread.CreateThreadInviteVerified(threadID, callerUserID, &domain.InvitePartyCmd{
			Role:        req.Role,
			AccessLevel: accessLevel,
			ExpiresIn:   expiresIn,
		})
		if err != nil {
			switch {
			case errors.Is(err, shderrors.ErrThreadNotFound):
				c.JSON(http.StatusNotFound, gin.H{"error": shderrors.ErrThreadNotFound.Error()})
			case errors.Is(err, shderrors.ErrAccessDenied):
				c.JSON(http.StatusForbidden, gin.H{"error": "access_denied"})
			default:
				if de := shderrors.GetDomainError(err); de != nil {
					c.JSON(de.Code, gin.H{"error": de.Message})
					return
				}
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create invitation"})
			}
			return
		}
		c.JSON(http.StatusCreated, dto.InvitePartyResponse{
			Action:      resp.Action,
			Status:      resp.Status,
			ThreadToken: resp.ThreadToken,
			Role:        resp.Role,
			AccessLevel: resp.AccessLevel,
			ExpiresAt:   resp.ExpiresAt,
			Message:     resp.Message,
		})
	})
}

func classifyInviteCallerFromContext(c *gin.Context) (isHuman, known bool) {
	if raw, ok := c.Get(sharedauth.CtxClaims); ok {
		if claims, ok := raw.(*sharedauth.TokenClaims); ok && claims != nil {
			switch claims.PrincipalType {
			case "user":
				return true, true
			case "service_account":
				return false, true
			}
		}
	}
	if sessionAuth, _ := c.Get(sharedauth.CtxSessionAuth); sessionAuth == true {
		return true, true
	}
	return false, false
}

func writeTeamError(c *gin.Context, err error) {
	if status, ok := teams.HTTPStatus(err); ok {
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": "team_operation_failed"})
}
