package graphql

import (
	"context"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	mock_domain "github.com/threadify/engine/internal/service/mocks/engine"
)

func viewerContext(userID string) context.Context {
	ctx := context.WithValue(context.Background(), sharedauth.CtxUserID, userID)
	ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "company-1")
	return context.WithValue(ctx, sharedauth.CtxRoles, []string{"member"})
}

func TestViewerCanWrite(t *testing.T) {
	ctrl := gomock.NewController(t)
	access := mock_domain.NewMockLiveAccessRepository(ctrl)
	access.EXPECT().GetUserAccess(gomock.Any(), "thread-1", "stranger").Return(nil, errors.New("no access")).AnyTimes()
	resolver := &threadResolver{&Resolver{
		threadAccessService: service.NewThreadAccessService(access, nil, nil, zap.NewNop()),
	}}
	active := &domain.Thread{ID: "thread-1", OwnerID: "owner", Status: domain.ThreadStatusActive}

	ok, err := resolver.ViewerCanWrite(viewerContext("owner"), active)
	require.NoError(t, err)
	require.True(t, ok, "thread owner can write")

	ok, err = resolver.ViewerCanWrite(viewerContext("stranger"), active)
	require.NoError(t, err)
	require.False(t, ok, "caller without thread access cannot write")

	closed := &domain.Thread{ID: "thread-1", OwnerID: "owner", Status: domain.ThreadStatusCompleted}
	ok, err = resolver.ViewerCanWrite(viewerContext("owner"), closed)
	require.NoError(t, err)
	require.False(t, ok, "nobody can write to a finished thread")

	ok, err = resolver.ViewerCanWrite(context.Background(), active)
	require.NoError(t, err)
	require.False(t, ok, "unauthenticated caller cannot write")
}
