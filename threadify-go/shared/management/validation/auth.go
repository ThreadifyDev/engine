package validation

import (
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"threadify-go/shared/management/dto"
)

const (
	maxFullNameLen    = 120
	maxJobRoleLen     = 120
	maxIndustryLen    = 120
	maxCompanyNameLen = 100
	maxUseCaseLen     = 500
)

var (
	namePattern  = regexp.MustCompile(`^[\p{L}][\p{L} .'-]*$`)
	labelPattern = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} .,&'()\-+/]*$`)
)

var allowedCompanySizes = map[string]struct{}{
	"small":      {},
	"medium":     {},
	"large":      {},
	"enterprise": {},
}

var fieldLabels = map[string]string{
	"full_name": "Full name",
	"job_role":  "Job role",
	"industry":  "Industry",
	"use_case":  "Use case",
}

type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type RequestValidationError struct {
	problems []FieldError
}

func (e *RequestValidationError) Error() string {
	if len(e.problems) == 0 {
		return "validation failed"
	}
	return "validation failed: " + e.problems[0].Message
}

func (e *RequestValidationError) Problems() []FieldError {
	if len(e.problems) == 0 {
		return nil
	}
	out := make([]FieldError, len(e.problems))
	copy(out, e.problems)
	return out
}

func (e *RequestValidationError) FirstMessage() string {
	if len(e.problems) == 0 {
		return "Invalid request"
	}
	return e.problems[0].Message
}

type validationBuilder struct {
	problems []FieldError
}

func (b *validationBuilder) add(field, message string) {
	b.problems = append(b.problems, FieldError{Field: field, Message: message})
}

func (b *validationBuilder) err() error {
	if len(b.problems) == 0 {
		return nil
	}
	return &RequestValidationError{problems: b.problems}
}

func ValidateCreateAPIKeyRequest(req *dto.CreateAPIKeyRequest) error {
	b := &validationBuilder{}
	if req == nil {
		b.add("request", "Request body is required")
		return b.err()
	}

	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		b.add("name", "Name is required")
	} else if utf8.RuneCountInString(req.Name) > 100 {
		b.add("name", "Name exceeds maximum length")
	}
	if req.ExpiresAt != nil {
		if req.ExpiresIn != nil {
			b.add("expires_at", "Choose either an expiry date or a duration")
		} else if !req.ExpiresAt.After(time.Now()) {
			b.add("expires_at", "Expiry date must be in the future")
		}
	}

	return b.err()
}

// -- normalizers (unchanged) --

func validateOptional(field, value string, maxLen int, pattern *regexp.Regexp, b *validationBuilder) bool {
	label := displayField(field)
	switch {
	case utf8.RuneCountInString(value) > maxLen:
		b.add(field, label+" exceeds maximum length")
		return false
	case hasControlChars(value):
		b.add(field, label+" contains invalid characters")
		return false
	case pattern != nil && !pattern.MatchString(value):
		b.add(field, label+" contains invalid characters")
		return false
	}
	return true
}

func hasControlChars(v string) bool {
	for _, r := range v {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func displayField(field string) string {
	if label, ok := fieldLabels[field]; ok {
		return label
	}
	return field
}
