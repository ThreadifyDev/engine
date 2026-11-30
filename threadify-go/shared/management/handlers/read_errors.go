package handlers

import sharedauth "threadify-go/shared/auth"

// readError reports a refused or failed GraphQL read with the same error
// fields the REST handlers send.
func readError(status int, message string) error {
	return &sharedauth.ReadError{Status: status, Fields: map[string]any{"error": message}}
}
