package shared

import (
	"testing"
)

func TestTruncate(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		maxLen int
		want   string
	}{
		{name: "empty string with maxLen 0", input: "", maxLen: 0, want: ""},
		{name: "empty string with maxLen 5", input: "", maxLen: 5, want: ""},
		{name: "string shorter than maxLen", input: "hello", maxLen: 10, want: "hello"},
		{name: "string equal to maxLen", input: "hello", maxLen: 5, want: "hello"},
		{name: "string longer than maxLen", input: "hello world", maxLen: 8, want: "hello w…"},
		{name: "maxLen is 1", input: "hello", maxLen: 1, want: "…"},
		{name: "maxLen is 0", input: "hello", maxLen: 0, want: "…"},
		{name: "maxLen is negative", input: "hello", maxLen: -2, want: "…"},
		{name: "unicode multi-byte runes within limit", input: "👋🌍✨🚀", maxLen: 4, want: "👋🌍✨🚀"},
		{name: "unicode multi-byte runes truncated", input: "👋🌍✨🚀🎉", maxLen: 4, want: "👋🌍✨…"},
		{name: "mixed ASCII and CJK", input: "Hello世界你好", maxLen: 8, want: "Hello世界…"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Truncate(tt.input, tt.maxLen); got != tt.want {
				t.Errorf("Truncate(%q, %d) = %q, want %q", tt.input, tt.maxLen, got, tt.want)
			}
		})
	}
}
