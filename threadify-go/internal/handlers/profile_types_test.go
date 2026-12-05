package handlers

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	"threadify-go/shared/registry"
	"threadify-go/shared/repository"
)

type profileLookup struct {
	repository.EntityProfileTypeRepository
	value *domain.EntityProfileType
}

func (r *profileLookup) GetProfileTypeByID(context.Context, string) (*domain.EntityProfileType, error) {
	return r.value, nil
}

type profileWrites struct {
	repository.EntityProfileRepository
	called bool
	err    error
}

func (r *profileWrites) CreateProfile(context.Context, *domain.EntityProfile) error {
	r.called = true
	return r.err
}
func TestProfileCreationScopeAndQuota(t *testing.T) {
	for _, test := range []struct {
		name, company string
		code          int
		err           error
	}{
		{"another tenant", "other-company", 404, nil},
		{"quota", "company-a", 429, registry.ErrLimit},
		{"license unavailable", "company-a", 503, registry.ErrUnverified},
	} {
		t.Run(test.name, func(t *testing.T) {
			types := &profileLookup{value: &domain.EntityProfileType{ID: "e3bb38a5-c3d0-42fc-b59c-d3882d06c627", CompanyID: test.company}}
			profiles := &profileWrites{err: test.err}
			r := gin.New()
			r.PUT("/", func(c *gin.Context) { c.Set(sharedauth.CtxCompanyID, "company-a") }, PutProfile(types, profiles))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"type_id":"e3bb38a5-c3d0-42fc-b59c-d3882d06c627","ref_value":"C-1","name":"Customer"}`)))
			require.Equal(t, test.code, w.Code, w.Body.String())
			require.Equal(t, test.code != 404, profiles.called)
		})
	}
}
