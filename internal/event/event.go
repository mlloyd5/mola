// Package event defines what a trigger hands to a flow run.
package event

// Event is one item produced by a trigger. ID must be stable for the same
// underlying change so it is only processed once.
type Event struct {
	ID   string         `json:"id"`
	Data map[string]any `json:"data"`
}
