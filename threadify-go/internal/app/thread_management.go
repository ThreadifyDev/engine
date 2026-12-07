package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/rbac"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/retention"
	"github.com/threadify/engine/internal/service"
)

const (
	deleteBatchSize     = 100
	deleteRequestBudget = 15 * time.Second
)

type threadManagementHandler struct {
	threadRepo    *postgres.ThreadRepository
	threadService *service.ThreadService
	metricsRepo   *postgres.MetricsRepository
	rbacLoader    *rbac.Loader
	logger        *zap.Logger
}

func mountThreadManagementRoutes(
	v1 *gin.RouterGroup,
	threadRepo *postgres.ThreadRepository,
	threadService *service.ThreadService,
	metricsRepo *postgres.MetricsRepository,
	roles *rbac.Loader,
	logger *zap.Logger,
) {
	if logger == nil {
		logger = zap.NewNop()
	}
	h := &threadManagementHandler{
		threadRepo:    threadRepo,
		threadService: threadService,
		metricsRepo:   metricsRepo,
		rbacLoader:    roles,
		logger:        logger,
	}
	guard := func(permission string) gin.HandlerFunc { return managementPermission(roles, permission) }
	v1.POST("/threads/delete", guard("thread.delete"), h.DeleteThreads)
	v1.POST("/threads/:id/end", guard("thread.end"), h.EndThread)
}

type deleteThreadsFilterRequest struct {
	Actor           *string           `json:"actor"`
	ContractName    *string           `json:"contractName"`
	ContractVersion *int              `json:"contractVersion"`
	Status          *string           `json:"status"`
	Tags            []string          `json:"tags"`
	Refs            map[string]string `json:"refs"`
	RefKey          *string           `json:"refKey"`
	RefValue        *string           `json:"refValue"`
	StartedAfter    *string           `json:"startedAfter"`
	StartedBefore   *string           `json:"startedBefore"`
	CompletedAfter  *string           `json:"completedAfter"`
	CompletedBefore *string           `json:"completedBefore"`
	Team            *string           `json:"team"`
}

type deleteThreadsRequest struct {
	IDs            []string                    `json:"ids"`
	Filter         *deleteThreadsFilterRequest `json:"filter"`
	IncludeRunning bool                        `json:"includeRunning"`
	DryRun         bool                        `json:"dryRun"`
}

type deleteThreadsResponse struct {
	Matched        int `json:"matched"`
	Running        int `json:"running"`
	Deleted        int `json:"deleted"`
	DeletedRunning int `json:"deletedRunning"`
	SkippedRunning int `json:"skippedRunning"`
	Remaining      int `json:"remaining"`
}

type endThreadRequest struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func (h *threadManagementHandler) DeleteThreads(c *gin.Context) {
	companyID := strings.TrimSpace(c.GetString(sharedauth.CtxCompanyID))
	if companyID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}

	var req deleteThreadsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}

	ids := normalizeStringSlice(req.IDs)
	hasIDs := len(ids) > 0
	hasFilter := req.Filter != nil
	if !hasIDs && !hasFilter {
		c.JSON(http.StatusBadRequest, gin.H{"error": "either ids or filter is required"})
		return
	}
	if hasIDs && hasFilter {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ids and filter are mutually exclusive"})
		return
	}

	if req.IncludeRunning {
		names, _ := c.Get(sharedauth.CtxRoles)
		assigned, _ := names.([]string)
		if err := requirePermission(h.rbacLoader, assigned, "thread.delete.running"); err != nil {
			c.AbortWithStatusJSON(err.Status, err.Fields)
			return
		}
	}

	pgFilter, err := normalizeDeleteFilter(req.Filter)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	ctx := sharedauth.ContextFromGin(c)
	if req.Filter != nil {
		var pool *pgxpool.Pool
		if h.threadRepo != nil {
			pool = h.threadRepo.GetPool()
		}
		ctx, err = postgres.ApplyThreadTeamFilter(ctx, pool, companyID, req.Filter.Team)
		if err != nil {
			h.logger.Error("failed to resolve team filter for delete", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query threads for deletion"})
			return
		}
	}
	matched, initialRunning, err := h.threadRepo.CountThreadsForDelete(ctx, companyID, ids, pgFilter)
	if err != nil {
		h.logger.Error("failed to count threads for delete", zap.Error(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query threads for deletion"})
		return
	}

	skippedRunning := 0
	if !req.IncludeRunning {
		skippedRunning = initialRunning
	}

	if req.DryRun {
		remaining := matched
		if !req.IncludeRunning {
			remaining = max(0, matched-initialRunning)
		}
		c.JSON(http.StatusOK, deleteThreadsResponse{
			Matched:        matched,
			Running:        initialRunning,
			Deleted:        0,
			DeletedRunning: 0,
			SkippedRunning: skippedRunning,
			Remaining:      remaining,
		})
		return
	}

	actorLabel := callerLabel(c)
	startedAt := time.Now()
	totalDeleted := 0
	totalDeletedRunning := 0

	stoppedByBudget := false
	for {
		batchDeleted, batchRunning, batchCount, err := h.deleteBatch(ctx, companyID, ids, pgFilter, req.IncludeRunning, actorLabel)
		if err != nil {
			h.logger.Error("bulk thread delete batch failed", zap.Int("deleted_before_error", totalDeleted), zap.Error(err))
			msg := "failed to delete threads"
			if totalDeleted > 0 {
				msg = fmt.Sprintf("failed to delete threads after deleting %d", totalDeleted)
			}
			c.JSON(http.StatusInternalServerError, gin.H{
				"error":          msg,
				"deleted":        totalDeleted,
				"deletedRunning": totalDeletedRunning,
			})
			return
		}
		totalDeleted += batchDeleted
		totalDeletedRunning += batchRunning
		if batchCount < deleteBatchSize {
			break
		}
		if time.Since(startedAt) >= deleteRequestBudget {
			stoppedByBudget = true
			break
		}
	}

	remaining := 0
	if stoppedByBudget {
		remMatched, remRunning, err := h.threadRepo.CountThreadsForDelete(ctx, companyID, ids, pgFilter)
		if err != nil {
			h.logger.Error("failed to count remaining threads after delete", zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{
				"error":          fmt.Sprintf("deleted %d threads but failed to count the remaining ones", totalDeleted),
				"deleted":        totalDeleted,
				"deletedRunning": totalDeletedRunning,
			})
			return
		}
		remaining = remMatched
		if !req.IncludeRunning {
			remaining = max(0, remMatched-remRunning)
		}
	}

	c.JSON(http.StatusOK, deleteThreadsResponse{
		Matched:        matched,
		Running:        initialRunning,
		Deleted:        totalDeleted,
		DeletedRunning: totalDeletedRunning,
		SkippedRunning: skippedRunning,
		Remaining:      remaining,
	})
}

func (h *threadManagementHandler) deleteBatch(
	ctx context.Context,
	companyID string,
	ids []string,
	filter *postgres.ThreadFilter,
	includeRunning bool,
	actorLabel string,
) (deleted int, deletedRunning int, locked int, err error) {
	pool := h.threadRepo.GetPool()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("begin delete tx: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()

	targets, err := h.threadRepo.SelectThreadsForDeleteTx(ctx, tx, companyID, ids, filter, includeRunning, deleteBatchSize)
	if err != nil {
		return 0, 0, 0, err
	}
	if len(targets) == 0 {
		return 0, 0, 0, nil
	}

	batchIDs := make([]string, 0, len(targets))
	runningIDs := make([]string, 0)
	wasRunning := make(map[string]bool)
	// Running threads: resolve who to tell now, while thread_access rows still exist,
	// but send nothing and cancel no timers until the delete has committed.
	for _, tgt := range targets {
		batchIDs = append(batchIDs, tgt.ID)
		if tgt.Status == string(domain.ThreadStatusActive) {
			runningIDs = append(runningIDs, tgt.ID)
			wasRunning[tgt.ID] = true
			deletedRunning++
		}
	}
	var notices []*service.RunningDeleteNotice
	if h.threadService != nil && len(runningIDs) > 0 {
		notices = h.threadService.PrepareRunningDeletesBatch(ctx, runningIDs, actorLabel)
	}

	purgeRes, err := retention.PurgeThreadsTx(ctx, tx, companyID, batchIDs, retention.PurgeOptions{
		DeletedBy:             actorLabel,
		Reason:                "manual",
		WasRunning:            wasRunning,
		PruneOrphanedProfiles: true,
	})
	if err != nil {
		return 0, 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, 0, fmt.Errorf("commit delete tx: %w", err)
	}

	postCtx, cancelPost := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelPost()
	if h.threadService != nil {
		h.threadService.EvictThreadStatesBatch(postCtx, batchIDs)
		h.threadService.FinishRunningDelete(notices)
	}
	if h.metricsRepo != nil {
		for _, pid := range purgeRes.AffectedProfileIDs {
			_ = h.metricsRepo.InvalidateEntityMetrics(postCtx, pid)
		}
	}

	return purgeRes.Deleted, deletedRunning, len(targets), nil
}

func (h *threadManagementHandler) EndThread(c *gin.Context) {
	companyID := strings.TrimSpace(c.GetString(sharedauth.CtxCompanyID))
	if companyID == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	threadID := strings.TrimSpace(c.Param("id"))
	if threadID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "thread id is required"})
		return
	}

	var req endThreadRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = string(domain.ThreadStatusCancelled)
	}
	if status != string(domain.ThreadStatusCancelled) && status != string(domain.ThreadStatusCompleted) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid status: must be completed or cancelled"})
		return
	}

	ctx := sharedauth.ContextFromGin(c)
	if h.threadService == nil {
		scope := postgres.TeamScopeFromContext(ctx)
		if !scope.All {
			var pool *pgxpool.Pool
			if h.threadRepo != nil {
				pool = h.threadRepo.GetPool()
			}
			visible, visErr := scope.ThreadVisible(ctx, pool, threadID)
			if visErr != nil {
				h.logger.Error("failed to check thread team visibility", zap.String("thread_id", threadID), zap.Error(visErr))
				c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to verify thread access"})
				return
			}
			if !visible {
				c.JSON(http.StatusNotFound, gin.H{"error": "thread not found"})
				return
			}
		}
	}

	actorLabel := callerLabel(c)
	err := h.threadService.EndThreadByManagement(
		ctx,
		companyID,
		threadID,
		actorLabel,
		status,
		strings.TrimSpace(req.Reason),
		time.Now().UTC(),
	)
	if err != nil {
		switch {
		case errors.Is(err, shderrors.ErrThreadNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "thread not found"})
		case errors.Is(err, service.ErrThreadAlreadyEnded):
			c.JSON(http.StatusConflict, gin.H{"error": "thread has already ended"})
		case errors.Is(err, service.ErrInvalidThreadStatus):
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid status: must be completed or cancelled"})
		default:
			h.logger.Error("failed to end thread via management API", zap.String("thread_id", threadID), zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to end thread"})
		}
		return
	}

	c.JSON(http.StatusOK, gin.H{"threadId": threadID, "status": status})
}

func callerLabel(c *gin.Context) string {
	if email := strings.TrimSpace(c.GetString(sharedauth.CtxEmail)); email != "" {
		return email
	}
	if uid := strings.TrimSpace(c.GetString(sharedauth.CtxUserID)); uid != "" {
		return uid
	}
	return "unknown"
}

func normalizeStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func normalizeDeleteFilter(f *deleteThreadsFilterRequest) (*postgres.ThreadFilter, error) {
	if f == nil {
		return nil, nil
	}
	out := &postgres.ThreadFilter{
		Actor:           trimOptString(f.Actor),
		ContractName:    trimOptString(f.ContractName),
		ContractVersion: f.ContractVersion,
		Tags:            normalizeStringSlice(f.Tags),
		RefKey:          trimOptString(f.RefKey),
		RefValue:        trimOptString(f.RefValue),
	}
	if out.ContractVersion != nil && out.ContractName == nil {
		return nil, errors.New("contractVersion requires contractName")
	}
	if s := trimOptString(f.Status); s != nil {
		switch domain.ThreadStatus(*s) {
		case domain.ThreadStatusActive,
			domain.ThreadStatusCompleted,
			domain.ThreadStatusCancelled,
			domain.ThreadStatusClosed,
			domain.ThreadStatusFailed:
			out.Status = s
		default:
			return nil, fmt.Errorf("invalid status %q", *s)
		}
	}
	if len(f.Refs) > 0 {
		out.Refs = make(map[string]string, len(f.Refs))
		for k, v := range f.Refs {
			tk := strings.TrimSpace(k)
			if tk == "" {
				continue
			}
			out.Refs[tk] = v
		}
	}
	var err error
	if out.StartedAfter, err = normalizeTimestamp(f.StartedAfter); err != nil {
		return nil, fmt.Errorf("startedAfter: %w", err)
	}
	if out.StartedBefore, err = normalizeTimestamp(f.StartedBefore); err != nil {
		return nil, fmt.Errorf("startedBefore: %w", err)
	}
	if out.CompletedAfter, err = normalizeTimestamp(f.CompletedAfter); err != nil {
		return nil, fmt.Errorf("completedAfter: %w", err)
	}
	if out.CompletedBefore, err = normalizeTimestamp(f.CompletedBefore); err != nil {
		return nil, fmt.Errorf("completedBefore: %w", err)
	}
	return out, nil
}

func trimOptString(s *string) *string {
	if s == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*s)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func normalizeTimestamp(s *string) (*string, error) {
	trimmed := trimOptString(s)
	if trimmed == nil {
		return nil, nil
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, *trimmed); err == nil {
			formatted := t.UTC().Format(time.RFC3339Nano)
			return &formatted, nil
		}
	}
	return nil, errors.New("must be RFC3339 or YYYY-MM-DD")
}
