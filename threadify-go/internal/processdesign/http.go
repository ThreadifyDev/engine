package processdesign

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/threadify/engine/pkg/processdocs"
	sharedauth "threadify-go/shared/auth"
)

type ResourceWriter interface {
	Exists(context.Context, string, Artifact) (bool, error)
	Write(context.Context, string, string, CompiledArtifact) (Receipt, error)
}
type ResourceRecoverer interface {
	Recover(context.Context, string, string, CompiledArtifact) (*Receipt, error)
}
type PermissionChecker interface{ HasPermission([]string, string) bool }
type Handler struct {
	Store       Store
	Writer      ResourceWriter
	Permissions PermissionChecker
}

func (h *Handler) Register(g *gin.RouterGroup, applyGuards ...gin.HandlerFunc) {
	g.GET("", h.list)
	g.POST("", h.create)
	g.GET("/references", func(c *gin.Context) { c.JSON(200, References()) })
	g.GET("/:designID", h.get)
	g.PUT("/:designID", h.edit)
	g.POST("/:designID/documents", h.upload)
	g.DELETE("/:designID/documents/:documentID", h.removeDocument)
	g.POST("/:designID/approve", browserOnly, h.approve)
	g.POST("/:designID/runs", h.start)
	g.PATCH("/:designID/runs/:runID/tasks/:taskID", h.task)
	g.POST("/:designID/runs/:runID/complete", h.complete)
	g.POST("/:designID/runs/:runID/cancel", h.cancel)
	g.POST("/:designID/validate", h.validate)
	chain := []gin.HandlerFunc{browserOnly}
	chain = append(chain, applyGuards...)
	chain = append(chain, h.apply)
	g.POST("/:designID/apply", chain...)
}
func browserOnly(c *gin.Context) {
	if !sharedauth.IsVerifiedBrowserUser(c.Request.Context()) {
		c.AbortWithStatusJSON(403, gin.H{"message": "Confirm this action in the signed-in Threadify dashboard"})
		return
	}
	c.Next()
}
func identity(c *gin.Context) (string, string, bool) {
	company, user := c.GetString(sharedauth.CtxCompanyID), c.GetString(sharedauth.CtxUserID)
	if company == "" || user == "" {
		c.AbortWithStatusJSON(401, gin.H{"message": "Authentication required"})
		return "", "", false
	}
	return company, user, true
}
func (h *Handler) read(c *gin.Context) (*Process, error) {
	company, user, ok := identity(c)
	if !ok {
		return nil, &Error{401, "Authentication required"}
	}
	id := c.Param("designID")
	if _, err := uuid.Parse(id); err != nil {
		return nil, ErrNotFound
	}
	return h.Store.Get(c.Request.Context(), company, user, id)
}
func fail(c *gin.Context, err error) {
	var e *Error
	if errors.As(err, &e) {
		c.JSON(e.Code, gin.H{"message": e.Message})
		return
	}
	c.JSON(500, gin.H{"message": "Could not save or read the process design. Try again."})
}
func body(c *gin.Context, dst any) bool {
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, MaxRequestBytes))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		fail(c, invalid("Invalid or oversized request body"))
		return false
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		fail(c, invalid("Expected one JSON object"))
		return false
	}
	return true
}
func (h *Handler) mutate(c *gin.Context, fn func(*Process) error) {
	company, user, ok := identity(c)
	if !ok {
		return
	}
	id := c.Param("designID")
	if _, err := uuid.Parse(id); err != nil {
		fail(c, ErrNotFound)
		return
	}
	p, err := h.Store.Mutate(c.Request.Context(), company, user, id, fn)
	if err != nil {
		fail(c, err)
		return
	}
	if c.Query("progress") == "1" {
		c.JSON(200, ProgressOf(p))
		return
	}
	c.JSON(200, p)
}
func (h *Handler) list(c *gin.Context) {
	company, user, ok := identity(c)
	if !ok {
		return
	}
	items, err := h.Store.List(c.Request.Context(), company, user)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(200, gin.H{"items": items})
}
func (h *Handler) create(c *gin.Context) {
	var req struct {
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if !body(c, &req) {
		return
	}
	company, user, ok := identity(c)
	if !ok {
		return
	}
	p, err := New(req.Title, req.Description)
	if err == nil {
		err = h.Store.Create(c.Request.Context(), company, user, p)
	}
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(201, p)
}
func (h *Handler) get(c *gin.Context) {
	if c.Query("progress") == "1" {
		company, user, ok := identity(c)
		if !ok {
			return
		}
		id := c.Param("designID")
		if _, err := uuid.Parse(id); err != nil {
			fail(c, ErrNotFound)
			return
		}
		p, err := h.Store.Progress(c.Request.Context(), company, user, id)
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(200, p)
		return
	}
	p, err := h.read(c)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(200, p)
}
func (h *Handler) edit(c *gin.Context) {
	var req Edit
	if !body(c, &req) {
		return
	}
	h.mutate(c, func(p *Process) error { return p.Edit(req) })
}
func (h *Handler) upload(c *gin.Context) {
	// Check ownership before spending CPU on document extraction.
	p, err := h.read(c)
	if err != nil {
		fail(c, err)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, int64(processdocs.MaxUploadBytes)+(1<<20))
	if err = c.Request.ParseMultipartForm(1 << 20); err != nil {
		fail(c, invalid("Invalid or oversized document upload"))
		return
	}
	if c.Request.MultipartForm != nil {
		defer c.Request.MultipartForm.RemoveAll()
	}
	revision, err := strconv.Atoi(c.PostForm("revision"))
	if err != nil {
		fail(c, invalid("A draft revision is required"))
		return
	}
	if err = p.CheckRevision(revision); err != nil {
		fail(c, err)
		return
	}
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		fail(c, invalid("Choose a process document"))
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(processdocs.MaxUploadBytes)+1))
	if err != nil || len(data) > processdocs.MaxUploadBytes {
		fail(c, invalid("Document exceeds the upload size limit"))
		return
	}
	document, err := processdocs.Extract(header.Filename, data)
	if err != nil {
		fail(c, invalid(safeError(err)))
		return
	}
	h.mutate(c, func(p *Process) error { return p.AddDocument(revision, document) })
}
func (h *Handler) removeDocument(c *gin.Context) {
	var req struct {
		Revision int `json:"revision"`
	}
	if !body(c, &req) {
		return
	}
	h.mutate(c, func(p *Process) error { return p.RemoveDocument(req.Revision, c.Param("documentID")) })
}
func (h *Handler) approve(c *gin.Context) {
	var req struct {
		Revision int `json:"revision"`
	}
	if !body(c, &req) {
		return
	}
	h.mutate(c, func(p *Process) error { return p.Approve(req.Revision) })
}
func (h *Handler) start(c *gin.Context) {
	var req Start
	if !body(c, &req) {
		return
	}
	h.mutate(c, func(p *Process) error { return p.Start(req) })
}
func (h *Handler) task(c *gin.Context) {
	var req TaskUpdate
	if !body(c, &req) {
		return
	}
	h.mutate(c, func(p *Process) error { return p.UpdateTask(c.Param("runID"), c.Param("taskID"), req) })
}
func (h *Handler) complete(c *gin.Context) {
	var req Complete
	if !body(c, &req) {
		return
	}
	h.mutate(c, func(p *Process) error { return p.Complete(c.Param("runID"), req) })
}
func (h *Handler) cancel(c *gin.Context) {
	h.mutate(c, func(p *Process) error { return p.Cancel(c.Param("runID")) })
}
func (h *Handler) validate(c *gin.Context) {
	var req struct {
		Revision int       `json:"revision"`
		Artifact *Artifact `json:"artifact,omitempty"`
	}
	if !body(c, &req) {
		return
	}
	p, err := h.read(c)
	if err == nil {
		err = p.CheckRevision(req.Revision)
	}
	if err != nil {
		fail(c, err)
		return
	}
	if req.Artifact != nil {
		v, err := ValidateCandidate(p, *req.Artifact)
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(200, v)
		return
	}
	v, _ := Validate(p)
	c.JSON(200, v)
}
func (h *Handler) permitted(c *gin.Context, kind string) bool {
	roles, _ := c.Get(sharedauth.CtxRoles)
	names, _ := roles.([]string)
	if h.Permissions == nil {
		return false
	}
	switch kind {
	case "profile":
		return h.Permissions.HasPermission(names, "entity_profile_type.update")
	case "rulebook":
		return h.Permissions.HasPermission(names, "rulebook.create") || h.Permissions.HasPermission(names, "rulebook.update.*")
	case "job":
		return h.Permissions.HasPermission(names, "rulebook.update.*")
	case "webhook":
		return h.Permissions.HasPermission(names, "rulebook.update.*") || h.Permissions.HasPermission(names, "fused_connector.update") || h.Permissions.HasPermission(names, "nango_connector.update")
	}
	return false
}
func (h *Handler) apply(c *gin.Context) {
	var req struct {
		Revision int `json:"revision"`
	}
	if !body(c, &req) {
		return
	}
	p, compiled, ok := h.validateProcessForApply(c, req.Revision)
	if !ok {
		return
	}
	byID, ok := h.indexArtifactsForApply(c, p.ID, compiled)
	if !ok {
		return
	}
	company, user, _ := identity(c)
	ctx := sharedauth.ContextFromGin(c)
	// Check every target before the first save. The service's CreateOnly guard
	// also rejects races; it never updates an existing resource of the same name.
	p, err := h.preflightApplyTargets(c.Request.Context(), ctx, company, user, p.ID, req.Revision, byID)
	if err != nil {
		fail(c, err)
		return
	}
	order, _ := orderPlans(p.Understanding.Artifacts)
	for _, id := range order {
		p, err = h.applySingleArtifact(c.Request.Context(), ctx, company, user, p.ID, req.Revision, id, byID[id])
		if err != nil {
			fail(c, err)
			return
		}
	}
	c.JSON(200, p)
}

func (h *Handler) validateProcessForApply(c *gin.Context, revision int) (*Process, []CompiledArtifact, bool) {
	p, err := h.read(c)
	if err == nil {
		err = p.CheckRevision(revision)
	}
	if err != nil {
		fail(c, err)
		return nil, nil, false
	}
	if p.Run != nil && p.Run.Status == "running" {
		fail(c, conflict("Finish or cancel generation before creating resources"))
		return nil, nil, false
	}
	v, compiled := Validate(p)
	if !v.Valid {
		c.JSON(422, gin.H{"message": "Fix resource validation errors before creating drafts", "validation": v})
		return nil, nil, false
	}
	if h.Writer == nil {
		fail(c, &Error{503, "Resource creation is unavailable"})
		return nil, nil, false
	}
	return p, compiled, true
}

func (h *Handler) indexArtifactsForApply(c *gin.Context, processID string, compiled []CompiledArtifact) (map[string]CompiledArtifact, bool) {
	byID := map[string]CompiledArtifact{}
	processUUID := uuid.MustParse(processID)
	for _, a := range compiled {
		a.CreationID = uuid.NewSHA1(processUUID, []byte(a.Artifact.Kind+":"+a.Artifact.ID)).String()
		byID[a.Artifact.ID] = a
		if !h.permitted(c, a.Artifact.Kind) {
			fail(c, &Error{403, "You do not have permission to create all of these resource types"})
			return nil, false
		}
	}
	return byID, true
}

func (h *Handler) preflightApplyTargets(reqCtx, authCtx context.Context, company, user, processID string, revision int, byID map[string]CompiledArtifact) (*Process, error) {
	return h.Store.Mutate(reqCtx, company, user, processID, func(current *Process) error {
		if e := current.CheckRevision(revision); e != nil {
			return e
		}
		for _, a := range current.Artifacts {
			if err := h.checkOrRecoverTarget(authCtx, company, user, current, a, byID[a.ID]); err != nil {
				return err
			}
		}
		return nil
	})
}

func (h *Handler) checkOrRecoverTarget(authCtx context.Context, company, user string, current *Process, a Artifact, compiled CompiledArtifact) error {
	if receiptFor(current, a.ID) != nil {
		return nil
	}
	exists, err := h.Writer.Exists(authCtx, company, a)
	if err != nil || !exists {
		return err
	}
	if recoverer, ok := h.Writer.(ResourceRecoverer); ok {
		receipt, recoverErr := recoverer.Recover(authCtx, company, user, compiled)
		if recoverErr != nil {
			return recoverErr
		}
		if receipt != nil {
			recordReceipt(current, a, *receipt)
			return nil
		}
	}
	return conflict("A " + a.Kind + " named " + a.Name + " already exists. Choose a new name in the understanding.")
}

func (h *Handler) applySingleArtifact(reqCtx, authCtx context.Context, company, user, processID string, revision int, id string, a CompiledArtifact) (*Process, error) {
	return h.Store.Mutate(reqCtx, company, user, processID, func(current *Process) error {
		if err := validateCurrentApplyState(current, revision); err != nil {
			return err
		}
		if r := receiptFor(current, id); r != nil {
			if r.SourceHash != hash(a.Artifact.Source) {
				return conflict("A saved resource's source has changed")
			}
			return nil
		}
		if err := checkReceiptCapacity(current); err != nil {
			return err
		}
		r, err := h.Writer.Write(authCtx, company, user, a)
		if err != nil {
			return err
		}
		recordReceipt(current, a.Artifact, r)
		return nil
	})
}

func validateCurrentApplyState(current *Process, revision int) error {
	if err := current.CheckRevision(revision); err != nil {
		return err
	}
	if !current.approved() {
		return conflict("The approved understanding changed")
	}
	if current.Run != nil && current.Run.Status == "running" {
		return conflict("A generation run is active")
	}
	return nil
}

func checkReceiptCapacity(current *Process) error {
	b, err := encode(current)
	if err != nil {
		return err
	}
	if len(b) > MaxDesignBytes-65536 {
		return invalid("Process needs room to store creation receipts")
	}
	return nil
}
func recordReceipt(p *Process, a Artifact, r Receipt) {
	r.ArtifactID = a.ID
	r.Kind = a.Kind
	r.Name = a.Name
	r.SourceHash = hash(a.Source)
	p.Receipts = append(p.Receipts, r)
	p.UpdatedAt = now()
}
func receiptFor(p *Process, id string) *Receipt {
	for i := range p.Receipts {
		if p.Receipts[i].ArtifactID == id {
			return &p.Receipts[i]
		}
	}
	return nil
}
