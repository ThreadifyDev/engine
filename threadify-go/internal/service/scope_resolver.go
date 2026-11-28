package service

import (
	"context"
	"fmt"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
)

// ScopeResolver handles notification scope resolution for users in threads.
type ScopeResolver struct {
	config     *config.Config
	threadRepo domain.ThreadRepository
	logger     *zap.Logger
}

// NewScopeResolver creates a new scope resolver.
func NewScopeResolver(
	cfg *config.Config,
	threadRepo domain.ThreadRepository,
	logger *zap.Logger,
) *ScopeResolver {
	r := &ScopeResolver{
		config:     cfg,
		threadRepo: threadRepo,
		logger:     logger,
	}

	// Log a warning on misconfiguration but don't fail — defaults will be used.
	if err := r.ValidateConfig(); err != nil {
		r.logger.Warn("configuration validation failed", zap.Error(err))
	}

	return r
}

// ValidateConfig validates the notification system configuration.
func (r *ScopeResolver) ValidateConfig() error {
	if r.config.NotificationSystem.DefaultScope == "" {
		return ErrConfigMissingDefaultScope
	}

	if _, exists := r.config.NotificationSystem.Scopes[r.config.NotificationSystem.DefaultScope]; !exists {
		return fmt.Errorf("default_scope %q does not exist in scopes configuration", r.config.NotificationSystem.DefaultScope)
	}

	for scopeName, scopeConfig := range r.config.NotificationSystem.Scopes {
		if len(scopeConfig.Permissions) == 0 {
			return fmt.Errorf("scope %q has no permissions defined", scopeName)
		}
	}

	return nil
}

// ResolveScope determines the notification scope for a user in a thread.
//
// Resolution order:
//  1. Creator  → always owner
//  2. Explicit scope provided (from invitation)
//  3. System default_scope
func (r *ScopeResolver) ResolveScope(
	_ context.Context,
	threadID, userID, role string,
	isCreator bool,
	explicitScope *string,
) (string, error) {
	scopeFields := r.scopeLogFields(userID, threadID, role)

	if isCreator {
		r.logger.Debug("resolved scope (creator)", append(scopeFields, zap.String("result", domain.AccessLevelOwner))...)
		return domain.AccessLevelOwner, nil
	}

	if explicitScope != nil {
		if *explicitScope == "" {
			r.logger.Debug("resolved scope (explicit none)", scopeFields...)
			return "", nil
		}
		if !r.isValidScope(*explicitScope) {
			r.logger.Error("invalid explicit scope", append(scopeFields, zap.String("scope", *explicitScope))...)
			return "", fmt.Errorf("invalid scope: %q", *explicitScope)
		}
		r.logger.Debug("resolved scope (explicit)", append(scopeFields, zap.String("result", *explicitScope))...)
		return *explicitScope, nil
	}

	systemDefault := r.config.NotificationSystem.DefaultScope
	r.logger.Debug("resolved scope (system default)", append(scopeFields, zap.String("result", systemDefault))...)
	return systemDefault, nil
}

func (r *ScopeResolver) isValidScope(scope string) bool {
	if scope == "" {
		return true
	}
	_, exists := r.config.NotificationSystem.Scopes[scope]
	return exists
}

func (r *ScopeResolver) scopeLogFields(userID, threadID, role string) []zap.Field {
	return []zap.Field{
		zap.String("user_id", userID),
		zap.String("thread_id", threadID),
		zap.String("role", role),
	}
}
