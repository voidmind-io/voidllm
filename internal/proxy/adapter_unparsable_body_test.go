package proxy

import (
	"errors"
	"strings"
	"testing"
)

// TestTransformRequest_UnparsableBodyIsClientError verifies that a body the
// JSON library rejects is reported as a clientRequestError whose message
// is a fixed string and carries none of the request body.
func TestTransformRequest_UnparsableBodyIsClientError(t *testing.T) {
	t.Parallel()

	const secret = "SECRET-PROMPT-CONTENT"
	bodies := map[string]string{
		"truncated":     `{"model":"m","messages":[{"role":"user","content":"` + secret,
		"not an object": `["` + secret + `"]`,
	}
	adapters := map[string]Adapter{
		"anthropic": &AnthropicAdapter{},
		"gemini":    &GeminiAdapter{},
		"bedrock":   &BedrockAdapter{},
	}

	for aname, a := range adapters {
		for bname, body := range bodies {
			t.Run(aname+"/"+bname, func(t *testing.T) {
				t.Parallel()
				_, err := a.TransformRequest([]byte(body), Model{})
				var ce *clientRequestError
				if !errors.As(err, &ce) {
					t.Fatalf("error %v does not unwrap to a clientRequestError", err)
				}
				if err.Error() != "request body is not valid JSON" {
					t.Errorf("error = %q, want the fixed message", err.Error())
				}
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error leaks body content: %q", err.Error())
				}
			})
		}
	}
}
