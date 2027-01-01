package plugins

import "encoding/json"

type InspectionIssue struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

type Inspection struct {
	Issues            []InspectionIssue `json:"issues"`
	Manifest          json.RawMessage   `json:"manifest"`
	Config            json.RawMessage   `json:"config"`
	Redacted          json.RawMessage   `json:"redacted"`
	ConfiguredSecrets json.RawMessage   `json:"configuredSecrets"`
	Failed            bool              `json:"failed"`
	Configuration     bool              `json:"configuration"`
	Code              string            `json:"code"`
	SystemCode        string            `json:"systemCode"`
	HTTPStatus        any               `json:"httpStatus"`
}

// ModelProtocolMetadata exposes native provider protocol capabilities.
type ModelProtocolMetadata struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Operations []string `json:"operations"`
}
