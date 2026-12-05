package handlers

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/rbac"
)

const viewTypeID = "6e9f8212-d54d-4c86-9f67-c0aa9b213d11"

type viewStoreStub struct {
	company string
	calls   int
	err     error
}

func (s *viewStoreStub) Get(_ context.Context, company, id string) (*domain.SavedProfileView, error) {
	s.company = company
	s.calls++
	return &domain.SavedProfileView{ProfileTypeID: id, Requests: []domain.ProfileViewRequest{}}, s.err
}

func viewRoles(t *testing.T) *rbac.Loader {
	t.Helper()
	fs := fstest.MapFS{"permissions": {Data: []byte(`{}`)}, "roles": {Data: []byte(`{"app_level":{"editor":{"permissions":["entity_profile_type.read","entity_profile_type.update"]},"reader":{"permissions":["entity_profile_type.read"]}},"api_level":{"service":{"permissions":["entity_profile_type.*"]}}}`)}}
	roles, err := rbac.NewLoaderFromFS(fs, "permissions", "roles")
	require.NoError(t, err)
	return roles
}

// Reads are the entityProfileView GraphQL query, which calls View directly.
func TestProfileViewReadPermissionsAndScope(t *testing.T) {
	for _, tc := range []struct {
		role, company, id string
		err               error
		status            int
	}{
		{"reader", "company", viewTypeID, nil, 200},
		{"editor", "company", viewTypeID, nil, 200},
		{"service", "company", viewTypeID, nil, 200},
		{"unknown", "company", viewTypeID, nil, 403},
		{"editor", "", viewTypeID, nil, 401},
		{"editor", "company", "not-a-uuid", nil, 400},
		{"editor", "company", viewTypeID, domain.ErrProfileMetricBinding, 400},
		{"editor", "company", viewTypeID, serror.ErrEntityProfileTypeNotFound, 404},
		{"editor", "company", viewTypeID, errors.New("password=private database internal"), 500},
	} {
		t.Run(tc.role+tc.company+tc.id, func(t *testing.T) {
			store := &viewStoreStub{err: tc.err}
			out, err := NewProfileViewHandler(store, viewRoles(t)).View(context.Background(), "actor", tc.company, []string{tc.role}, tc.id)
			if tc.status != 200 {
				var refused *sharedauth.ReadError
				require.ErrorAs(t, err, &refused)
				require.Equal(t, tc.status, refused.Status)
				require.NotContains(t, refused.Error(), "private")
				if tc.err == nil {
					require.Zero(t, store.calls)
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, "company", store.company)
			require.Equal(t, tc.role == "editor" || tc.role == "service", out["can_manage"])
		})
	}
}
