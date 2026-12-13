package app

import (
	"net/http"
	"strings"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/gin-gonic/gin"
	"github.com/threadify/engine/pkg/profiledef"
	"github.com/threadify/engine/pkg/rulebook"
)

type draftPreviewInput struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
}

func bindDraftPreviewInput(c *gin.Context) (*draftPreviewInput, bool) {
	var input draftPreviewInput
	if c.ShouldBindJSON(&input) != nil {
		return nil, false
	}
	if len(input.Source) > 100_000 || strings.TrimSpace(input.Source) == "" {
		return nil, false
	}
	if input.Kind != "rulebook" && input.Kind != "profile" {
		return nil, false
	}
	return &input, true
}

func writeCompiledDraftPreview(c *gin.Context, kind, code string) {
	if kind == "rulebook" {
		definition, err := rulebook.Compile(code, rulebook.DefaultLimits)
		if err != nil {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"kind": "rulebook", "name": definition.Name, "rules": definition.Rules, "imports": definition.Imports, "maxDuration": definition.MaxDuration})
		return
	}
	definition, err := profiledef.Compile(code, profiledef.DefaultLimits)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"kind": "profile", "definition": definition})
}

// Draft previews use the same bounded compilers as uploaded definitions. They
// never run checks, resolve imports, query entity data, or persist resources.
func agentDraftPreview() gin.HandlerFunc {
	slots := make(chan struct{}, 2)
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
		input, ok := bindDraftPreviewInput(c)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Provide a rulebook or profile TypeScript draft of up to 100000 bytes."})
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "Draft preview is busy. Try again shortly."})
			return
		}
		result := api.Transform(input.Source, api.TransformOptions{Loader: api.LoaderTS, Format: api.FormatCommonJS, Target: api.ES2020, LogLevel: api.LogLevelSilent})
		if len(result.Errors) > 0 {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "TypeScript: " + result.Errors[0].Text})
			return
		}
		writeCompiledDraftPreview(c, input.Kind, string(result.Code))
	}
}
