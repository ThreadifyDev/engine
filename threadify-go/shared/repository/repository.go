package repository

import (
	"context"

	"threadify-go/shared/domain"
)

//go:generate mockgen -package=sharedmocks -destination=../mocks/repository_mocks.go -source=repository.go

type EntityProfileTypeRepository interface {
	GetProfileTypesByCompanyID(ctx context.Context, companyID string) ([]*domain.EntityProfileType, error)
	GetProfileTypeByID(ctx context.Context, profileTypeID string) (*domain.EntityProfileType, error)
	GetProfileTypeByType(ctx context.Context, companyID, profileType string) (*domain.EntityProfileType, error)
	ArchiveProfileTypeBySlug(ctx context.Context, companyID, slug string) (bool, error)
	ListMetricsTemplates(ctx context.Context) ([]*domain.MetricsTemplate, error)
	GetMetricsTemplate(ctx context.Context, templateID string) (*domain.MetricsTemplate, error)
}
type EntityProfileRepository interface {
	UpsertNamedProfile(ctx context.Context, candidateID, companyID, profileTypeID, refKey, name string) (*domain.EntityProfile, error)
	GetProfileWithTypeByID(ctx context.Context, companyID, profileID string) (*domain.EntityProfile, *domain.EntityProfileType, error)
	GetProfileWithTypeByTypeName(ctx context.Context, companyID, typeSlug, refKey string) (*domain.EntityProfile, *domain.EntityProfileType, error)
	ListProfilesWithType(ctx context.Context, companyID, typeName, search string, limit, offset int) ([]*domain.EntityProfile, int, *domain.EntityProfileType, error)
}
