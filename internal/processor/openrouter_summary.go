package processor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenRouterModel is the default model asked through OpenRouter; OPENROUTER_MODEL overrides it.
const OpenRouterModel = "anthropic/claude-haiku-5.5"

// OpenRouterSummarizer asks a model through OpenRouter for the same draft, with the same
// instructions and schema as ClaudeSummarizer. Its answer passes through Checked like any
// other: advice only.
type OpenRouterSummarizer struct {
	apiKey string
	model  string
	client *http.Client
	url    string
}

func NewOpenRouterSummarizer(apiKey, model string) OpenRouterSummarizer {
	return OpenRouterSummarizer{
		apiKey: apiKey,
		model:  cmp.Or(model, OpenRouterModel),
		client: &http.Client{Timeout: 60 * time.Second},
		url:    "https://openrouter.ai/api/v1/chat/completions",
	}
}

type openRouterMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type openRouterResponse struct {
	Choices []struct {
		Message struct {
			Content *string `json:"content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
		Error        *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"choices"`
}

func (s OpenRouterSummarizer) Summarize(ctx context.Context, evidence Evidence) (Draft, error) {
	encoded, err := json.Marshal(evidence)
	if err != nil {
		return Draft{}, err
	}
	allowed, _ := json.Marshal(Canonicals)
	prompt := "Allowed meanings by kind: " + string(allowed) + "\n<evidence>\n" + string(encoded) + "\n</evidence>"
	body, err := json.Marshal(map[string]any{
		"model":      s.model,
		"max_tokens": 4000,
		"messages": []openRouterMessage{
			{Role: "system", Content: summaryInstructions},
			{Role: "user", Content: prompt},
		},
		"response_format": map[string]any{
			"type":        "json_schema",
			"json_schema": map[string]any{"name": "status_summary", "strict": true, "schema": summarySchema},
		},
		// Route only to providers that honour the schema, rather than one that ignores it.
		"provider": map[string]any{"require_parameters": true},
	})
	if err != nil {
		return Draft{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return Draft{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+s.apiKey)
	response, err := s.client.Do(request)
	if err != nil {
		return Draft{}, fmt.Errorf("ask %s: %w", s.model, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return Draft{}, err
	}
	if response.StatusCode != http.StatusOK {
		// The error body names the problem (credits, bad request); it never echoes the key.
		return Draft{}, fmt.Errorf("ask %s: %d %s", s.model, response.StatusCode, strings.TrimSpace(string(raw)))
	}
	var answer openRouterResponse
	if err := json.Unmarshal(raw, &answer); err != nil {
		return Draft{}, fmt.Errorf("the model's reply is not JSON: %w", err)
	}
	if len(answer.Choices) == 0 {
		return Draft{}, errors.New("the model gave no answer")
	}
	choice := answer.Choices[0]
	if choice.Error != nil {
		return Draft{}, fmt.Errorf("ask %s: %s", s.model, choice.Error.Message)
	}
	if choice.FinishReason != "stop" || choice.Message.Content == nil {
		return Draft{}, fmt.Errorf("the model gave no complete answer (%s)", choice.FinishReason)
	}
	var draft Draft
	if err := json.Unmarshal([]byte(*choice.Message.Content), &draft); err != nil {
		return Draft{}, fmt.Errorf("the model's answer is not the expected JSON: %w", err)
	}
	draft.Model = s.model
	return draft, nil
}
