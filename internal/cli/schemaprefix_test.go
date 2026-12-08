package cli

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	require.NoError(t, err)
	return u
}

func TestWithinPrefix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefix string
		url    string
		want   bool
	}{
		{"inside", "https://example.com/pinned/", "https://example.com/pinned/a.json", true},
		{"prefix itself", "https://example.com/pinned/", "https://example.com/pinned/", true},
		{"dot segment inside", "https://example.com/pinned/", "https://example.com/pinned/./a.json", true},
		{"parent segment escapes", "https://example.com/pinned/", "https://example.com/pinned/../main/a.json", false},
		{"encoded parent segment escapes", "https://example.com/pinned/", "https://example.com/pinned/%2e%2e/main/a.json", false},
		{"double encoded dots stay literal", "https://example.com/pinned/", "https://example.com/pinned/%252e%252e/a.json", true},
		{"sibling with same start", "https://example.com/pinned/", "https://example.com/pinnedevil/a.json", false},
		{"prefix without slash exact", "https://example.com/pinned", "https://example.com/pinned", true},
		{"prefix without slash child", "https://example.com/pinned", "https://example.com/pinned/a.json", true},
		{"prefix without slash sibling", "https://example.com/pinned", "https://example.com/pinnedevil", false},
		{"other host", "https://example.com/pinned/", "https://evil.example/pinned/a.json", false},
		{"host suffix", "https://example.com/pinned/", "https://example.com.evil.test/pinned/a.json", false},
		{"host case differs", "https://example.com/pinned/", "https://EXAMPLE.com/pinned/a.json", true},
		{"other port", "https://example.com/pinned/", "https://example.com:8443/pinned/a.json", false},
		{"default port explicit", "https://example.com/pinned/", "https://example.com:443/pinned/a.json", true},
		{"http scheme", "https://example.com/pinned/", "http://example.com/pinned/a.json", false},
		{"file scheme", "https://example.com/pinned/", "file:///pinned/a.json", false},
		{"userinfo", "https://example.com/pinned/", "https://user@example.com/pinned/a.json", false},
		{"backslash", "https://example.com/pinned/", "https://example.com/pinned/..%5c..%5cmain/a.json", false},
		{"encoded nul", "https://example.com/pinned/", "https://example.com/pinned/a%00.json", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, withinPrefix(mustURL(t, tc.prefix), mustURL(t, tc.url)))
		})
	}
}
