package service

import (
	"context"
	"errors"
	sharedauth "threadify-go/shared/auth"
	"time"

	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/ports"
	"threadify-go/shared/management/utils"

	"go.uber.org/zap"
)

const defaultServiceAccountRole = "standard_service"

type APIKeyService struct {
	apiKeyRepo         domain.APIKeyRepository
	serviceAccountRepo domain.ServiceAccountRepository
	userRoleRepo       domain.UserRoleRepository
	rbacLoader         ports.RBACRoleLoader
	logger             *zap.Logger
}

func NewAPIKeyService(
	apiKeyRepo domain.APIKeyRepository,
	serviceAccountRepo domain.ServiceAccountRepository,
	userRoleRepo domain.UserRoleRepository,
	rbacLoader ports.RBACRoleLoader,
	logger *zap.Logger,
) *APIKeyService {
	return &APIKeyService{
		apiKeyRepo:         apiKeyRepo,
		serviceAccountRepo: serviceAccountRepo,
		userRoleRepo:       userRoleRepo,
		rbacLoader:         rbacLoader,
		logger:             logger,
	}
}

func (s *APIKeyService) CreateAPIKey(
	ctx context.Context,
	userID string,
	companyID string,
	req *domain.CreateAPIKeyCmd,
) (*domain.APIKeyCredentials, error) {
	if req.Name == "" {
		return nil, ErrApiKeyNameRequired
	}
	if req.ExpiresAt != nil && (req.ExpiresIn != nil || !req.ExpiresAt.After(time.Now())) {
		return nil, ErrInvalidApiKeyExpiry
	}

	key, err := utils.GenerateAPIKey()
	if err != nil {
		s.logger.Error("create api key: failed to generate key",
			zap.String("company_id", companyID),
			zap.Error(err),
		)
		return nil, err
	}

	var expiresAt *time.Time
	if req.ExpiresIn != nil && *req.ExpiresIn > 0 {
		expiry := time.Now().AddDate(0, 0, *req.ExpiresIn)
		expiresAt = &expiry
	} else if req.ExpiresAt != nil {
		expiry := req.ExpiresAt.UTC()
		expiresAt = &expiry
	}

	keyHash := utils.HashAPIKey(key)
	keyPrefix := utils.GetKeyPrefix(key)

	if req.ServiceAccountID != nil {
		apiKey := &domain.APIKey{
			ID:               utils.GenerateID(),
			KeyHash:          keyHash,
			KeyPrefix:        keyPrefix,
			Name:             req.Name,
			ServiceAccountID: req.ServiceAccountID,
			CompanyID:        companyID,
			ExpiresAt:        expiresAt,
			CreatedAt:        time.Now(),
		}
		callerTeam, restricted := sharedauth.CallerTeamScope(ctx)
		if err := s.apiKeyRepo.CreateForExistingServiceAccount(ctx, apiKey, restricted, callerTeam); err != nil {
			s.logger.Error("create api key: failed for existing service account",
				zap.String("company_id", companyID),
				zap.String("service_account_id", *req.ServiceAccountID),
				zap.Error(err),
			)
			return nil, err
		}
		s.logger.Info("create api key: key created",
			zap.String("key_id", apiKey.ID),
			zap.String("key_prefix", keyPrefix),
			zap.String("company_id", companyID),
			zap.String("name", req.Name),
		)
		return &domain.APIKeyCredentials{
			Key:       key,
			KeyPrefix: keyPrefix,
			APIKey:    apiKey,
		}, nil
	}

	role := defaultServiceAccountRole
	if req.CreateServiceAccount && req.ServiceAccountRole != nil {
		role = *req.ServiceAccountRole
	}
	if req.CreateServiceAccount {
		apiLevelRoles := s.rbacLoader.GetRolesByLevel("api_level")
		if _, exists := apiLevelRoles[role]; !exists {
			s.logger.Warn("resolve service account: invalid role",
				zap.String("role", role),
				zap.String("company_id", companyID),
			)
			return nil, ErrInvalidServiceAccountRole
		}
	}
	saName := req.Name
	if !req.CreateServiceAccount {
		saName += " (auto-generated)"
	}
	teamID, err := resolveCreateTeamID(ctx, req.TeamID)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	sa := &domain.ServiceAccount{
		ID:        utils.GenerateID(),
		CompanyID: companyID,
		TeamID:    teamID,
		Name:      saName,
		IsActive:  true,
		CreatedBy: &userID,
		CreatedAt: now,
		UpdatedAt: now,
	}
	apiKey := &domain.APIKey{
		ID:               utils.GenerateID(),
		KeyHash:          keyHash,
		KeyPrefix:        keyPrefix,
		Name:             req.Name,
		ServiceAccountID: &sa.ID,
		CompanyID:        companyID,
		ExpiresAt:        expiresAt,
		CreatedAt:        now,
	}
	if err := s.apiKeyRepo.CreateWithNewServiceAccountAndRole(ctx, sa, role, userID, apiKey); err != nil {
		s.logger.Error("create api key: failed pipelined create",
			zap.String("company_id", companyID),
			zap.String("name", req.Name),
			zap.Error(err),
		)
		return nil, err
	}
	s.logger.Info("create api key: key created",
		zap.String("key_id", apiKey.ID),
		zap.String("key_prefix", keyPrefix),
		zap.String("company_id", companyID),
		zap.String("name", req.Name),
	)
	return &domain.APIKeyCredentials{
		Key:       key,
		KeyPrefix: keyPrefix,
		APIKey:    apiKey,
	}, nil
}

func (s *APIKeyService) ListAPIKeys(ctx context.Context, companyID string) ([]*domain.APIKey, error) {
	if callerTeam, restricted := sharedauth.CallerTeamScope(ctx); restricted {
		if callerTeam == "" {
			return []*domain.APIKey{}, nil
		}
		callerUserID, _ := ctx.Value(sharedauth.CtxUserID).(string)
		keys, err := s.apiKeyRepo.FindByCompanyAndTeamScope(ctx, companyID, callerTeam, callerUserID)
		if err != nil {
			s.logger.Error("list api keys: failed to fetch team-scoped keys",
				zap.String("company_id", companyID),
				zap.String("team_id", callerTeam),
				zap.Error(err),
			)
			return nil, err
		}
		return keys, nil
	}

	keys, err := s.apiKeyRepo.FindByCompanyID(ctx, companyID)
	if err != nil {
		s.logger.Error("list api keys: failed to fetch keys",
			zap.String("company_id", companyID),
			zap.Error(err),
		)
		return nil, err
	}
	return keys, nil
}

func (s *APIKeyService) RevokeAPIKey(ctx context.Context, keyID, companyID string) error {
	callerTeam, restricted := sharedauth.CallerTeamScope(ctx)
	callerUserID, _ := ctx.Value(sharedauth.CtxUserID).(string)
	if err := s.apiKeyRepo.RevokeScoped(ctx, keyID, companyID, restricted, callerTeam, callerUserID); err != nil {
		if !errors.Is(err, ErrApiKeyNotFound) && !errors.Is(err, ErrUnauthorized) && !errors.Is(err, ErrForbidden) {
			s.logger.Error("revoke api key: failed to revoke",
				zap.String("key_id", keyID),
				zap.Error(err),
			)
		}
		return err
	}
	s.logger.Info("revoke api key: key revoked",
		zap.String("key_id", keyID),
		zap.String("company_id", companyID),
	)
	return nil
}

func (s *APIKeyService) ValidateAPIKey(ctx context.Context, key string) (*domain.APIKey, error) {
	keyHash := utils.HashAPIKey(key)

	apiKey, userActive, err := s.apiKeyRepo.FindByHashWithUserStatus(ctx, keyHash)
	if err != nil {
		if errors.Is(err, ErrApiKeyNotFound) {
			return nil, ErrInvalidApiKey
		}
		s.logger.Error("validate api key: failed to fetch key", zap.Error(err))
		return nil, err
	}
	if apiKey == nil {
		return nil, ErrInvalidApiKey
	}
	if apiKey.RevokedAt != nil {
		s.logger.Warn("validate api key: key revoked", zap.String("key_id", apiKey.ID))
		return nil, ErrApiKeyRevoked
	}
	if apiKey.ExpiresAt != nil && apiKey.ExpiresAt.Before(time.Now()) {
		s.logger.Warn("validate api key: key expired",
			zap.String("key_id", apiKey.ID),
			zap.Time("expires_at", *apiKey.ExpiresAt),
		)
		return nil, ErrApiKeyExpiredAPI
	}
	if apiKey.UserID != nil && apiKey.ServiceAccountID == nil && sharedauth.HasActiveBrowserService() && !userActive {
		return nil, ErrInvalidApiKey
	}
	return apiKey, nil
}
