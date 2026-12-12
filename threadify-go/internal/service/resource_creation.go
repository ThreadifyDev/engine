package service

import "github.com/google/uuid"

// createResourceID permits internal coordinators to recover an interrupted
// create operation by its deterministic ID. These inputs are never decoded
// from ordinary sync API requests.
func createResourceID(proposed string) string {
	if id, err := uuid.Parse(proposed); err == nil {
		return id.String()
	}
	return uuid.NewString()
}
