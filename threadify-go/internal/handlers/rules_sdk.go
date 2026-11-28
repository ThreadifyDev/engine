package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/threadify/engine/pkg/rulebook"
)

// RulesSDKTypes serves the TypeScript types for "@threadify/rules". The SDK
// ships inside the Engine rather than on npm; the CLI saves these types into a
// project so editors can autocomplete rulebooks. The ETag changes whenever the
// Engine's rules SDK does.
func RulesSDKTypes(c *gin.Context) {
	types := rulebook.TypeDefinitions()
	sum := sha256.Sum256([]byte(types))
	c.Header("ETag", `"`+hex.EncodeToString(sum[:8])+`"`)
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(types))
}

// RulesEngine reports the active rule engine ("code").
func RulesEngine() gin.HandlerFunc {
	return func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"engine": "code"}) }
}
