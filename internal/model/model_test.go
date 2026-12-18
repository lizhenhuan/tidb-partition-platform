package model

import "testing"

func TestItemActionOrDefault(t *testing.T) {
	cases := map[string]string{
		"":      "drop",
		"drop":  "drop",
		"add":   "add",
		"other": "other",
	}
	for action, want := range cases {
		if got := (Item{Action: action}).ActionOrDefault(); got != want {
			t.Fatalf("ActionOrDefault(%q) = %q, want %q", action, got, want)
		}
	}
}
