package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/repository/postgres"
	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/rbac"
	"threadify-go/shared/teams"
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

		var threadCompanyID, threadOwnerID string
		err := pool.QueryRow(ctx, `SELECT company_id, COALESCE(owner_id, '') FROM threads WHERE id = $1`, threadID).Scan(&threadCompanyID, &threadOwnerID)
		if errors.Is(err, pgx.ErrNoRows) {
			c.JSON(http.StatusNotFound, gin.H{"error": shderrors.ErrThreadNotFound.Error()})
			return
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "invite_check_failed"})
			return
		}
		if threadCompanyID != callerCompanyID {
			c.JSON(http.StatusForbidden, gin.H{"error": "access_denied"})
			return
		}

		if !sharedauth.CallerSeesAllTeams(ctx) {
			ok, err := teams.ThreadHasWriteTeam(ctx, pool, threadID, sharedauth.CallerTeamID(ctx))
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "invite_check_failed"})
				return
			}
			if !ok {
				c.JSON(http.StatusForbidden, gin.H{"error": "access_denied"})
				return
			}
		}

		isHuman, err := isHumanInviteCaller(ctx, pool, c, callerUserID, callerCompanyID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "invite_check_failed"})
			return
		}
		if !isHuman {
			if svcs.threadAccess == nil {
				c.JSON(http.StatusForbidden, gin.H{"error": "access_denied"})
				return
			}
			hasInviteAccess, err := svcs.threadAccess.CheckThreadAccess(ctx, threadID, callerUserID, "thread.invite", &domain.Thread{
				ID:        threadID,
				OwnerID:   threadOwnerID,
				CompanyID: threadCompanyID,
			})
			if err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "invite_check_failed"})
				return
			}
			if !hasInviteAccess {
				c.JSON(http.StatusForbidden, gin.H{"error": "access_denied"})
				return
			}
		}

		resp, err := svcs.thread.CreateThreadInvite(ctx, threadID, callerUserID, callerCompanyID, &domain.InvitePartyCmd{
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

func isHumanInviteCaller(ctx context.Context, pool *pgxpool.Pool, c *gin.Context, userID, companyID string) (bool, error) {
	if raw, ok := c.Get(sharedauth.CtxClaims); ok {
		if claims, ok := raw.(*sharedauth.TokenClaims); ok && claims != nil {
			switch claims.PrincipalType {
			case "user":
				return true, nil
			case "service_account":
				return false, nil
			}
		}
	}
	if sessionAuth, _ := c.Get(sharedauth.CtxSessionAuth); sessionAuth == true {
		return true, nil
	}
	if userID == "" || companyID == "" || pool == nil {
		return false, nil
	}
	var exists bool
	err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = $1 AND company_id = $2)`, userID, companyID).Scan(&exists)
	return exists, err
}

func writeTeamError(c *gin.Context, err error) {
	if status, ok := teams.HTTPStatus(err); ok {
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": "team_operation_failed"})
}
