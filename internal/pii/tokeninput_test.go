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

			doc, err := ParseDocument([]byte(tc.body))
			if err != nil {
				t.Fatalf("ParseDocument: %v", err)
			}
			if got := doc.HasTokenInput(true); got != tc.want {
				t.Errorf("HasTokenInput = %v, want %v", got, tc.want)
			}
			_, err = newTestFilter(t).AnonymizeJSON([]byte(tc.body))
			if got := errors.Is(err, ErrTokenInput); got != tc.want {
				t.Errorf("AnonymizeJSON error = %v, want ErrTokenInput: %v", err, tc.want)
			}
		})
	}
}
