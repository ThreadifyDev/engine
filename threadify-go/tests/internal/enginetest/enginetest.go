package enginetest

import (
	"fmt"
	"testing"
	"threadify-go/shared/slug"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/tests/internal/apihelper"
	"github.com/threadify/engine/tests/internal/dbhelpers"
	"github.com/threadify/engine/tests/internal/testenv"
)

type TestUser struct {
	ID               string
	Email            string
	Token            string
	ApiKey           string
	CompanyID        string
	ServiceAccountID string
}

func SetupTestUser(t *testing.T, env *testenv.Environment, supabase *apihelper.FakeSupabase) *TestUser {
	t.Helper()

	userID := uuid.NewString()
	// A clean Engine database has one company, provisioned by its registry license.
	var companyID string
	require.NoError(t, env.Postgres.Pool.QueryRow(t.Context(), "SELECT id FROM companies").Scan(&companyID))
	email := fmt.Sprintf("test-%s@example.com", userID[:8])

	db := dbhelpers.New(env.Postgres.Pool)

	setupTestCompany(t, db, companyID, userID)

	db.CreateTestUser(t, userID, email, companyID)

	serviceAccountID := uuid.NewString()
	db.CreateTestServiceAccount(t, serviceAccountID, "Test Service Account "+serviceAccountID[:8], companyID)

	apiKey := db.CreateTestAPIKey(t, serviceAccountID, companyID, "tf_")
	db.AssignRole(t, serviceAccountID, "service_account", "standard_service")

	token, err := supabase.MintToken(userID, companyID, email)
	require.NoError(t, err)

	return &TestUser{
		ID:               userID,
		Email:            email,
		Token:            token,
		ApiKey:           apiKey,
		CompanyID:        companyID,
		ServiceAccountID: serviceAccountID,
	}
}

func setupTestCompany(t *testing.T, db *dbhelpers.Helpers, companyID, ownerUserID string) {
	t.Helper()
	db.CreateTestCompany(t, companyID, "Integration Test Company")
	db.AssignRole(t, ownerUserID, "user", "admin")
}

func CreateThread(t *testing.T, pool *pgxpool.Pool, user *TestUser, rulebookName string, rulebookVersion int, opts ...dbhelpers.ThreadOption) string {
	t.Helper()
	threadID := uuid.NewString()
	dbhelpers.New(pool).CreateTestThread(t, threadID, user.CompanyID, user.ServiceAccountID, rulebookName, rulebookVersion, opts...)
	return threadID
}

func CreateEntityProfileType(t *testing.T, pool *pgxpool.Pool, companyID, name string, refKeys []string) string {
	t.Helper()
	id := uuid.NewString()
	s := slug.ToSlug(name)
	dbhelpers.New(pool).CreateEntityProfileType(t, id, companyID, name, refKeys, s)
	return id
}

func CreateEntityProfile(t *testing.T, pool *pgxpool.Pool, companyID, profileTypeID, name, refKey string) string {
	t.Helper()
	id := uuid.NewString()
	dbhelpers.New(pool).CreateEntityProfile(t, id, companyID, profileTypeID, name, refKey)
	return id
}

func CreateEntityProfileWithTimestamp(t *testing.T, pool *pgxpool.Pool, companyID, profileTypeID, name, refKey string, timestamp time.Time) string {
	t.Helper()
	id := uuid.NewString()
	dbhelpers.New(pool).CreateEntityProfileWithTimestamp(t, id, companyID, profileTypeID, name, refKey, timestamp)
	return id
}

func AddProfileMetric(t *testing.T, pool *pgxpool.Pool, profileTypeID, name, sqlContent string, params map[string]any) {
	t.Helper()
	dbhelpers.New(pool).AddProfileMetric(t, profileTypeID, name, sqlContent, params)
}
