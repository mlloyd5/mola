package engine

import (
	"encoding/json"
	"testing"

	"github.com/mlloyd5/mola/internal/event"
)

// A trigger's numbers are floats, and an ID must still print as one.
func TestWholeNumbersInTemplates(t *testing.T) {
	var data map[string]any
	must(t, json.Unmarshal([]byte(`{"id": 12345678, "neg": -2000000, "max": 9007199254740992, "small": 7, "frac": 1234567.5,
		"pr": {"id": 87654321}, "ids": [11111111, "a"]}`), &data))
	e, fl := setup(t, "steps:\n  x:\n    agent: dry\n    output: json\n    prompt: '{\"id\": 12345678}'\n")
	_, c, err := e.run(t.Context(), fl, event.Event{ID: "e1", Data: data}, "", nil)
	must(t, err)
	for src, want := range map[string]string{
		`{{ .Event.id }}`:                                        "12345678",
		`{{ .Event.neg }} {{ .Event.max }}`:                      "-2000000 9007199254740992",
		`{{ .Event.small }} {{ .Event.frac }}`:                   "7 1.2345675e+06",
		`{{ .Event.pr }} {{ .Event.pr.id }}`:                     "map[id:87654321] 87654321",
		`{{ quote .Event.id }}`:                                  "'12345678'",
		`{{ join "," .Event.ids }}`:                              "11111111,a",
		`{{ default 1 .Event.id }}`:                              "12345678",
		`{{ .Steps.x.JSON.id }}`:                                 "12345678",
		`{{ json .Event.ids }}`:                                  `[11111111,"a"]`,
		`{{ json .Event.id }}`:                                   "12345678",
		`{{ printf "%.0f" .Event.id }}`:                          "12345678",
		`{{ printf "%.1f %v" .Event.id .Event.id }}`:             "12345678.0 12345678",
		`{{ eq .Event.id 12345678.0 }}`:                          "true",
		`{{ eq .Event.id .Steps.x.JSON.id }}`:                    "true",
		`{{ eq .Event.small 7.0 }}`:                              "true",
		`{{ gt .Event.id 7.5 }} {{ lt .Event.small .Event.id }}`: "true true",
		`{{ if .Event.id }}yes{{ end }}`:                         "yes",
	} {
		if got, err := render("t", src, c); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", src, got, err, want)
		}
	}
}

func TestTruncateCountsCharacters(t *testing.T) {
	for src, want := range map[string]string{
		`{{ truncate 3 "abcdef" }}`: "abc…",
		`{{ truncate 2 "ééé" }}`:    "éé…",
		`{{ truncate 3 "ééé" }}`:    "ééé",
		`{{ truncate 0 "é" }}`:      "…",
		`{{ truncate 0 "" }}`:       "",
	} {
		if got, err := render("t", src, &Context{}); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", src, got, err, want)
		}
	}
}
