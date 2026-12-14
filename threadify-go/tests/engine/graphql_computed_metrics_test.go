package engine

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/tests/internal/dbhelpers"
	"github.com/threadify/engine/tests/internal/enginetest"
)

func TestGraphQL_ComputedMetrics_FullFlow(t *testing.T) {
	user := setupTestUser(t)

	profileTypeName := "Test Computed Metrics Type"
	profileTypeID := enginetest.CreateEntityProfileType(t, env.Postgres.Pool, user.CompanyID, profileTypeName, []string{"cust_id"})

	sqlContent := `
		SELECT COUNT(*) as total_threads
		FROM thread_refs
		WHERE thread_id IN (SELECT thread_id FROM thread_teams WHERE team_id = ANY(@team_ids)) AND ref_key = 'cust_id' AND ref_value = @ref_value
	`
	enginetest.AddProfileMetric(t, env.Postgres.Pool, profileTypeID, "Thread Count", sqlContent, map[string]interface{}{})

	refValue := "cust_ABC"
	profileID := enginetest.CreateEntityProfile(t, env.Postgres.Pool, user.CompanyID, profileTypeID, "Customer ABC", refValue)

	enginetest.CreateThread(t, env.Postgres.Pool, user, "rulebook_1", 1, dbhelpers.ThreadOption{
		Refs: map[string]interface{}{"cust_id": refValue},
	})
	enginetest.CreateThread(t, env.Postgres.Pool, user, "rulebook_1", 1, dbhelpers.ThreadOption{
		Refs: map[string]interface{}{"cust_id": refValue},
	})

	_, gqlResp := doGraphQL(t, "", user.ApiKey, graphQLRequest{
		Query: `
			query($id: String!) {
				entityProfile(id: $id) {
					id
					profileType { metricsConfig { id key name unit groupBy } }
					computedMetrics(range: "30d")
				}
			}
		`,
		Variables: map[string]interface{}{
			"id": profileID,
		},
	})

	require.Empty(t, gqlResp.Errors, "computedMetrics query should not return errors")
	profile := gqlResp.Data["entityProfile"].(map[string]interface{})

	config := profile["profileType"].(map[string]interface{})["metricsConfig"].([]interface{})
	require.Len(t, config, 1)
	metric := config[0].(map[string]interface{})
	require.NotEmpty(t, metric["id"])
	require.Equal(t, "thread_count", metric["key"])
	require.Equal(t, "Thread Count", metric["name"])

	rawMetrics := profile["computedMetrics"]
	require.NotNil(t, rawMetrics, "computedMetrics should not be nil when queries are configured")

	metricsJSON, _ := json.MarshalIndent(rawMetrics, "", "  ")
	t.Logf("computedMetrics response: %s", string(metricsJSON))

	computedMetrics, ok := rawMetrics.(map[string]interface{})
	require.True(t, ok, "computedMetrics should be a JSON object (map), got %T", rawMetrics)
	require.NotEmpty(t, computedMetrics, "computedMetrics should not be empty")

	val, exists := computedMetrics["thread_count:total_threads"]
	require.True(t, exists, "expected key 'thread_count:total_threads' in computedMetrics, got keys: %v", keysOf(computedMetrics))

	totalThreads, ok := val.(float64)
	require.True(t, ok, "expected float64 for total_threads, got %T", val)
	require.Equal(t, 2, int(totalThreads))

	_, gqlResp2 := doGraphQL(t, "", user.ApiKey, graphQLRequest{
		Query: `
			query($id: String!) {
				entityProfile(id: $id) {
					computedMetrics(range: "30d")
				}
			}
		`,
		Variables: map[string]interface{}{
			"id": profileID,
		},
	})
	require.Empty(t, gqlResp2.Errors)
	profile2 := gqlResp2.Data["entityProfile"].(map[string]interface{})
	require.NotNil(t, profile2["computedMetrics"])

	computedMetrics2, ok := profile2["computedMetrics"].(map[string]interface{})
	require.True(t, ok, "cached computedMetrics should also be a map")

	val2, exists2 := computedMetrics2["thread_count:total_threads"]
	require.True(t, exists2, "cached result should have same key")
	require.Equal(t, totalThreads, val2.(float64))
}

func TestGraphQL_ComputedMetrics_NoMetricsConfigured(t *testing.T) {
	user := setupTestUser(t)
	profileTypeID := enginetest.CreateEntityProfileType(t, env.Postgres.Pool, user.CompanyID, "No Metrics Type", []string{"nid"})
	profileID := enginetest.CreateEntityProfile(t, env.Postgres.Pool, user.CompanyID, profileTypeID, "No Metrics User", "nid_123")

	_, gqlResp := doGraphQL(t, "", user.ApiKey, graphQLRequest{
		Query: `
			query($id: String!) {
				entityProfile(id: $id) {
					computedMetrics(range: "30d")
				}
			}
		`,
		Variables: map[string]interface{}{
			"id": profileID,
		},
	})

	require.Empty(t, gqlResp.Errors)
	profile := gqlResp.Data["entityProfile"].(map[string]interface{})
	require.Nil(t, profile["computedMetrics"])
}

func TestGraphQL_ComputedMetrics_InvalidRange(t *testing.T) {
	user := setupTestUser(t)
	profileTypeID := enginetest.CreateEntityProfileType(t, env.Postgres.Pool, user.CompanyID, "Range Test", []string{"rid"})

	enginetest.AddProfileMetric(t, env.Postgres.Pool, profileTypeID, "Dummy", "SELECT 1 as val", map[string]interface{}{})

	profileID := enginetest.CreateEntityProfile(t, env.Postgres.Pool, user.CompanyID, profileTypeID, "Range User", "rid_123")

	// Invalid range should produce an error
	_, gqlResp := doGraphQL(t, "", user.ApiKey, graphQLRequest{
		Query: `
			query($id: String!) {
				entityProfile(id: $id) {
					computedMetrics(range: "invalid")
				}
			}
		`,
		Variables: map[string]interface{}{
			"id": profileID,
		},
	})

	require.NotEmpty(t, gqlResp.Errors)
	require.Contains(t, gqlResp.Errors[0]["message"], "unsupported range format")
}

func TestGraphQL_ComputedMetrics_MultipleQueries(t *testing.T) {
	user := setupTestUser(t)
	profileTypeID := enginetest.CreateEntityProfileType(t, env.Postgres.Pool, user.CompanyID, "Multi Metrics Type", []string{"multi_id"})

	sqlContent1 := `SELECT COUNT(*) as count_one FROM thread_refs WHERE thread_id IN (SELECT thread_id FROM thread_teams WHERE team_id = ANY(@team_ids)) AND ref_key = 'multi_id' AND ref_value = @ref_value`
	enginetest.AddProfileMetric(t, env.Postgres.Pool, profileTypeID, "Metric One", sqlContent1, map[string]interface{}{"p1": "v1"})

	sqlContent2 := `SELECT COUNT(*) as count_two FROM thread_refs WHERE thread_id IN (SELECT thread_id FROM thread_teams WHERE team_id = ANY(@team_ids)) AND ref_key = 'multi_id' AND ref_value = @ref_value`
	enginetest.AddProfileMetric(t, env.Postgres.Pool, profileTypeID, "Metric Two", sqlContent2, map[string]interface{}{})

	refValue := "multi_123"
	profileID := enginetest.CreateEntityProfile(t, env.Postgres.Pool, user.CompanyID, profileTypeID, "Multi User", refValue)

	// Create 1 thread to give count 1
	enginetest.CreateThread(t, env.Postgres.Pool, user, "rulebook_1", 1, dbhelpers.ThreadOption{
		Refs: map[string]interface{}{"multi_id": refValue},
	})

	_, gqlResp := doGraphQL(t, "", user.ApiKey, graphQLRequest{
		Query: `
			query($id: String!) {
				entityProfile(id: $id) {
					computedMetrics(range: "30d")
				}
			}
		`,
		Variables: map[string]interface{}{"id": profileID},
	})

	require.Empty(t, gqlResp.Errors)
	computedMetrics, ok := gqlResp.Data["entityProfile"].(map[string]interface{})["computedMetrics"].(map[string]interface{})
	require.True(t, ok)

	// Compiler parameters are not part of the display name.
	require.Contains(t, computedMetrics, "metric_one:count_one")
	require.Contains(t, computedMetrics, "metric_two:count_two")
	require.Equal(t, float64(1), computedMetrics["metric_one:count_one"])
	require.Equal(t, float64(1), computedMetrics["metric_two:count_two"])
}

func TestGraphQL_ComputedMetrics_TeamIsolation(t *testing.T) {
	user := setupTestUser(t)
	pool := env.Postgres.Pool
	typeID := enginetest.CreateEntityProfileType(t, pool, user.CompanyID, "Other team", []string{"iso_id"})
	enginetest.AddProfileMetric(t, pool, typeID, "Protected", "SELECT 1 as val", map[string]any{})
	profileID := enginetest.CreateEntityProfile(t, pool, user.CompanyID, typeID, "Private", "iso_B")
	_, err := pool.Exec(t.Context(), `WITH other AS (
		INSERT INTO teams(id, company_id, name, slug) VALUES ('other-team',$1,'Other team','other-team') RETURNING id
	) UPDATE entity_profile_type SET team_id=other.id FROM other WHERE entity_profile_type.id=$2`, user.CompanyID, typeID)
	require.NoError(t, err)
	_, response := doGraphQL(t, "", user.ApiKey, graphQLRequest{
		Query:     `query($id:String!) { entityProfile(id:$id) { computedMetrics(range:"30d") } }`,
		Variables: map[string]any{"id": profileID},
	})
	require.Empty(t, response.Errors)
	require.Nil(t, response.Data["entityProfile"])
}

func TestGraphQL_ComputedMetrics_ZeroActivity(t *testing.T) {
	user := setupTestUser(t)
	profileTypeID := enginetest.CreateEntityProfileType(t, env.Postgres.Pool, user.CompanyID, "Zero Type", []string{"zid"})

	// A query that returns zero rows if there are no threads
	sqlContent := `
		SELECT COUNT(*) as activity_count
		FROM thread_refs
		WHERE thread_id IN (SELECT thread_id FROM thread_teams WHERE team_id = ANY(@team_ids)) AND ref_key = 'zid' AND ref_value = @ref_value
		HAVING COUNT(*) > 0
	`
	enginetest.AddProfileMetric(t, env.Postgres.Pool, profileTypeID, "Activity", sqlContent, map[string]interface{}{})

	profileID := enginetest.CreateEntityProfile(t, env.Postgres.Pool, user.CompanyID, profileTypeID, "Zero User", "zid_000")

	_, gqlResp := doGraphQL(t, "", user.ApiKey, graphQLRequest{
		Query: `
			query($id: String!) {
				entityProfile(id: $id) {
					computedMetrics(range: "30d")
				}
			}
		`,
		Variables: map[string]interface{}{"id": profileID},
	})

	require.Empty(t, gqlResp.Errors)

	// Expect computedMetrics to be 0 for 'Activity' when NO queries returned results
	computedMetrics := gqlResp.Data["entityProfile"].(map[string]interface{})["computedMetrics"]
	require.NotNil(t, computedMetrics)
	metricsMap := computedMetrics.(map[string]interface{})
	require.Equal(t, float64(0), metricsMap["activity"])
}

func TestGraphQL_ComputedMetrics_MultiRowResults(t *testing.T) {
	user := setupTestUser(t)
	profileTypeID := enginetest.CreateEntityProfileType(t, env.Postgres.Pool, user.CompanyID, "MultiRow Type", []string{"mrid"})

	// A dummy query that returns 2 rows
	sqlContent := `
		SELECT 'foo' as type, 1 as val
		UNION ALL
		SELECT 'bar' as type, 2 as val
	`
	enginetest.AddProfileMetric(t, env.Postgres.Pool, profileTypeID, "MultiRow Metric", sqlContent, map[string]interface{}{})

	profileID := enginetest.CreateEntityProfile(t, env.Postgres.Pool, user.CompanyID, profileTypeID, "MultiRow User", "mrid_123")

	_, gqlResp := doGraphQL(t, "", user.ApiKey, graphQLRequest{
		Query: `
			query($id: String!) {
				entityProfile(id: $id) {
					computedMetrics(range: "30d")
				}
			}
		`,
		Variables: map[string]interface{}{"id": profileID},
	})

	require.Empty(t, gqlResp.Errors)

	computedMetrics, ok := gqlResp.Data["entityProfile"].(map[string]interface{})["computedMetrics"].(map[string]interface{})
	require.True(t, ok)

	// We expect the result to be under the metric name directly as a JSON array
	val, exists := computedMetrics["multirow_metric"]
	require.True(t, exists, "Expected 'multirow_metric' key in response")

	list, ok := val.([]interface{})
	require.True(t, ok, "Expected value to be an array")
	require.Equal(t, 2, len(list))

	firstRow := list[0].(map[string]interface{})
	require.Equal(t, "foo", firstRow["type"])
	require.Equal(t, float64(1), firstRow["val"])
}

func keysOf(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
