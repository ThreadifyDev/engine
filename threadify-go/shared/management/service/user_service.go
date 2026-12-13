package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	serror "threadify-go/shared/errors"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/utils"

	"go.uber.org/zap"
)

type UserService struct {
	userRepo      domain.UserRepository
	companyRepo   domain.CompanyRepository
	userRoleRepo  domain.UserRoleRepository
	outboxRepo    domain.OutboxRepository
	outboxTrigger OutboxWorkerTrigger
	encryptionKey []byte
	logger        *zap.Logger
}

func NewUserService(
	userRepo domain.UserRepository,
	companyRepo domain.CompanyRepository,
	userRoleRepo domain.UserRoleRepository,
	outboxRepo domain.OutboxRepository,
	outboxTrigger OutboxWorkerTrigger,
	encryptionKey []byte,
	logger *zap.Logger,
) *UserService {
	return &UserService{
		userRepo:      userRepo,
		companyRepo:   companyRepo,
		userRoleRepo:  userRoleRepo,
		outboxRepo:    outboxRepo,
		outboxTrigger: outboxTrigger,
		encryptionKey: encryptionKey,
		logger:        logger,
	}
}

func (s *UserService) GetProfile(ctx context.Context, userID, companyID string) (*domain.UserProfile, error) {
	prof, err := s.userRepo.FindProfileWithCompany(ctx, userID, companyID)
	if err != nil {
		s.logger.Error("get profile: failed joined lookup",
			zap.String("user_id", userID),
			zap.String("company_id", companyID),
			zap.Error(err),
		)
		return nil, err
	}
	return prof, nil
}

func (s *UserService) UpdateProfile(ctx context.Context, userID, companyID string, req *domain.UpdateProfileCmd) (*domain.User, error) {
	updatedUser, err := s.userRepo.UpdateProfileAndCompany(ctx, userID, companyID, req)
	if err != nil {
		s.logger.Error("update profile: failed combined update",
			zap.String("user_id", userID),
			zap.String("company_id", companyID),
			zap.Error(err),
		)
		return nil, err
	}
	s.logger.Info("update profile: profile updated",
		zap.String("user_id", userID),
		zap.String("company_id", companyID),
	)
	return updatedUser, nil
}

func (s *UserService) MarkInstrumentationDone(ctx context.Context, userID string) (*domain.User, error) {
	updatedUser, err := s.userRepo.MarkFirstInstrumentationDoneReturning(ctx, userID)
	if err != nil {
		s.logger.Error("mark instrumentation done: failed",
			zap.String("user_id", userID),
			zap.Error(err),
		)
		return nil, fmt.Errorf("mark instrumentation done: %w", err)
	}
	s.logger.Info("mark instrumentation done: user updated",
		zap.String("user_id", userID),
	)
	return updatedUser, nil
}

func (s *UserService) ListTeamMembers(ctx context.Context, companyID string) ([]*domain.TeamMember, error) {
	members, err := s.userRepo.ListTeamMembersByCompanyID(ctx, companyID)
	if err != nil {
		s.logger.Error("list team members: failed joined query",
			zap.String("company_id", companyID),
			zap.Error(err),
		)
		return nil, fmt.Errorf("list company users: %w", err)
	}
	s.logger.Info("list team members: users fetched successfully",
		zap.String("company_id", companyID),
		zap.Int("count", len(members)),
	)
	return members, nil
}

func (s *UserService) RemoveTeamMember(ctx context.Context, requesterID, companyID, targetUserID string) error {
	if targetUserID == requesterID {
		return serror.NewDomainError("You cannot remove yourself from the team", 400)
	}

	target, roles, err := s.userRepo.FindByIDWithRoles(ctx, targetUserID)
	if err != nil {
		if errors.Is(err, serror.ErrUserNotFound) {
			return serror.NewDomainError("User not found", 404)
		}
		return fmt.Errorf("look up target user: %w", err)
	}
	if err := s.validateRemovableTeamMember(requesterID, companyID, targetUserID, target, roles); err != nil {
		return err
	}

	archivedEmail := target.GenerateArchivedEmail()
	if err := s.userRepo.ArchiveUser(ctx, targetUserID, archivedEmail); err != nil {
		s.logger.Error("remove team member: failed to archive user",
			zap.String("target_user_id", targetUserID),
			zap.Error(err),
		)
		return fmt.Errorf("archive user: %w", err)
	}

	s.logger.Info("remove team member: user archived",
		zap.String("requester_id", requesterID),
		zap.String("target_user_id", targetUserID),
		zap.String("company_id", companyID),
	)
	s.maybeQueueAuthEmailUpdate(ctx, target, archivedEmail, targetUserID)
	return nil
}

func (s *UserService) validateRemovableTeamMember(
	requesterID, companyID, targetUserID string,
	target *domain.User,
	roles []string,
) error {
	if target.CompanyID != companyID {
		s.logger.Warn("remove team member: company mismatch",
			zap.String("requester_id", requesterID),
			zap.String("target_user_id", targetUserID),
			zap.String("expected_company", companyID),
			zap.String("actual_company", target.CompanyID),
		)
		return serror.NewDomainError("User does not belong to your company", 403)
	}
	for _, r := range roles {
		if r == "admin" {
			s.logger.Warn("remove team member: attempt to remove admin",
				zap.String("requester_id", requesterID),
				zap.String("target_user_id", targetUserID),
			)
			return serror.NewDomainError("Cannot remove an administrator", 403)
		}
	}
	return nil
}

func (s *UserService) maybeQueueAuthEmailUpdate(ctx context.Context, target *domain.User, archivedEmail, targetUserID string) {
	if target.AuthUserID == nil || *target.AuthUserID == "" {
		return
	}
	if err := s.queueAuthEmailUpdate(ctx, *target.AuthUserID, archivedEmail, targetUserID); err != nil {
		s.logger.Warn("remove team member: failed to queue auth email update",
			zap.String("target_user_id", targetUserID),
			zap.Error(err),
		)
	}
}

func (s *UserService) queueAuthEmailUpdate(ctx context.Context, authUserID, newEmail, referenceID string) error {
	payload, err := json.Marshal(map[string]string{
		"auth_user_id": authUserID,
		"new_email":    newEmail,
	})
	if err != nil {
		return fmt.Errorf("marshal payload: %w", err)
	}

	encrypted, err := utils.Encrypt(payload, s.encryptionKey)
	if err != nil {
		for i := range payload {
			payload[i] = 0
		}
		return fmt.Errorf("encrypt payload: %w", err)
	}
	for i := range payload {
		payload[i] = 0
	}

	if err := s.outboxRepo.Create(ctx, &domain.OutboxEvent{
		ID:          utils.GenerateID(),
		Type:        domain.EventTypeUpdateAuthUserEmail,
		Payload:     encrypted,
		Status:      domain.OutboxStatusPending,
		MaxRetries:  domain.OutboxDefaultMaxRetries,
		NextRunAt:   time.Now(),
		ReferenceID: referenceID,
	}); err != nil {
		return fmt.Errorf("create outbox event: %w", err)
	}

	if s.outboxTrigger != nil {
		s.outboxTrigger.Trigger()
	}

	return nil
}
