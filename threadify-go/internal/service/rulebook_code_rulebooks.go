package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/mapper"
	"github.com/threadify/engine/internal/repository/postgres"

	"github.com/threadify/engine/pkg/rulebook"
)

type rulebookCodeImportShareWalker struct {
	ctx        context.Context
	repo       domain.RulebookRepository
	companyID  string
	rootTeamID string
	overrides  map[string]*rulebook.Rulebook
	visited    map[string]bool
}

// validateImportSharing rejects importing any non-overridden rulebook
// (directly or transitively, including through local overrides) when the
// target rulebook is not shared with the importing rulebook's owning team.
// Admins do not bypass this check.
func validateImportSharing(
	ctx context.Context,
	repo domain.RulebookRepository,
	companyID string,
	rootTeamID string,
	rb *rulebook.Rulebook,
	overrides map[string]*rulebook.Rulebook,
) error {
	if rb == nil || len(rb.Imports) == 0 || repo == nil {
		return nil
	}
	w := &rulebookCodeImportShareWalker{
		ctx:        ctx,
		repo:       repo,
		companyID:  companyID,
		rootTeamID: rootTeamID,
		overrides:  overrides,
		visited:    map[string]bool{},
	}
	return w.walk(rb.Name, rootTeamID, "", rb.Imports, 1)
}

func (w *rulebookCodeImportShareWalker) fetchBatch(
	imports []rulebook.ImportRef,
) (map[string]domain.RulebookWithSelectedVersion, map[string]*domain.StoredRulebook, error) {
	bNames := make([]string, 0, len(imports))
	bVers := make([]int, 0, len(imports))
	for _, imp := range imports {
		if w.overrides[imp.Name] != nil {
			continue
		}
		reqVer := 0
		if imp.Version != nil {
			reqVer = *imp.Version
		}
		bNames = append(bNames, imp.Name)
		bVers = append(bVers, reqVer)
	}
	if len(bNames) == 0 {
		return nil, nil, nil
	}
	return w.repo.GetRulebooksAndVersionsBatch(w.ctx, w.companyID, bNames, bVers)
}

func (w *rulebookCodeImportShareWalker) walk(
	parentName, parentTeamID, parentTeamLabel string,
	imports []rulebook.ImportRef,
	depth int,
) error {
	if depth > rulebook.MaxImportDepth {
		return nil
	}
	batchItems, batchRulebooks, err := w.fetchBatch(imports)
	if err != nil {
		return err
	}
	for _, imp := range imports {
		if err := w.checkImport(parentName, parentTeamID, parentTeamLabel, imp, depth, batchItems, batchRulebooks); err != nil {
			return err
		}
	}
	return nil
}

func (w *rulebookCodeImportShareWalker) checkOverride(ov *rulebook.Rulebook, parentTeamLabel string, depth int) error {
	key := ov.Name + "@override"
	if w.visited[key] {
		return nil
	}
	w.visited[key] = true
	if len(ov.Imports) == 0 {
		return nil
	}
	return w.walk(ov.Name, w.rootTeamID, parentTeamLabel, ov.Imports, depth+1)
}

func rulebookCodeImportNotSharedErr(parentName, impName, parentTeamID, parentTeamLabel string, depth int) error {
	if depth == 1 {
		return &ImportNotSharedError{
			Message: fmt.Sprintf("%s is no longer shared with your team. Remove the import to publish.", impName),
		}
	}
	label := parentTeamLabel
	if label == "" {
		label = parentTeamID
	}
	return &ImportNotSharedError{
		Message: fmt.Sprintf("%s imports %s, which is no longer shared with team %s.", parentName, impName, label),
	}
}

func rulebookCodeResolveImportVersion(c *domain.StoredRulebook, imp rulebook.ImportRef) (int, int) {
	if imp.Version != nil {
		return *imp.Version, *imp.Version
	}
	if c.LiveVersion != nil && *c.LiveVersion > 0 {
		return *c.LiveVersion, 0
	}
	return c.LatestVersion, 0
}

func (w *rulebookCodeImportShareWalker) walkStoredDependency(
	c *domain.StoredRulebook,
	item domain.RulebookWithSelectedVersion,
	depth int,
) error {
	vCopy := item.Version
	if !isCodeRulebookVersion(&vCopy) {
		return nil
	}
	depRB, err := rulebook.Compile(vCopy.Content, rulebook.DefaultLimits)
	if err != nil || len(depRB.Imports) == 0 {
		return nil
	}
	return w.walk(c.Name, c.TeamID, c.SharingState().TeamLabel(), depRB.Imports, depth+1)
}

func (w *rulebookCodeImportShareWalker) checkImport(
	parentName, parentTeamID, parentTeamLabel string,
	imp rulebook.ImportRef,
	depth int,
	batchItems map[string]domain.RulebookWithSelectedVersion,
	batchRulebooks map[string]*domain.StoredRulebook,
) error {
	if ov := w.overrides[imp.Name]; ov != nil {
		return w.checkOverride(ov, parentTeamLabel, depth)
	}
	c := batchRulebooks[imp.Name]
	if c == nil {
		return nil
	}
	if !c.AllowsTeamImport(parentTeamID) {
		return rulebookCodeImportNotSharedErr(parentName, imp.Name, parentTeamID, parentTeamLabel, depth)
	}
	verNum, reqVer := rulebookCodeResolveImportVersion(c, imp)
	key := fmt.Sprintf("%s@%d", c.Name, verNum)
	if w.visited[key] {
		return nil
	}
	w.visited[key] = true
	item, ok := batchItems[fmt.Sprintf("%s@%d", imp.Name, reqVer)]
	if !ok {
		return nil
	}
	return w.walkStoredDependency(c, item, depth)
}

// compileUpload checks uploaded rulebook code in the sandbox. The upload is
// the CommonJS JavaScript the CLI compiles from a .rulebook.ts file.
func compileUpload(source string) (*rulebook.Rulebook, int, interface{}) {
	compiled, err := rulebook.Compile(source, rulebook.DefaultLimits)
	if err != nil {
		return nil, 400, map[string]interface{}{
			"message": "Rulebook is not valid",
			"errors":  []string{strings.TrimPrefix(err.Error(), rulebook.ErrInvalidRulebook.Error()+": ")},
		}
	}
	return compiled, 0, nil
}

func (s *RulebookService) resolveImporterTeamID(ctx context.Context, companyID, callerTeamID string) string {
	if callerTeamID != "" {
		return callerTeamID
	}
	pp, ok := s.repo.(rulebookPoolProvider)
	if !ok || pp.Pool() == nil {
		return ""
	}
	defID, err := teams.DefaultID(ctx, pp.Pool(), companyID)
	if err != nil {
		return ""
	}
	return defID
}

func (s *RulebookService) mapCreateRulebookError(err error) (int, interface{}) {
	if errors.Is(err, shderrors.ErrRulebookAlreadyExists) {
		return 400, map[string]string{"message": "A rulebook with this name already exists; publish a new version instead"}
	}
	if status, ok := teams.HTTPStatus(err); ok {
		return status, map[string]string{"message": err.Error()}
	}
	s.logger.Error("failed to create rulebook", zap.Error(err))
	return 500, map[string]string{"message": "Failed to create rulebook"}
}

func (s *RulebookService) serializeRulebookResponse(rb *domain.StoredRulebook, ver *domain.StoredRulebookVersion) (int, interface{}) {
	versionDTO, err := mapper.ToRulebookVersionDTO(ver, rb.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize version"}
	}
	return 200, RulebookResponse{Rulebook: mapper.ToRulebookDTO(rb), RulebookVersion: versionDTO}
}

func (s *RulebookService) createCodeRulebook(ctx context.Context, ownerID, companyID, createdBy, source string) (int, interface{}) {
	callerTeamID, restricted := sharedauth.CallerTeamScope(ctx)
	if restricted && callerTeamID == "" {
		return 403, map[string]string{"message": "Access denied: caller has no assigned team"}
	}
	compiled, status, resp := compileUpload(source)
	if status != 0 {
		return status, resp
	}
	importerTeamID := s.resolveImporterTeamID(ctx, companyID, callerTeamID)
	if err := validateImportSharing(ctx, s.repo, companyID, importerTeamID, compiled, nil); err != nil {
		return 403, map[string]string{"message": err.Error()}
	}
	if status, resp := s.enforceCredits(ctx, companyID); status != 0 {
		return status, resp
	}
	graphJSON, err := codeRulebookGraphJSON(compiled)
	if err != nil {
		return 500, map[string]string{"message": "Failed to describe rulebook"}
	}

	hash := calculateContentHash(source)
	now := time.Now()
	liveVer := 1
	rulebookModel := &domain.StoredRulebook{
		ID:            uuid.New().String(),
		Name:          compiled.Name,
		TeamID:        callerTeamID,
		ContentHash:   &hash,
		LatestVersion: 1,
		LiveVersion:   &liveVer,
		OwnerID:       ownerID,
		CompanyID:     companyID,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	versionModel := &domain.StoredRulebookVersion{
		ID:          uuid.New().String(),
		Version:     1,
		Content:     source,
		Source:      source,
		ContentHash: hash,
		RulebookID:  rulebookModel.ID,
		CreatedBy:   createdBy,
		Graph:       graphJSON,
		Status:      domain.RulebookVersionStatusLive,
		Origin:      domain.RulebookVersionOriginDashboard,
		PublishedAt: &now,
		PublishedBy: &createdBy,
		Imports:     domainImportsFromRulebook(compiled),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.repo.CreateRulebookWithVersion(ctx, rulebookModel, versionModel); err != nil {
		return s.mapCreateRulebookError(err)
	}
	return s.serializeRulebookResponse(rulebookModel, versionModel)
}

func (s *RulebookService) validateCodeRulebookUpdate(
	ctx context.Context,
	existing *domain.StoredRulebook,
	source string,
) (*rulebook.Rulebook, string, int, interface{}) {
	compiled, status, resp := compileUpload(source)
	if status != 0 {
		return nil, "", status, resp
	}
	if err := validateImportSharing(ctx, s.repo, existing.CompanyID, existing.TeamID, compiled, nil); err != nil {
		return nil, "", 403, map[string]string{"message": err.Error()}
	}
	if compiled.Name != existing.Name {
		return nil, "", 400, map[string]string{"message": "The rulebook is named \"" + compiled.Name + "\" but this rulebook is \"" + existing.Name + "\""}
	}
	hash := calculateContentHash(source)
	if existing.ContentHash != nil && *existing.ContentHash == hash {
		return nil, "", 400, map[string]string{"message": "Rulebook content has not changed"}
	}
	if status, resp := s.enforceCredits(ctx, existing.CompanyID); status != 0 {
		return nil, "", status, resp
	}
	return compiled, hash, 0, nil
}

func (s *RulebookService) updateCodeRulebook(ctx context.Context, rulebookID, companyID, createdBy, source string) (int, interface{}) {
	existing, err := s.repo.GetByIDAndCompany(ctx, rulebookID, companyID)
	if err != nil {
		return 404, map[string]string{"message": "Rulebook not found or you don't have permission to update it"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	compiled, hash, status, resp := s.validateCodeRulebookUpdate(ctx, existing, source)
	if status != 0 {
		return status, resp
	}
	graphJSON, err := codeRulebookGraphJSON(compiled)
	if err != nil {
		return 500, map[string]string{"message": "Failed to describe rulebook"}
	}

	next := existing.LatestVersion + 1
	now := time.Now()
	version := &domain.StoredRulebookVersion{
		ID:          uuid.New().String(),
		Version:     next,
		Content:     source,
		Source:      source,
		ContentHash: hash,
		RulebookID:  rulebookID,
		CreatedBy:   createdBy,
		Graph:       graphJSON,
		Status:      domain.RulebookVersionStatusLive,
		Origin:      domain.RulebookVersionOriginDashboard,
		PublishedAt: &now,
		PublishedBy: &createdBy,
		Imports:     domainImportsFromRulebook(compiled),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	updated, err := s.repo.UpdateAndCreateVersion(ctx, domain.UpdateRulebookParams{
		RulebookID:      rulebookID,
		Description:     existing.Description,
		ContentHash:     hash,
		LatestVersion:   next,
		LiveVersion:     &next,
		ExpectedVersion: existing.LatestVersion,
		UpdatedAt:       now,
	}, version, true)
	if err != nil {
		if strings.Contains(err.Error(), "concurrent update detected") {
			return 409, map[string]string{"message": "The rulebook was updated by another process. Please refresh and try again."}
		}
		return 500, map[string]string{"message": "Failed to update rulebook"}
	}
	return s.serializeRulebookResponse(updated, version)
}
