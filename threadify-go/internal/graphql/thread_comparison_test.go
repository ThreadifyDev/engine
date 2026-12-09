package graphql

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
)

type stubComparisonThreadRepo struct {
	thread *domain.Thread
	err    error
}

func (s *stubComparisonThreadRepo) GetThreadWithPermissionCheck(_ context.Context, threadID, companyID string) (*domain.Thread, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.thread == nil || s.thread.ID != threadID || s.thread.CompanyID != companyID {
		return nil, shderrors.ErrAccessDenied
	}
	return s.thread, nil
}

func (s *stubComparisonThreadRepo) GetCompletedSteps(context.Context, string, ...domain.ThreadReadOptions) ([]string, error) {
	return nil, nil
}

func (s *stubComparisonThreadRepo) GetPostgresRepo() *postgres.ThreadRepository { return nil }

type stubComparisonAccessRepo struct{}

func (stubComparisonAccessRepo) CheckUserReadPermission(context.Context, string, string) (*domain.PermissionCheckResult, error) {
	return &domain.PermissionCheckResult{HasAccess: true, HasFullRead: true}, nil
}

type stubComparisonStepRepo struct {
	steps []*domain.StepStateInfo
}

func (s *stubComparisonStepRepo) GetStepsWithPermissionCheck(context.Context, string, string, string, *domain.PermissionCheckResult, *string, *string, *string) ([]*domain.StepStateInfo, error) {
	return s.steps, nil
}

func (s *stubComparisonStepRepo) GetStepHistoryWithPermissionCheck(context.Context, string, string, string, int, int, *string, *string, *string, *string) ([]domain.StepHistory, error) {
	return nil, nil
}

func TestThreadComparisonFlowQuery(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	resolver := &Resolver{
		threadRepo: &stubComparisonThreadRepo{
			thread: &domain.Thread{
				ID:        "th-cmp-1",
				CompanyID: "co-1",
				OwnerID:   "user-1",
				Status:    domain.ThreadStatusActive,
				StartedAt: now,
			},
		},
		accessRepo: stubComparisonAccessRepo{},
		stepStateRepo: &stubComparisonStepRepo{
			steps: []*domain.StepStateInfo{
				{
					ThreadID:       "th-cmp-1",
					StepName:       "ingest_order",
					IdempotencyKey: "k-1",
					Status:         "success",
					FirstSeenAt:    now.Add(time.Second),
					LastUpdatedAt:  now.Add(2 * time.Second),
					ActorService:   "orders-api",
				},
			},
		},
	}

	// 1. Unauthenticated caller is rejected.
	_, err := resolver.Query().ThreadComparisonFlow(context.Background(), "th-cmp-1")
	require.Error(t, err)
	require.Contains(t, err.Error(), "authentication required")

	// 2. Wrong company is denied.
	otherCtx := context.WithValue(context.Background(), sharedauth.CtxUserID, "user-2")
	otherCtx = context.WithValue(otherCtx, sharedauth.CtxCompanyID, "co-other")
	otherCtx = context.WithValue(otherCtx, sharedauth.CtxRoles, []string{"member"})
	_, err = resolver.Query().ThreadComparisonFlow(otherCtx, "th-cmp-1")
	require.Error(t, err)
	require.Contains(t, err.Error(), "access denied")

	// 3. Authorized caller gets assembled comparison flow.
	authCtx := context.WithValue(context.Background(), sharedauth.CtxUserID, "user-1")
	authCtx = context.WithValue(authCtx, sharedauth.CtxCompanyID, "co-1")
	authCtx = context.WithValue(authCtx, sharedauth.CtxRoles, []string{"member"})
	res, err := resolver.Query().ThreadComparisonFlow(authCtx, "th-cmp-1")
	require.NoError(t, err)
	require.Equal(t, "th-cmp-1", res.ThreadID)
	require.Equal(t, "active", res.ThreadStatus)
	require.False(t, res.HasRulebook)
	require.Len(t, res.Nodes, 2) // $thread.started + ingest_order
	require.Len(t, res.Edges, 1) // actual_sequence edge
}
