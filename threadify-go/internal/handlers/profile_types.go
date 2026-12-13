package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	sharedauth "threadify-go/shared/auth"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/registry"
	"threadify-go/shared/repository"
)

type putProfileInput struct {
	TypeID string `json:"type_id"`
	Ref    string `json:"ref_value"`
	Name   string `json:"name"`
}

func decodePutProfileInput(c *gin.Context) (*putProfileInput, string) {
	var input putProfileInput
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&input); err != nil {
		return nil, "expected type_id, ref_value and name"
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, "expected one JSON object"
	}
	if !isValidPutProfileInput(&input) {
		return nil, "valid type_id, ref_value and name (at most 255 bytes) required"
	}
	return &input, ""
}

func isValidPutProfileInput(input *putProfileInput) bool {
	if _, err := uuid.Parse(input.TypeID); err != nil {
		return false
	}
	if strings.TrimSpace(input.Ref) == "" || len(input.Ref) > 255 {
		return false
	}
	return strings.TrimSpace(input.Name) != "" && len(input.Name) <= 255
}

func writeUpsertProfileError(c *gin.Context, err error) {
	if errors.Is(err, serror.ErrEntityProfileTypeNotFound) || errors.Is(err, pgx.ErrNoRows) {
		c.JSON(404, gin.H{"error": "profile type not found"})
		return
	}
	status := 500
	message := "could not save profile"
	if errors.Is(err, registry.ErrLimit) {
		status = 429
		message = "entity profile license limit reached"
	}
	if errors.Is(err, registry.ErrUnverified) {
		status = 503
		message = "license verification unavailable"
	}
	c.JSON(status, gin.H{"error": message})
}

// PutProfile creates or updates a named entity using the same quota-aware
// repository as other ingestion paths. A repeated type/ref pair retains its ID.
func PutProfile(types repository.EntityProfileTypeRepository, profiles repository.EntityProfileRepository) gin.HandlerFunc {
	return func(c *gin.Context) {
		company := c.GetString(sharedauth.CtxCompanyID)
		if company == "" {
			c.JSON(401, gin.H{"error": "company required"})
			return
		}
		input, errMsg := decodePutProfileInput(c)
		if errMsg != "" {
			c.JSON(400, gin.H{"error": errMsg})
			return
		}
		profile, err := profiles.UpsertNamedProfile(c.Request.Context(), uuid.NewString(), company, input.TypeID, input.Ref, input.Name)
		if err != nil {
			writeUpsertProfileError(c, err)
			return
		}
		c.JSON(200, gin.H{"data": gin.H{
			"id":              profile.ID,
			"company_id":      company,
			"profile_type_id": profile.ProfileTypeID,
			"ref_key":         profile.RefKey,
			"name":            profile.Name,
			"created_at":      profile.CreatedAt,
			"last_active_at":  profile.LastActiveAt,
		}})
	}
}
