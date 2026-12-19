package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAgentDraftPreview(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/preview", agentDraftPreview())
	preview := func(kind, source string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]string{"kind": kind, "source": source})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/preview", bytes.NewReader(body)))
		return w
	}
	t.Run("rules extracted without executing checks", func(t *testing.T) {
		w := preview("rulebook", `import {rulebook, buildRule} from "@threadify/rules";
export default rulebook("refunds", [buildRule("Approval first", {before: "refund", severity: "critical", check() { throw new Error("must not execute"); }})], {maxDuration: "24h"});`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		var result map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		require.Equal(t, "refunds", result["name"])
		rule := result["rules"].([]any)[0].(map[string]any)
		require.Equal(t, "critical", rule["severity"])
		require.Equal(t, []any{"refund"}, rule["before"])
	})
	t.Run("profile carries actual layout and metric keys", func(t *testing.T) {
		w := preview("profile", `import {profile, section, query, agg, view} from "@threadify/profiles";
export default profile("customers", {name:"Customers", refs:["customer_id"], sections:{activity:section({label:"Activity",fields:{volume:{label:"Volume",query:query.threads().select({value:agg.count()})}}})}, overview:view({title:"Customer summary",range:"30d",blocks:[{field:"volume",display:"stat"},{source:"details",title:"Entity details"}]})});`)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"metricKey":"volume"`)
		require.Contains(t, w.Body.String(), `"source":"details"`)
		require.NotContains(t, w.Body.String(), "companyId")
	})
	t.Run("invalid and unsafe definitions fail", func(t *testing.T) {
		for _, source := range []string{
			`import fs from "node:fs"; export default fs.readFileSync("/etc/passwd");`,
			`while(true) {}`,
			`export default <div>arbitrary JSX</div>;`,
			`export default {};`,
		} {
			w := preview("rulebook", source)
			require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		}
		require.Equal(t, http.StatusBadRequest, preview("jsx", "anything").Code)
		require.Equal(t, http.StatusBadRequest, preview("rulebook", strings.Repeat("x", 100001)).Code)
	})
}
