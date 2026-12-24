package opendesign

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
)

const (
	maxModels        = 1000
	maxModelIDLength = 256
)

// Model is one text model an account can use. InputModalities is empty when
// the gateway does not report it, which must not be read as "text only".
type Model struct {
	ID               string
	OwnedBy          string
	Created          int64
	ContextLength    int64
	MaxOutputTokens  int64
	Reasoning        bool
	InputModalities  []string
	OutputModalities []string
}

type modelEntry struct {
	ID                  string   `json:"id"`
	OwnedBy             string   `json:"owned_by"`
	Created             int64    `json:"created"`
	Enabled             *bool    `json:"enabled"`
	ContextLength       int64    `json:"context_length"`
	MaxCompletionTokens int64    `json:"max_completion_tokens"`
	SupportsReasoning   bool     `json:"supports_reasoning"`
	InputModalities     []string `json:"input_modalities"`
	OutputModalities    []string `json:"output_modalities"`
	Architecture        struct {
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	Metadata struct {
		ContextLimit      int64 `json:"context_limit"`
		OutputBudget      int64 `json:"output_budget"`
		SupportsReasoning bool  `json:"supports_reasoning"`
	} `json:"metadata"`
}

// Models lists the enabled text models of the account owning apiKey, sorted by
// ID. The client must point at the model gateway.
func (c Client) Models(apiKey string) ([]Model, error) {
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := c.request(http.MethodGet, "/v1/models", apiKey, "", nil, &list); err != nil {
		return nil, err
	}
	if list.Data == nil || len(list.Data) > maxModels {
		return nil, errors.New("model list response is invalid")
	}
	seen := make(map[string]bool, len(list.Data))
	var models []Model
	for _, raw := range list.Data {
		// One entry with an unexpected shape must not hide all other models.
		var entry modelEntry
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		model, usable := entry.model()
		if !usable || seen[model.ID] {
			continue
		}
		seen[model.ID] = true
		models = append(models, model)
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}

func (e modelEntry) model() (Model, bool) {
	model := Model{
		ID:               strings.TrimSpace(e.ID),
		OwnedBy:          strings.TrimSpace(e.OwnedBy),
		Created:          e.Created,
		ContextLength:    firstPositive(e.ContextLength, e.Metadata.ContextLimit),
		MaxOutputTokens:  firstPositive(e.MaxCompletionTokens, e.Metadata.OutputBudget),
		Reasoning:        e.SupportsReasoning || e.Metadata.SupportsReasoning,
		InputModalities:  modalities(e.Architecture.InputModalities, e.InputModalities),
		OutputModalities: modalities(e.Architecture.OutputModalities, e.OutputModalities),
	}
	if len(model.OutputModalities) == 0 {
		model.OutputModalities = []string{"text"}
	}
	enabled := e.Enabled == nil || *e.Enabled
	return model, enabled && validModelID(model.ID) && oneOf("text", model.OutputModalities...)
}

func validModelID(id string) bool {
	return id != "" && len(id) <= maxModelIDLength &&
		strings.IndexFunc(id, func(r rune) bool { return r < 0x20 || r == 0x7f }) < 0
}

func firstPositive(values ...int64) int64 {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

// modalities returns the first non-empty list, reduced to the names CPA and
// OpenAI-compatible clients use ("image/png" becomes "image").
func modalities(lists ...[]string) []string {
	for _, list := range lists {
		var out []string
		for _, value := range list {
			kind, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(value)), "/")
			if kind == "pdf" || kind == "application" {
				kind = "file"
			}
			if oneOf(kind, "text", "image", "audio", "video", "file") && !oneOf(kind, out...) {
				out = append(out, kind)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}
