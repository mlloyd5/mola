package plan

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// templateTask is the title of the template's task, which check refuses.
const templateTask = "What this task does"

// Template is a new plan's file, ready to fill in.
func Template(title string) (string, error) {
	// Only YAML knows which titles need quotes.
	front, err := yaml.Marshal(map[string]string{"title": strings.Join(strings.Fields(title), " ")})
	return "---\n" + string(front) + body, err
}

const body = `---
<!-- Comments on lines of their own, like this one, reach no ticket. -->

## Problem

<!-- What is wrong or missing, and for whom. -->

## Approach

<!-- How to solve it, and what not to do. -->

## Open questions

<!-- What must be answered before agents start. Delete what is settled. -->

## Tasks

<!-- One task for each ticket. Tasks with nothing to wait for can run at once.
     Settings go right under the heading: type, priority, after, files, labels,
     check. -->

### first-task: ` + templateTask + `
type: task
priority: 2
after: []

What to do, for an agent that has read nothing else.

Done when:
- something a person or a command can check
`
