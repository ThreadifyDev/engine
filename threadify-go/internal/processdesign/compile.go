package processdesign

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/threadify/engine/pkg/job"
	"github.com/threadify/engine/pkg/profiledef"
	"github.com/threadify/engine/pkg/rulebook"
	"github.com/threadify/engine/pkg/webhook"
)

type ArtifactValidation struct {
	ID     string   `json:"id"`
	Valid  bool     `json:"valid"`
	Errors []string `json:"errors"`
}
type Validation struct {
	Valid     bool                 `json:"valid"`
	Artifacts []ArtifactValidation `json:"artifacts"`
}
type CompiledArtifact struct {
	Artifact   Artifact
	JavaScript string
	Imports    []string
	CreationID string
}

func References() map[string]string {
	return map[string]string{"rulebook": rulebook.TypeDefinitions(), "job": job.TypeDefinitions(), "profile": profiledef.TypeDefinitions(), "webhook": webhook.TypeDefinitions()}
}
func compile(a Artifact) (CompiledArtifact, error) {
	r := api.Transform(a.Source, api.TransformOptions{Loader: api.LoaderTS, Format: api.FormatCommonJS, Target: api.ES2020, Sourcefile: a.Name + "." + a.Kind + ".ts", LogLevel: api.LogLevelSilent})
	if len(r.Errors) > 0 {
		return CompiledArtifact{}, fmt.Errorf("TypeScript: %s", r.Errors[0].Text)
	}
	c := CompiledArtifact{Artifact: a, JavaScript: string(r.Code)}
	name, imports, err := compileKindDefinition(a.Kind, c.JavaScript)
	c.Imports = imports
	if err != nil {
		return c, err
	}
	if name != a.Name {
		return c, fmt.Errorf("Source declares %q but the reviewed resource is named %q", name, a.Name)
	}
	return c, nil
}

func compileKindDefinition(kind, js string) (string, []string, error) {
	switch kind {
	case "rulebook":
		return compileRulebookDefinition(js)
	case "job":
		def, err := job.Compile(js, job.DefaultLimits)
		if err != nil {
			return "", nil, err
		}
		return def.Name, nil, nil
	case "profile":
		def, err := profiledef.Compile(js, profiledef.DefaultLimits)
		if err != nil {
			return "", nil, err
		}
		return def.Slug, nil, nil
	case "webhook":
		def, err := webhook.Compile(js, webhook.DefaultLimits)
		if err != nil {
			return "", nil, err
		}
		return def.Name, nil, nil
	default:
		return "", nil, invalid("Unsupported resource type")
	}
}

func compileRulebookDefinition(js string) (string, []string, error) {
	def, err := rulebook.Compile(js, rulebook.DefaultLimits)
	if def == nil {
		return "", nil, err
	}
	var imports []string
	for _, imp := range def.Imports {
		if imp.Version != nil && *imp.Version != 1 {
			return def.Name, imports, fmt.Errorf("New process rulebooks can only pin imported draft version 1")
		}
		imports = append(imports, imp.Name)
	}
	return def.Name, imports, err
}

// Cover both documented SDK forms (ctx.triggerStep and destructured triggerStep),
// and quoted property access. Require a complete literal first argument rather
// than accepting the prefix of an expression such as "job_" + suffix. This is
// a definition check, not a general JavaScript alias/dataflow analysis.
const triggerStepCallee = `(?:\btriggerStep|\[\s*["']triggerStep["']\s*\])\s*\(`

var triggerStepLiteral = regexp.MustCompile(triggerStepCallee + `\s*["']([^"']+)["']\s*[,)]`)
var triggerStepCall = regexp.MustCompile(triggerStepCallee)

// Validate compiles definitions only. Job functions and webhook handlers are
// never invoked, so validation cannot make external requests or create threads.
func Validate(p *Process) (Validation, []CompiledArtifact) {
	v := Validation{Valid: true, Artifacts: []ArtifactValidation{}}
	compiled := []CompiledArtifact{}
	if err := p.validateArtifacts(p.Artifacts); err != nil {
		return Validation{Valid: false, Artifacts: []ArtifactValidation{{ID: "process", Errors: []string{err.Error()}}}}, compiled
	}
	byName := map[string]Artifact{}
	for _, a := range p.Artifacts {
		byName[a.Kind+":"+a.Name] = a
	}
	for _, a := range p.Artifacts {
		result, c := validateArtifact(a, byName)
		if c != nil {
			compiled = append(compiled, *c)
		}
		v.Valid = v.Valid && result.Valid
		v.Artifacts = append(v.Artifacts, result)
	}
	return v, compiled
}

// ValidateCandidate checks one author's proposal against the approved catalog
// without saving it or requiring parallel authors to finish first.
func ValidateCandidate(p *Process, a Artifact) (Validation, error) {
	if !p.approved() {
		return Validation{}, conflict("Confirm understanding before validating resource files")
	}
	byName := map[string]Artifact{}
	matched := false
	for _, plan := range p.Understanding.Artifacts {
		byName[plan.Kind+":"+plan.Name] = Artifact{ArtifactPlan: plan}
		if plan.ID == a.ID && hash(plan) == hash(a.ArtifactPlan) {
			matched = true
		}
	}
	if !matched {
		return Validation{}, invalid("Resource identity or dependencies differ from the approved understanding")
	}
	if utf8.RuneCountInString(a.Summary) > 600 {
		return Validation{}, invalid("Implementation summaries must be at most 600 characters")
	}
	if strings.TrimSpace(a.Source) == "" || len(a.Source) > 200000 {
		return Validation{}, invalid("Each resource needs source code up to 200 KB")
	}
	result, _ := validateArtifact(a, byName)
	return Validation{Valid: result.Valid, Artifacts: []ArtifactValidation{result}}, nil
}

func validateArtifact(a Artifact, byName map[string]Artifact) (ArtifactValidation, *CompiledArtifact) {
	result := ArtifactValidation{ID: a.ID, Valid: true, Errors: []string{}}
	c, err := compile(a)
	if err != nil {
		result.Errors = append(result.Errors, err.Error())
		result.Valid = false
		return result, nil
	}
	for _, imp := range c.Imports {
		if dep, ok := byName["rulebook:"+imp]; !ok {
			result.Errors = append(result.Errors, "Imported rulebook "+imp+" is not in the reviewed resource plan")
		} else if !contains(a.DependsOn, dep.ID) {
			result.Errors = append(result.Errors, "Declare imported rulebook "+imp+" as a dependency")
		}
	}
	if a.Kind == "rulebook" {
		if len(triggerStepCall.FindAllString(c.JavaScript, -1)) != len(triggerStepLiteral.FindAllString(c.JavaScript, -1)) {
			result.Errors = append(result.Errors, "Use literal job names so all job dependencies can be validated")
		}
		for _, match := range triggerStepLiteral.FindAllStringSubmatch(c.JavaScript, -1) {
			if dep, ok := byName["job:"+match[1]]; !ok {
				result.Errors = append(result.Errors, "Triggered job "+match[1]+" is not in the reviewed resource plan")
			} else if !contains(a.DependsOn, dep.ID) {
				result.Errors = append(result.Errors, "Declare triggered job "+match[1]+" as a dependency")
			}
		}
	}
	result.Valid = len(result.Errors) == 0
	return result, &c
}
func contains(values []string, needle string) bool {
	for _, v := range values {
		if v == needle {
			return true
		}
	}
	return false
}
func safeError(err error) string {
	s := strings.TrimSpace(err.Error())
	if len(s) > 2000 {
		s = s[:2000]
	}
	return s
}
