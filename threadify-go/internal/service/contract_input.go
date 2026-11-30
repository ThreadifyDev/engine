package service

import (
	"context"
	"errors"

	"github.com/threadify/engine/internal/domain"
	"threadify-go/shared/actionmapping"
)

type contractInputMatch struct {
	classification string
	step           string
	message        string
}

// matchContractInput shares version-pinned input mappings across capture
// sources. Only an authored mapping records a captured UI action as a mapped step.
func (s *ThreadService) matchContractInput(ctx context.Context, thread *domain.Thread, name string) (contractInputMatch, error) {
	result := contractInputMatch{classification: "substep"}
	version := 0
	if thread.ContractVersion != nil {
		version = *thread.ContractVersion
	} else if s.codeRulebooks != nil {
		resolved, _, err := s.codeRulebooks.Resolve(ctx, thread.ContractName, 0, thread.CompanyID)
		if err != nil {
			return result, errors.New("rulebook unavailable")
		}
		version = resolved
	}
	if s.browserActionMappings != nil {
		settings, err := s.browserActionMappings.Load(ctx, thread.CompanyID)
		if err != nil {
			return result, errors.New("input mappings unavailable")
		}
		if rule, ok := actionmapping.Match(settings.Rules, thread.ContractName, version, name); ok {
			result.step = rule.Step
			result.classification = "mapped_step"
			return result, nil
		}
	}
	return result, nil
}
