package serror

import "errors"

// Shared sentinel errors accessible by the entire project (Engine, API, SDKs).
var (
	ErrThreadNotFound         = errors.New("thread not found")
	ErrAccessDenied           = errors.New("access denied")
	ErrThreadAlreadyComplete  = errors.New("thread already completed")
	ErrNoActiveThread         = errors.New("no active thread found")
	ErrNotAuthenticated       = errors.New("not authenticated")
	ErrInvalidRole            = errors.New("invalid role")
	ErrRulebookNotFound       = errors.New("rulebook not found")
	ErrActivityLogNotFound    = errors.New("activity log not found")
	ErrRulebookAlreadyExists  = errors.New("rulebook already exists")
	ErrDuplicateCreditAccount = errors.New("duplicate credit account")
)

type DomainError struct {
	Message string
	Code    int
}

func (e *DomainError) Error() string {
	return e.Message
}

func GetDomainError(err error) *DomainError {
	var de *DomainError
	if errors.As(err, &de) {
		return de
	}
	return nil
}

func NewDomainError(msg string, code int) error {
	return &DomainError{Message: msg, Code: code}
}
