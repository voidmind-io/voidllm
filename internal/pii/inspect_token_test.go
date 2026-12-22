package pii

import (
	"errors"
	"strings"
	"testing"
)

func TestTokenInputIsRejected(t *testing.T) {
	t.Parallel()

	deep := strings.Repeat("[", 200) + strings.Repeat("]", 200)
	tests := []struct {
		name string
		body string
		want bool
	}{
		{"input int[]", `{"model":"m","input":[1,2,3]}`, true},
		{"input int[][]", `{"model":"m","input":[[1,2],[3]]}`, true},
		{"input mixed", `{"model":"m","input":["a@b.example",42]}`, true},
		{"input nested mixed", `{"model":"m","input":[["a",-1]]}`, true},
		{"input float", `{"model":"m","input":[1.5]}`, true},
		{"input deeply nested", `{"model":"m","input":` + deep + `}`, true},
		{"prompt int[]", `{"model":"m","prompt":[1234,5678]}`, true},
		{"prompt int[][]", `{"model":"m","prompt":[[1,2],[3,4]]}`, true},
		{"prompt mixed", `{"model":"m","prompt":["hello",42]}`, true},
		{"other letter case", `{"model":"m","input":"text","Input":[1,2]}`, true},
		{"rerank documents", `{"model":"m","query":"q","documents":[[1,2]]}`, true},
		{"rerank query", `{"model":"m","query":[1,2],"documents":["d"]}`, true},
		{"score texts", `{"model":"m","text_1":"a","text_2":[5]}`, true},
		{"token id field", `{"model":"m","prompt_token_ids":[1,2]}`, true},
		{"input string", `{"model":"m","input":"1 2 3"}`, false},
		{"input strings", `{"model":"m","input":["1","2"]}`, false},
		{"documents with numeric metadata", `{"model":"m","documents":[{"text":"a","year":2020}]}`, false},
		{"token ids for sampling", `{"model":"m","prompt":"a","stop_token_ids":[1],"logit_bias":{"1":2}}`, false},
		{"single number", `{"model":"m","input":5}`, false},
		{"object element", `{"model":"m","input":[{"x":1}]}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			found, err := Inspect(ShapeOpenAI, []byte(tc.body))
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if got := found.TokenInput; got != tc.want {
				t.Errorf("TokenInput = %v, want %v", got, tc.want)
			}
			_, err = newTestFilter(t).AnonymizeJSON([]byte(tc.body))
			if got := errors.Is(err, ErrTokenInput); got != tc.want {
				t.Errorf("AnonymizeJSON error = %v, want ErrTokenInput: %v", err, tc.want)
			}
		})
	}
}

// Only the arguments of a tool call are exempt from the search for token ids
// and prompt embeddings.
func TestToolDataPositions(t *testing.T) {
	t.Parallel()

	const ids, embeds = `{"input_ids":[1]}`, `{"prompt_embeds":"x"}`
	message := func(members string) string {
		return `{"model":"m","messages":[{"role":"assistant",` + members + `}]}`
	}
	tests := []struct {
		name string
		body string
		want bool
	}{
		{"function arguments", message(`"tool_calls":[{"function":{"name":"f","arguments":` + ids + `}}]`), false},
		{"function arguments embeds", message(`"tool_calls":[{"function":{"arguments":` + embeds + `}}]`), false},
		{"legacy function_call arguments", message(`"function_call":{"arguments":` + ids + `}`), false},
		{"custom tool input", message(`"tool_calls":[{"custom":{"input":` + ids + `}}]`), false},
		{"tool schema", `{"model":"m","tools":[{"function":{"parameters":{"examples":[` + ids + `]}}}],"functions":[{"parameters":` + embeds + `}]}`, false},
		{"beside the arguments", message(`"tool_calls":[{"function":{"arguments":"{}","token_ids":[1]}}]`), true},
		{"beside the function", message(`"tool_calls":[{"extra":` + ids + `}]`), true},
		{"arguments outside a tool call", message(`"arguments":` + ids), true},
		{"input of a function", message(`"tool_calls":[{"function":{"input":` + ids + `}}]`), true},
		{"tools inside a message", message(`"tools":[` + ids + `]`), true},
		{"tools inside a document", `{"model":"m","documents":[{"tools":` + ids + `}]}`, true},
		{"function_call inside a document", `{"model":"m","documents":[{"function_call":{"arguments":` + ids + `}}]}`, true},
		{"embeds inside a document", `{"model":"m","documents":[{"tool_calls":` + embeds + `}]}`, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			found, err := Inspect(ShapeOpenAI, []byte(tc.body))
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}
			if found.TokenInput != tc.want {
				t.Errorf("TokenInput = %v, want %v", found.TokenInput, tc.want)
			}
		})
	}
}
