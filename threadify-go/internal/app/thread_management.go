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
	RulebookName    *string           `json:"rulebookName"`
	RulebookVersion *int              `json:"rulebookVersion"`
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
	req, ids, pgFilter, ok := h.bindAndValidateDeleteRequest(c)
	if !ok {
		return
	}
	ctx, ok := h.applyDeleteTeamFilter(c, companyID, req.Filter)
	if !ok {
		return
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
		c.JSON(http.StatusOK, deleteThreadsResponse{
			Matched:        matched,
			Running:        initialRunning,
			SkippedRunning: skippedRunning,
			Remaining:      remainingDeletable(matched, initialRunning, req.IncludeRunning),
		})
		return
	}

	totalDeleted, totalDeletedRunning, stoppedByBudget, ok := h.runDeleteBatches(c, ctx, companyID, ids, pgFilter, req.IncludeRunning)
	if !ok {
		return
	}
	remaining, ok := h.countRemainingAfterDelete(c, ctx, companyID, ids, pgFilter, req.IncludeRunning, stoppedByBudget, totalDeleted, totalDeletedRunning)
	if !ok {
		return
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

func remainingDeletable(matched, running int, includeRunning bool) int {
	if includeRunning {
		return matched
	}
	return max(0, matched-running)
}

func (h *threadManagementHandler) bindAndValidateDeleteRequest(c *gin.Context) (*deleteThreadsRequest, []string, *postgres.ThreadFilter, bool) {
	var req deleteThreadsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return nil, nil, nil, false
	}
	ids := normalizeStringSlice(req.IDs)
	hasIDs, hasFilter := len(ids) > 0, req.Filter != nil
	if !hasIDs && !hasFilter {
		c.JSON(http.StatusBadRequest, gin.H{"error": "either ids or filter is required"})
		return nil, nil, nil, false
	}
	if hasIDs && hasFilter {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ids and filter are mutually exclusive"})
		return nil, nil, nil, false
	}
	if req.IncludeRunning && !h.checkDeleteRunningPermission(c) {
		return nil, nil, nil, false
	}
	pgFilter, err := normalizeDeleteFilter(req.Filter)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return nil, nil, nil, false
	}
	return &req, ids, pgFilter, true
}

func (h *threadManagementHandler) checkDeleteRunningPermission(c *gin.Context) bool {
	names, _ := c.Get(sharedauth.CtxRoles)
	assigned, _ := names.([]string)
	if err := requirePermission(h.rbacLoader, assigned, "thread.delete.running"); err != nil {
		c.AbortWithStatusJSON(err.Status, err.Fields)
		return false
	}
	return true
}

func (h *threadManagementHandler) applyDeleteTeamFilter(c *gin.Context, companyID string, filter *deleteThreadsFilterRequest) (context.Context, bool) {
	ctx := sharedauth.ContextFromGin(c)
	if filter == nil {
		return ctx, true
	}
	var pool *pgxpool.Pool
	if h.threadRepo != nil {
		pool = h.threadRepo.GetPool()
	}
	filteredCtx, err := postgres.ApplyThreadTeamFilter(ctx, pool, companyID, filter.Team)
	if err != nil {
		h.logger.Error("failed to resolve team filter for delete", zap.Error(err))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to query threads for deletion"})
		return nil, false
	}
	return filteredCtx, true
}

func (h *threadManagementHandler) runDeleteBatches(
	c *gin.Context,
	ctx context.Context,
	companyID string,
	ids []string,
	pgFilter *postgres.ThreadFilter,
	includeRunning bool,
) (totalDeleted, totalDeletedRunning int, stoppedByBudget, ok bool) {
	actorLabel := callerLabel(c)
	startedAt := time.Now()
	for {
		batchDeleted, batchRunning, batchCount, err := h.deleteBatch(ctx, companyID, ids, pgFilter, includeRunning, actorLabel)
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
			return 0, 0, false, false
		}
		totalDeleted += batchDeleted
		totalDeletedRunning += batchRunning
		if batchCount < deleteBatchSize {
			return totalDeleted, totalDeletedRunning, false, true
		}
		if time.Since(startedAt) >= deleteRequestBudget {
			return totalDeleted, totalDeletedRunning, true, true
		}
	}
}

func (h *threadManagementHandler) countRemainingAfterDelete(
	c *gin.Context,
	ctx context.Context,
	companyID string,
	ids []string,
	pgFilter *postgres.ThreadFilter,
	includeRunning, stoppedByBudget bool,
	totalDeleted, totalDeletedRunning int,
) (int, bool) {
	if !stoppedByBudget {
		return 0, true
	}
	remMatched, remRunning, err := h.threadRepo.CountThreadsForDelete(ctx, companyID, ids, pgFilter)
	if err != nil {
		h.logger.Error("failed to count remaining threads after delete", zap.Error(err))
		c.JSON(http.StatusInternalServerError, gin.H{
			"error":          fmt.Sprintf("deleted %d threads but failed to count the remaining ones", totalDeleted),
			"deleted":        totalDeleted,
			"deletedRunning": totalDeletedRunning,
		})
		return 0, false
	}
	return remainingDeletable(remMatched, remRunning, includeRunning), true
}

func classifyDeleteTargets(targets []postgres.DeleteTarget) (batchIDs, runningIDs []string, wasRunning map[string]bool) {
	batchIDs = make([]string, 0, len(targets))
	runningIDs = make([]string, 0)
	wasRunning = make(map[string]bool)
	for _, tgt := range targets {
		batchIDs = append(batchIDs, tgt.ID)
		if domain.NormalizeThreadStatus(tgt.Status).IsOpen() {
			runningIDs = append(runningIDs, tgt.ID)
			wasRunning[tgt.ID] = true
		}
	}
	return batchIDs, runningIDs, wasRunning
}

func (h *threadManagementHandler) finishDeleteCleanup(batchIDs []string, notices []*service.RunningDeleteNotice, affectedProfileIDs []string) {
	postCtx, cancelPost := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelPost()
	if h.threadService != nil {
		h.threadService.EvictThreadStatesBatch(postCtx, batchIDs)
		h.threadService.FinishRunningDelete(notices)
	}
	if h.metricsRepo != nil {
		for _, pid := range affectedProfileIDs {
			_ = h.metricsRepo.InvalidateEntityMetrics(postCtx, pid)
		}
	}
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

	// Running threads: resolve who to tell now, while thread_access rows still exist,
	// but send nothing and cancel no timers until the delete has committed.
	batchIDs, runningIDs, wasRunning := classifyDeleteTargets(targets)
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

	h.finishDeleteCleanup(batchIDs, notices, purgeRes.AffectedProfileIDs)
	return purgeRes.Deleted, len(runningIDs), len(targets), nil
}

func parseEndThreadRequest(c *gin.Context) (domain.ThreadStatus, string, bool) {
	var req endThreadRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return "", "", false
	}
	rawStatus := strings.TrimSpace(req.Status)
	if rawStatus == "" {
		return domain.ThreadStatusCancelled, strings.TrimSpace(req.Reason), true
	}
	parsed, ok := domain.ParseThreadStatus(rawStatus)
	if !ok || !parsed.IsValidEndStatus(false) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid status: must be completed or cancelled"})
		return "", "", false
	}
	return parsed, strings.TrimSpace(req.Reason), true
}

func (h *threadManagementHandler) verifyEndThreadVisibility(c *gin.Context, ctx context.Context, threadID string) bool {
	if h.threadService != nil {
		return true
	}
	scope := postgres.TeamScopeFromContext(ctx)
	if scope.All {
		return true
	}
	var pool *pgxpool.Pool
	if h.threadRepo != nil {
		pool = h.threadRepo.GetPool()
	}
	visible, visErr := scope.ThreadVisible(ctx, pool, threadID)
	if visErr != nil {
		h.logger.Error("failed to check thread team visibility", zap.String("thread_id", threadID), zap.Error(visErr))
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to verify thread access"})
		return false
	}
	if !visible {
		c.JSON(http.StatusNotFound, gin.H{"error": "thread not found"})
		return false
	}
	return true
}

func (h *threadManagementHandler) writeEndThreadError(c *gin.Context, threadID string, err error) {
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
	status, reason, ok := parseEndThreadRequest(c)
	if !ok {
		return
	}
	ctx := sharedauth.ContextFromGin(c)
	if !h.verifyEndThreadVisibility(c, ctx, threadID) {
		return
	}

	err := h.threadService.EndThreadByManagement(ctx, companyID, threadID, callerLabel(c), status, reason, time.Now().UTC())
	if err != nil {
		h.writeEndThreadError(c, threadID, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"threadId": threadID, "status": status.String()})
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

func normalizeRefsMap(refs map[string]string) map[string]string {
	if len(refs) == 0 {
		return nil
	}
	out := make(map[string]string, len(refs))
	for k, v := range refs {
		if tk := strings.TrimSpace(k); tk != "" {
			out[tk] = v
		}
	}
	return out
}

func applyDeleteFilterTimestamps(f *deleteThreadsFilterRequest, out *postgres.ThreadFilter) error {
	fields := []struct {
		name string
		src  *string
		dst  **string
	}{
		{"startedAfter", f.StartedAfter, &out.StartedAfter},
		{"startedBefore", f.StartedBefore, &out.StartedBefore},
		{"completedAfter", f.CompletedAfter, &out.CompletedAfter},
		{"completedBefore", f.CompletedBefore, &out.CompletedBefore},
	}
	for _, field := range fields {
		ts, err := normalizeTimestamp(field.src)
		if err != nil {
			return fmt.Errorf("%s: %w", field.name, err)
		}
		*field.dst = ts
	}
	return nil
}

func normalizeDeleteFilter(f *deleteThreadsFilterRequest) (*postgres.ThreadFilter, error) {
	if f == nil {
		return nil, nil
	}
	out := &postgres.ThreadFilter{
		Actor:           trimOptString(f.Actor),
		RulebookName:    trimOptString(f.RulebookName),
		RulebookVersion: f.RulebookVersion,
		Tags:            normalizeStringSlice(f.Tags),
		Refs:            normalizeRefsMap(f.Refs),
		RefKey:          trimOptString(f.RefKey),
		RefValue:        trimOptString(f.RefValue),
	}
	if out.RulebookVersion != nil && out.RulebookName == nil {
		return nil, errors.New("rulebookVersion requires rulebookName")
	}
	if s := trimOptString(f.Status); s != nil {
		if _, ok := domain.ParseThreadStatus(*s); !ok {
			return nil, fmt.Errorf("invalid status %q", *s)
		}
		out.Status = s
	}
	if err := applyDeleteFilterTimestamps(f, out); err != nil {
		return nil, err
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
