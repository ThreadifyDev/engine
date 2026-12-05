package service

import (
	"context"

	"threadify-go/shared/management/domain"
	"threadify-go/shared/repository"

	"go.uber.org/zap"
)

type EntityProfileTypeService struct {
	repo   repository.EntityProfileTypeRepository
	logger *zap.Logger
}

func NewEntityProfileTypeService(
	repo repository.EntityProfileTypeRepository,
	logger *zap.Logger,
) *EntityProfileTypeService {
	return &EntityProfileTypeService{
		repo:   repo,
		logger: logger,
	}
}

func (s *EntityProfileTypeService) ListEntityProfileTypes(
	ctx context.Context,
	companyID string,
) ([]*domain.EntityProfileType, error) {
	types, err := s.repo.GetProfileTypesByCompanyID(ctx, companyID)
	if err != nil {
		s.logger.Error("failed to list entity profile types", zap.Error(err))
		return nil, err
	}

	s.logger.Info("entity profile types fetched successfully", zap.Int("count", len(types)))
	return types, nil
}

func (s *EntityProfileTypeService) ListMetricsTemplates(
	ctx context.Context,
) ([]*domain.MetricsTemplate, error) {
	templates, err := s.repo.ListMetricsTemplates(ctx)
	if err != nil {
		s.logger.Error("failed to list metrics templates", zap.Error(err))
		return nil, err
	}

	return templates, nil
}

func (s *EntityProfileTypeService) ArchiveEntityProfileType(
	ctx context.Context,
	companyID string,
	profileSlug string,
) error {
	profileType, err := s.repo.GetProfileTypeByType(ctx, companyID, profileSlug)
	if err != nil {
		return err
	}
	if err := requireTeamAccess(ctx, profileType.TeamID); err != nil {
		return err
	}
	if err := s.repo.ArchiveProfileType(ctx, companyID, profileType.ID); err != nil {
		s.logger.Error("failed to archive entity profile type", zap.Error(err))
		return err
	}

	s.logger.Info("entity profile type archived successfully", zap.String("slug", profileSlug))
	return nil
}
