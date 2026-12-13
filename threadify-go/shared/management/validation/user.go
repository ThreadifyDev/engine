package validation

import (
	"regexp"
	"strings"
	"threadify-go/shared/management/dto"
)

func ValidateUpdateProfileRequest(req *dto.UpdateProfileRequest) error {
	b := &validationBuilder{}
	if req == nil {
		b.add("request", "Request body is required")
		return b.err()
	}

	req.FullName = validateRequiredProfileField("full_name", "Full name is required", req.FullName, maxFullNameLen, namePattern, b)
	req.JobRole = validateRequiredProfileField("job_role", "Job role is required", req.JobRole, maxJobRoleLen, labelPattern, b)
	validateOptionalCompanyFields(req, b)

	return b.err()
}

func validateRequiredProfileField(field, requiredMsg, val string, maxLen int, pattern *regexp.Regexp, b *validationBuilder) string {
	val = strings.TrimSpace(val)
	if val == "" {
		b.add(field, requiredMsg)
		return val
	}
	validateOptional(field, val, maxLen, pattern, b)
	return val
}

func validateOptionalCompanyFields(req *dto.UpdateProfileRequest, b *validationBuilder) {
	// Company fields are optional (invited users don't need to provide them)
	req.Industry = strings.TrimSpace(req.Industry)
	if req.Industry != "" {
		validateOptional("industry", req.Industry, maxIndustryLen, labelPattern, b)
	}

	req.CompanySize = strings.ToLower(strings.TrimSpace(req.CompanySize))
	if req.CompanySize != "" {
		if _, ok := allowedCompanySizes[req.CompanySize]; !ok {
			b.add("company_size", "Company size must be one of: small, medium, large, enterprise")
		}
	}

	req.UseCase = strings.TrimSpace(req.UseCase)
	if req.UseCase != "" {
		validateOptional("use_case", req.UseCase, maxUseCaseLen, nil, b)
	}
	// Same limit as the account or team name given at signup.
	req.CompanyName = strings.TrimSpace(req.CompanyName)
	if req.CompanyName != "" {
		validateOptional("company_name", req.CompanyName, maxCompanyNameLen, labelPattern, b)
	}
	if req.ThreadRetentionDays != nil && (*req.ThreadRetentionDays < 0 || *req.ThreadRetentionDays > 36500) {
		b.add("thread_retention_days", "Retention days must be between 0 and 36500")
	}
}
