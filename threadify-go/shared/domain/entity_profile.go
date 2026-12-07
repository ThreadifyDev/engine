package domain

import (
	"encoding/json"
	"time"
)

type MetricFilter struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type MetricDefinition struct {
	Name          string
	Target        string
	StepName      string
	Operation     string
	Field         string
	Filters       []MetricFilter
	GroupBy       string
	Granularity   string
	Visualisation string
}

type EntityTypeMetric struct {
	ID               string
	TemplateID       string
	Key              string
	Name             string
	Unit             string
	Parameters       map[string]any
	CustomDefinition *MetricDefinition
	QueryAST         json.RawMessage
}

type ParameterDef struct {
	Name        string
	Type        string
	Values      []string
	Description string
}

type MetricsTemplate struct {
	ID                   string
	MetricsName          string
	ParameterDefinitions []ParameterDef
	SQLContent           string
}

type EntityProfileType struct {
	ID          string
	CompanyID   string
	TeamID      string
	Name        string
	Slug        string
	Type        []string
	Description string
	ArchivedAt  *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time

	TeamName      string
	TeamSlug      string
	TeamIsDefault bool
	TeamDeleted   bool

	Metrics []EntityTypeMetric
}

type EntityProfile struct {
	ID            string
	RefKey        string
	CompanyID     string
	ProfileTypeID string
	Name          string
	CreatedAt     time.Time
	LastActiveAt  time.Time
}
