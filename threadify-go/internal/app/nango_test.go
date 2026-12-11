package app

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
)

type nangoReadStore struct{ domain.NangoStore }

func (*nangoReadStore) ResolveTeam(_ context.Context, company, team string) (*domain.FusedTeamInfo, error) {
	return &domain.FusedTeamInfo{CompanyID: company, ID: "team-1", Slug: team}, nil
}
func (*nangoReadStore) GetConnection(context.Context, string, string) (*domain.NangoConnection, error) {
	return nil, domain.ErrNangoConnectionNotFound
}

func TestNangoSettingsReadPermissions(t *testing.T) {
	roles, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	reads := &settingsReads{roles: roles, nango: service.NewNangoService(&nangoReadStore{}, service.NewFusedCipher([]byte("test")), nil, "https://engine.test")}
	for _, role := range []string{"admin", "member", "viewer"} {
		t.Run(role, func(t *testing.T) {
			ctx := context.WithValue(context.Background(), sharedauth.CtxCompanyID, "company")
			ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{role})
			ctx = context.WithValue(ctx, sharedauth.CtxTeamID, "team-1")
			body, err := reads.NangoConnector(ctx, "payments")
			if role == "viewer" {
				var readErr *sharedauth.ReadError
				require.ErrorAs(t, err, &readErr)
				require.Equal(t, http.StatusForbidden, readErr.Status)
				return
			}
			require.NoError(t, err)
			status := body.(service.NangoStatus)
			require.Equal(t, role == "admin", status.CanManage)
			require.Equal(t, "payments", status.Team.Slug)
			ctx = context.WithValue(ctx, sharedauth.CtxOAuthAccess, true)
			_, err = reads.NangoConnector(ctx, "payments")
			require.Error(t, err)
		})
	}
}
