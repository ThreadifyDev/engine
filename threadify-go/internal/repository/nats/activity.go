package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
)

// Repository-level sentinel errors.
var errNATSPublisherNotAvailable = errors.New("NATS publisher not available")

// ActivityRepository publishes activity, validation, and step-state archival events to NATS JetStream.
type ActivityRepository struct {
	natsPublisher *ArchivalPublisher
	postgresRepo  PostgresActivityRepository
	logger        *zap.Logger
}

// PostgresActivityRepository defines the interface for PostgreSQL activity operations.
type PostgresActivityRepository interface {
	GetActivityLog(ctx context.Context, threadID string) ([]map[string]interface{}, error)
}

// NewActivityRepository creates a new activity repository.
func NewActivityRepository(natsPublisher *ArchivalPublisher, logger *zap.Logger) *ActivityRepository {
	return &ActivityRepository{
		natsPublisher: natsPublisher,
		logger:        logger,
	}
}

// NewActivityRepositoryWithPostgres creates a new activity repository with PostgreSQL fallback.
func NewActivityRepositoryWithPostgres(natsPublisher *ArchivalPublisher, postgresRepo PostgresActivityRepository, logger *zap.Logger) *ActivityRepository {
	return &ActivityRepository{
		natsPublisher: natsPublisher,
		postgresRepo:  postgresRepo,
		logger:        logger,
	}
}

func (r *ActivityRepository) publishWithTimeout(ctx context.Context, publish func(context.Context) error) error {
	pubCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return publish(pubCtx)
}

func (r *ActivityRepository) RecordAccessGranted(ctx context.Context, threadID, userID string, access *domain.UserAccess, invitedBy, serviceName, runtimeRole string) error {
	if r.natsPublisher == nil {
		return nil
	}

	eventType := "access_granted"
	if invitedBy != "self" && len(access.Roles) > 1 {
		eventType = "role_added"
	}

	rolesJSON, err := json.Marshal(access.Roles)
	if err != nil {
		return fmt.Errorf("marshal roles: %w", err)
	}
	permissionsJSON, err := json.Marshal(access.Permissions)
	if err != nil {
		return fmt.Errorf("marshal permissions: %w", err)
	}

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishThreadAccess(pubCtx, map[string]interface{}{
			"threadId":     threadID,
			"userId":       userID,
			"roles":        string(rolesJSON),
			"runtime_role": runtimeRole,
			"permissions":  string(permissionsJSON),
			"grantedBy":    invitedBy,
			"grantedAt":    access.GrantedAt,
			"status":       access.Status,
			"eventType":    eventType,
		})
	}); err != nil {
		r.logger.Error("failed to publish thread access to NATS",
			zap.String("thread_id", threadID),
			zap.String("user_id", userID),
			zap.Error(err),
		)
	}

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishActivityLog(pubCtx, map[string]interface{}{
			"threadId":     threadID,
			"type":         "access_granted",
			"actor":        userID,
			"actorService": serviceName,
			"role":         strings.Join(access.Roles, ","),
			"runtimeRole":  runtimeRole,
			"method":       "direct",
		})
	}); err != nil {
		r.logger.Error("failed to publish access granted activity to NATS",
			zap.String("thread_id", threadID),
			zap.String("user_id", userID),
			zap.Error(err),
		)
	}

	return nil
}

func (r *ActivityRepository) RecordInvitationUsed(ctx context.Context, threadID, userID, role, invitedBy, serviceName string) error {
	if r.natsPublisher == nil {
		return nil
	}

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishActivityLog(pubCtx, map[string]interface{}{
			"threadId":     threadID,
			"type":         "invitation_used",
			"actor":        userID,
			"actorService": serviceName,
			"role":         role,
			"invitedBy":    invitedBy,
			"timestamp":    time.Now().Format(time.RFC3339),
		})
	}); err != nil {
		r.logger.Error("failed to publish invitation used to NATS",
			zap.String("thread_id", threadID),
			zap.String("user_id", userID),
			zap.Error(err),
		)
	}

	return nil
}

func (r *ActivityRepository) RecordThreadCreated(ctx context.Context, threadID, creatorID, creatorRole, serviceName string) error {
	if r.natsPublisher == nil {
		return nil
	}

	now := time.Now().Format(time.RFC3339)

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishThreadMetadata(pubCtx, map[string]interface{}{
			"threadId":    threadID,
			"creatorId":   creatorID,
			"creatorRole": creatorRole,
			"createdAt":   now,
			"status":      "active",
		})
	}); err != nil {
		r.logger.Error("failed to publish thread metadata to NATS",
			zap.String("thread_id", threadID),
			zap.String("creator_id", creatorID),
			zap.Error(err),
		)
	}

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishActivityLog(pubCtx, map[string]interface{}{
			"threadId":     threadID,
			"type":         "thread_created",
			"userId":       creatorID,
			"actor":        creatorID,
			"actorService": serviceName,
			"role":         creatorRole,
			"timestamp":    now,
		})
	}); err != nil {
		r.logger.Error("failed to publish thread created activity to NATS",
			zap.String("thread_id", threadID),
			zap.String("creator_id", creatorID),
			zap.Error(err),
		)
	}

	return nil
}

type validationArchiveSummary struct {
	mappedNotifs         []map[string]interface{}
	issues               []domain.ValidationIssue
	criticalCount        int
	warningCount         int
	minorCount           int
	infoCount            int
	earliestTS           time.Time
	hasViolation         bool
	hasCriticalViolation bool
}

func buildValidationArchiveSummary(
	idempotencyKey string,
	notifications []domain.ValidationNotification,
	hasCriticalViolation bool,
) validationArchiveSummary {
	summary := validationArchiveSummary{
		mappedNotifs:         make([]map[string]interface{}, len(notifications)),
		issues:               make([]domain.ValidationIssue, 0, len(notifications)),
		hasCriticalViolation: hasCriticalViolation,
	}
	for i, n := range notifications {
		summary.mappedNotifs[i] = mapValidationNotification(n, idempotencyKey)
		summary.addNotification(n)
	}
	return summary
}

func mapValidationNotification(n domain.ValidationNotification, idempotencyKey string) map[string]interface{} {
	return map[string]interface{}{
		"notificationId":   n.NotificationID,
		"threadId":         n.ThreadID,
		"stepId":           n.StepID,
		"stepName":         n.StepName,
		"idempotencyKey":   idempotencyKey,
		"ownerId":          n.OwnerID,
		"rulebookName":     n.RulebookName,
		"source":           string(n.Source),
		"notificationType": string(n.NotificationType),
		"stepStatus":       n.StepStatus,
		"status":           n.Status,
		"violationType":    n.ViolationType,
		"severity":         n.Severity,
		"message":          n.Message,
		"details":          n.Details,
		"timestamp":        n.Timestamp,
	}
}

func (s *validationArchiveSummary) addNotification(n domain.ValidationNotification) {
	if !n.Timestamp.IsZero() && (s.earliestTS.IsZero() || n.Timestamp.Before(s.earliestTS)) {
		s.earliestTS = n.Timestamp
	}
	if strings.EqualFold(n.Status, "violated") {
		s.hasViolation = true
	}
	sev := strings.ToLower(strings.TrimSpace(n.Severity))
	switch sev {
	case "critical":
		s.criticalCount++
		s.hasCriticalViolation = true
	case "major", "warning":
		s.warningCount++
	case "minor":
		s.minorCount++
	default:
		s.infoCount++
	}
	s.issues = append(s.issues, domain.ValidationIssue{
		Type:    sev,
		Message: n.Message,
		Rule:    validationRuleName(n),
	})
}

func validationRuleName(n domain.ValidationNotification) string {
	if n.Details != nil {
		if rn, ok := n.Details["rule"].(string); ok && rn != "" {
			return rn
		}
	}
	return n.ViolationType
}

func resolveValidationStepID(stepID, stepName, idempotencyKey string) string {
	if stepName != "" && idempotencyKey != "" {
		return fmt.Sprintf("%s:%s", stepName, idempotencyKey)
	}
	if stepID == "" {
		return stepName
	}
	return stepID
}

func resolveValidationOverallStatus(finalStatus string, hasViolation bool) string {
	if hasViolation {
		return "violated"
	}
	if finalStatus == "" {
		return "passed"
	}
	return finalStatus
}

func (r *ActivityRepository) ArchiveValidationResults(
	ctx context.Context,
	threadID string,
	stepID string,
	stepName string,
	idempotencyKey string,
	notifications []domain.ValidationNotification,
	finalStatus string,
	hasCriticalViolation bool,
) error {
	if r.natsPublisher == nil || len(notifications) == 0 {
		return nil
	}

	summary := buildValidationArchiveSummary(idempotencyKey, notifications, hasCriticalViolation)

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishThreadNotifications(pubCtx, map[string]interface{}{
			"threadId":      threadID,
			"stepId":        stepID,
			"stepName":      stepName,
			"notifications": summary.mappedNotifs,
		})
	}); err != nil {
		r.logger.Error("failed to publish thread notifications to NATS",
			zap.String("thread_id", threadID),
			zap.String("step_id", stepID),
			zap.Error(err),
		)
		return fmt.Errorf("failed to archive notifications: %w", err)
	}

	validationStepID := resolveValidationStepID(stepID, stepName, idempotencyKey)
	overallStatus := resolveValidationOverallStatus(finalStatus, summary.hasViolation)
	earliestTS := summary.earliestTS
	if earliestTS.IsZero() {
		earliestTS = time.Now().UTC()
	}
	validationsJSON, err := json.Marshal(summary.issues)
	if err != nil {
		return fmt.Errorf("marshal validation issues: %w", err)
	}
	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishThreadValidation(pubCtx, map[string]interface{}{
			"validationID":         uuid.New().String(),
			"threadID":             threadID,
			"threadId":             threadID,
			"stepID":               validationStepID,
			"stepName":             stepName,
			"idempotencyKey":       idempotencyKey,
			"timestamp":            earliestTS.UTC().Format(time.RFC3339Nano),
			"validations":          string(validationsJSON),
			"overallStatus":        overallStatus,
			"hasCriticalViolation": summary.hasCriticalViolation,
			"criticalCount":        summary.criticalCount,
			"warningCount":         summary.warningCount,
			"minorCount":           summary.minorCount,
			"infoCount":            summary.infoCount,
			"totalValidations":     len(summary.issues),
		})
	}); err != nil {
		r.logger.Error("failed to publish thread validation results to NATS",
			zap.String("thread_id", threadID),
			zap.String("step_id", validationStepID),
			zap.Error(err),
		)
		return fmt.Errorf("failed to archive validation results: %w", err)
	}

	return nil
}

func (r *ActivityRepository) ArchiveThreadMetadata(ctx context.Context, thread *domain.Thread, status domain.ThreadStatus) error {
	rulebookVersion := "0"
	if thread.RulebookVersion != nil {
		rulebookVersion = fmt.Sprintf("%d", *thread.RulebookVersion)
	}

	rulebookID := ""
	if thread.RulebookID != nil {
		rulebookID = *thread.RulebookID
	}

	completedAt := ""
	if thread.CompletedAt != nil {
		completedAt = thread.CompletedAt.Format(time.RFC3339)
	} else if status == domain.ThreadStatusCompleted {
		completedAt = time.Now().Format(time.RFC3339)
	}

	if r.natsPublisher == nil {
		return nil
	}

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishThreadMetadata(pubCtx, map[string]interface{}{
			"threadId":        thread.ID,
			"ownerId":         thread.OwnerID,
			"companyId":       thread.CompanyID,
			"rulebookId":      rulebookID,
			"rulebookVersion": rulebookVersion,
			"rulebookName":    thread.RulebookName,
			"status":          status.String(),
			"lastHash":        thread.LastHash,
			"startedAt":       thread.StartedAt.Format(time.RFC3339),
			"completedAt":     completedAt,
		})
	}); err != nil {
		r.logger.Error("failed to publish thread metadata to NATS",
			zap.String("thread_id", thread.ID),
			zap.String("status", status.String()),
			zap.Error(err),
		)
	}

	if status != domain.ThreadStatusCompleted {
		return nil
	}

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		return r.natsPublisher.PublishActivityLog(pubCtx, map[string]interface{}{
			"type":         "thread_completed",
			"threadId":     thread.ID,
			"actor":        thread.OwnerID,
			"actorService": "system",
			"finalStatus":  status.String(),
			"lastHash":     thread.LastHash,
			"completedAt":  completedAt,
			"timestamp":    time.Now().Format(time.RFC3339),
		})
	}); err != nil {
		r.logger.Error("failed to publish thread completed activity to NATS",
			zap.String("thread_id", thread.ID),
			zap.Error(err),
		)
	}

	return nil
}

func (r *ActivityRepository) ArchiveStepState(ctx context.Context, stepState *domain.StepStateSnapshot) error {
	if r.natsPublisher == nil {
		return errNATSPublisherNotAvailable
	}

	if err := r.publishWithTimeout(ctx, func(pubCtx context.Context) error {
		data := map[string]interface{}{
			"stepId":         stepState.ID,
			"threadId":       stepState.ThreadID,
			"stepName":       stepState.StepName,
			"idempotencyKey": stepState.IdempotencyKey,
			"status":         stepState.Status,
			"retryCount":     stepState.RetryCount,
			"firstSeenAt":    stepState.FirstSeenAt,
			"lastUpdatedAt":  stepState.LastUpdatedAt,
			"startedAt":      stepState.StartedAt,
			"finishedAt":     stepState.FinishedAt,
			"previousStep":   stepState.PreviousStep,
			"actor":          stepState.Actor,
			"actorService":   stepState.ActorService,
			"latestContext":  stepState.LatestContext,
		}
		if len(stepState.RequiredSteps) > 0 {
			data["requiredSteps"] = stepState.RequiredSteps
		}
		if stepState.SuccessOrder > 0 {
			data["successOrder"] = strconv.FormatInt(stepState.SuccessOrder, 10)
			data["successContext"] = stepState.SuccessContext
		}
		return r.natsPublisher.PublishStepState(pubCtx, data)
	}); err != nil {
		return fmt.Errorf("failed to archive step state to NATS: %w", err)
	}

	r.logger.Info("step state archived",
		zap.String("step_name", stepState.StepName),
		zap.String("thread_id", stepState.ThreadID),
	)
	return nil
}

func (r *ActivityRepository) GetActivityLog(ctx context.Context, threadID string) ([]map[string]interface{}, error) {
	if r.postgresRepo == nil {
		return []map[string]interface{}{}, nil
	}
	return r.postgresRepo.GetActivityLog(ctx, threadID)
}
