package service_test

import (
	"context"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"
	"github.com/threadify/engine/internal/service/tests/common"
	"go.uber.org/zap"
)

var testScopeResolverCfg = &config.Config{
	NotificationSystem: config.NotificationSystemConfig{
		DefaultScope: "owner",
		Scopes: map[string]config.ScopeConfig{
			"owner":       {Permissions: []string{"*"}},
			"participant": {Permissions: []string{"read"}},
			"observer":    {Permissions: []string{"read_limited"}},
		},
	},
}

func TestScopeResolver_ValidateConfig(t *testing.T) {
	tests := []struct {
		name      string
		cfg       *config.Config
		wantErr   bool
		wantIsErr error
	}{
		{
			name:      "missing default scope",
			cfg:       &config.Config{NotificationSystem: config.NotificationSystemConfig{Scopes: map[string]config.ScopeConfig{}}},
			wantErr:   true,
			wantIsErr: service.ErrConfigMissingDefaultScope,
		},
		{
			name: "default scope missing from scopes map",
			cfg: &config.Config{NotificationSystem: config.NotificationSystemConfig{
				DefaultScope: "owner",
				Scopes:       map[string]config.ScopeConfig{"other": {Permissions: []string{"a"}}},
			}},
			wantErr: true,
		},
		{
			name: "scope has no permissions",
			cfg: &config.Config{NotificationSystem: config.NotificationSystemConfig{
				DefaultScope: "owner",
				Scopes:       map[string]config.ScopeConfig{"owner": {}},
			}},
			wantErr: true,
		},
		{
			name:    "valid config",
			cfg:     testScopeResolverCfg,
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := service.NewScopeResolver(tc.cfg, nil, zap.NewNop())
			err := r.ValidateConfig()
			if tc.wantErr {
				require.Error(t, err)
				if tc.wantIsErr != nil {
					require.ErrorIs(t, err, tc.wantIsErr)
				}
				return
			}
			require.NoError(t, err)
		})
	}
}

type scopeResolveCase struct {
	name string

	threadID      string
	userID        string
	role          string
	isCreator     bool
	explicitScope *string

	expectThreadCall bool
	thread           *domain.Thread
	threadErr        error

	want    string
	wantErr bool
}

func TestScopeResolver_ResolveScope_Creator(t *testing.T) {
	r := service.NewScopeResolver(testScopeResolverCfg, nil, zap.NewNop())
	got, err := r.ResolveScope(context.Background(), "t1", "u1", "merchant", true, nil)
	require.NoError(t, err)
	require.Equal(t, "owner", got)
}

func TestScopeResolver_ResolveScope_ExplicitScope(t *testing.T) {
	tests := []struct {
		name          string
		explicitScope string
		want          string
		wantErr       bool
	}{
		{
			name:          "empty string means no scope",
			explicitScope: "",
			want:          "",
		},
		{
			name:          "unrecognised scope errors",
			explicitScope: "nope",
			wantErr:       true,
		},
		{
			name:          "valid scope is returned as-is",
			explicitScope: "observer",
			want:          "observer",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := service.NewScopeResolver(testScopeResolverCfg, nil, zap.NewNop())
			got, err := r.ResolveScope(context.Background(), "t1", "u1", "", false, common.Ptr(tc.explicitScope))
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestScopeResolver_ResolveScope_Lookup(t *testing.T) {
	tests := []scopeResolveCase{
		{
			name: "thread without explicit scope falls back to system default",
			role: "merchant",
			want: "owner",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			defer ctrl.Finish()

			threadRepo := enginemocks.NewMockThreadRepository(ctrl)
			r := service.NewScopeResolver(testScopeResolverCfg, threadRepo, zap.NewNop())
			got, err := r.ResolveScope(context.Background(), "t1", "u1", tc.role, false, nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
