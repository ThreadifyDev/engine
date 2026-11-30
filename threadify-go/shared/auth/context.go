package auth

const (
	CtxUserID = "userID" // Internal Threadify user ID

	CtxAuthUserID = "authUserID" // Supabase auth_user_id (for RBAC)

	CtxCompanyID = "companyID"

	CtxEmail = "email"

	CtxRoles = "roles"

	CtxAuthSub = "authSub"

	CtxClaims = "claims"

	// CtxOAuthAccess marks a caller using an OAuth access token, which may run
	// thread queries only.
	CtxOAuthAccess = "oauthAccess"

	// CtxSessionAuth marks a caller authenticated with a dashboard session or
	// bearer JWT, as opposed to an integration API key or OAuth token.
	CtxSessionAuth = "sessionAuth"

	CtxOwnerID = "ownerId"

	CtxCreditAccount = "creditAccount"
)
