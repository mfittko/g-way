package eventtransformer

// Package eventtransformer provides event transformation logic for different LLM API providers.
// Each provider (e.g., OpenAI, Anthropic) should have its own transformer implementation.

// Transformer is the interface for provider-specific event transformers.
type Transformer interface {
	TransformEvent(event map[string]interface{}) (map[string]interface{}, error)
}

// DispatchTransformer returns the appropriate transformer for a given provider.
func DispatchTransformer(provider string) Transformer {
	switch provider {
	case "openai":
		return &OpenAITransformer{}
	// case "anthropic":
	// 	return &AnthropicTransformer{}
	default:
		return nil
	}
}

// OpenAITransformer implements Transformer for OpenAI events.
type OpenAITransformer struct {
	// NoEstimate turns off the token estimate for an event without reported usage.
	// An estimate can download the tiktoken encoding. A stream without `data: [DONE]` never gets one.
	NoEstimate bool
}
