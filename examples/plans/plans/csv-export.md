---
title: Export reports as CSV
---

## Problem

People copy the numbers of a report into a spreadsheet by hand.

## Approach

Stream the rows of the report that is on screen. No new dependency.

## Open questions

## Tasks

### endpoint: Serve a report as CSV
type: feature
priority: 1
files: [internal/report/**]
check: answered

Add `GET /reports/<id>.csv` with a header row. Quote fields as RFC 4180 asks.

Done when:
- a test reads the rows back, commas and quotes included

### button: Add a Download CSV button
type: feature
after: endpoint
files: [web/report.html]

Link the report page to its CSV file.

Done when: the button downloads the report on screen

### docs: Describe the CSV export
type: chore
files: [docs/reports.md]

Say which columns the file has and how to get it with curl.

Done when: someone can follow it without asking
