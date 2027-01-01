package model

import (
	"encoding/json"
	"testing"
)

func TestParsePlatformIDAcceptsNumbersAndStrings(t *testing.T) {
	for raw, want := range map[string]string{`2100000001`: "2100000001", `"abc-1"`: "abc-1", `null`: "", ``: "", `""`: ""} {
		if got := ParsePlatformID(json.RawMessage(raw)); got != want {
			t.Errorf("ParsePlatformID(%s) = %q, want %q", raw, got, want)
		}
	}
}
