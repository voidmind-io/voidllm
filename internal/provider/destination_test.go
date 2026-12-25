package provider_test

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/provider"
)

func TestNewDestination(t *testing.T) {
	t.Parallel()

	const region = "eu-central-1"
	type target struct{ provider, baseURL, region string }
	openai := func(u string) target { return target{provider: "openai", baseURL: u} }

	tests := []struct {
		name string
		a, b target
		same bool
	}{
		{"identical", openai("https://api.example.com/v1"), openai("https://api.example.com/v1"), true},
		{"path", openai("https://api.example.com/v1"), openai("https://api.example.com/v2/x"), false},
		{"query and fragment", openai("https://api.example.com"), openai("https://api.example.com?a=1#f"), false},
		{"trailing slash", openai("https://api.example.com/v1"), openai("https://api.example.com/v1/"), true},
		{"several trailing slashes", openai("https://api.example.com/v1"), openai("https://api.example.com/v1//"), true},
		{"slash alone", openai("https://api.example.com"), openai("https://api.example.com/"), true},
		{"userinfo ignored", openai("https://api.example.com/v1"), openai("https://user:secret@api.example.com/v1"), true},
		{"ipv6 zone escaped", openai("https://[fe80::1%25Eth0]"), openai("https://[fe80::1%25%45th0]"), true},
		{"path case", openai("https://api.example.com/v1"), openai("https://api.example.com/V1"), false},
		{"escaped slash", openai("https://api.example.com/a/b"), openai("https://api.example.com/a%2Fb"), false},
		{"escaped letter", openai("https://api.example.com/A"), openai("https://api.example.com/%41"), false},
		{"dot segments", openai("https://api.example.com/v1"), openai("https://api.example.com/a/../v1"), false},
		{"double slash inside", openai("https://api.example.com/a/b"), openai("https://api.example.com/a//b"), false},
		{"empty query", openai("https://api.example.com/v1"), openai("https://api.example.com/v1?"), false},
		{"empty fragment", openai("https://api.example.com/v1"), openai("https://api.example.com/v1#"), false},
		{"slash before a query", openai("https://api.example.com/v1?a=1"), openai("https://api.example.com/v1/?a=1"), false},
		{"slash after a query", openai("https://api.example.com/v1?a=1"), openai("https://api.example.com/v1?a=1/"), false},
		{"host case", openai("https://api.example.com"), openai("https://API.Example.COM"), true},
		{"scheme case", openai("https://api.example.com"), openai("HTTPS://api.example.com"), true},
		{"default https port", openai("https://api.example.com"), openai("https://api.example.com:443"), true},
		{"default http port", openai("http://api.example.com"), openai("http://api.example.com:80"), true},
		{"empty port", openai("https://api.example.com"), openai("https://api.example.com:"), true},
		{"ipv6 default port", openai("https://[::1]"), openai("https://[::1]:443"), true},
		{"leading zeros", openai("https://api.example.com"), openai("https://api.example.com:0443"), true},
		{"leading zeros on another port", openai("http://api.example.com:8000"), openai("http://api.example.com:008000"), true},
		{"port zero", openai("https://api.example.com:0"), openai("https://api.example.com:000"), true},
		{"port zero is not the default", openai("https://api.example.com"), openai("https://api.example.com:0"), false},
		{"ipv6 address case", openai("https://[FE80::1%25en0]"), openai("https://[fe80::1%25en0]"), true},
		{"ipv6 zone case", openai("https://[fe80::1%25En0]"), openai("https://[fe80::1%25en0]"), false},
		{"provider", openai("https://api.example.com"), target{provider: "vllm", baseURL: "https://api.example.com"}, false},
		{"scheme", openai("https://api.example.com"), openai("http://api.example.com"), false},
		{"scheme with same port", openai("https://api.example.com:8000"), openai("http://api.example.com:8000"), false},
		{"host", openai("https://api.example.com"), openai("https://api.example.org"), false},
		{"subdomain", openai("https://api.example.com"), openai("https://eu.api.example.com"), false},
		{"port", openai("https://api.example.com"), openai("https://api.example.com:8443"), false},
		{"userinfo does not name the host", openai("https://api.example.com"), openai("https://api.example.com@other.example"), false},
		{"non ascii look alike", openai("https://k.example.com"), openai("https://\u212a.example.com"), false},
		{"no scheme", openai("api.example.com"), openai("other.example.com"), false},
		{"empty to url", openai(""), openai("https://api.example.com"), false},
		{"no scheme unchanged", openai("api.example.com/v1"), openai("api.example.com/v1"), true},
		{"no scheme other path", openai("api.example.com/v1"), openai("api.example.com/v2"), false},
		{"no scheme gets one", openai("api.example.com/v1"), openai("https://api.example.com/v1"), false},
		{"no scheme with port", openai("localhost:8000/v1"), openai("http://localhost:8000/v1"), false},
		{
			"bedrock region without base url",
			target{provider.Bedrock, "", region}, target{provider.Bedrock, "", "us-east-1"}, false,
		},
		{
			"bedrock region with base url",
			target{provider.Bedrock, "https://proxy.example.com", region},
			target{provider.Bedrock, "https://proxy.example.com", "us-east-1"}, true,
		},
		{
			"bedrock regional default spelled out",
			target{provider.Bedrock, "", region},
			target{provider.Bedrock, provider.BedrockRuntimeBaseURL(region), region}, true,
		},
		{
			"bedrock base url removed",
			target{provider.Bedrock, "https://proxy.example.com", region}, target{provider.Bedrock, "", region}, false,
		},
		{
			"region of another provider",
			target{"openai", "https://api.example.com", region}, target{"openai", "https://api.example.com", ""}, true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := provider.NewDestination(tc.a.provider, tc.a.baseURL, tc.a.region)
			b := provider.NewDestination(tc.b.provider, tc.b.baseURL, tc.b.region)
			if (a == b) != tc.same {
				t.Errorf("destinations %+v and %+v: equal = %v, want %v", a, b, a == b, tc.same)
			}
		})
	}
}
