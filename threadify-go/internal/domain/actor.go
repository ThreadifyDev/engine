package domain

import "strings"

// ActorInfo represents a user, service account, or connector actor.
type ActorInfo struct {
	ID          string
	Name        string
	Type        string // "user", "service_account", or "connector"
	CompanyName *string
}

// ResolveConnectorActor describes the synthetic identities used by webhook ingestion.
// These are attribution labels, not accounts or authorization principals.
func ResolveConnectorActor(id string) *ActorInfo {
	provider, service, ok := strings.Cut(id, ":")
	if !ok || strings.TrimSpace(service) == "" {
		return nil
	}
	var name string
	switch provider {
	case "nango":
		name = "Nango webhook"
	case "fused":
		name = "Fused webhook"
	default:
		return nil
	}
	if service != provider && service != "webhook" {
		name += " (" + service + ")"
	}
	return &ActorInfo{ID: id, Name: name, Type: "connector"}
}
