# Export reports

| | |
|---|---|
| Status | draft |

## Goal

Users can export a report as a file.

## Non-goals

No scheduled exports.

## Today

Reports show only in the browser.

## Target architecture

An `Exporter` writes a report to a stream. The command line and the server use it.

## Implementation steps

```
1 --> 2 --> 3
```

**Note:** each story needs the one before it.

### Story 1 — Report model

**Depends on:** none

**Done when:** the report model has tests.

Add the `Report` type.

### Story 2 — CSV export

**Depends on:** Story 1

Write the CSV exporter:

- one row per entry
- the header row comes first

```go
// | this | is | not | a | table |
type Exporter interface{ Export(w io.Writer, r Report) error }
```

Keep the  column   order of the report.

**Done when:** `export --format=csv` writes a file
that a spreadsheet opens.

#### Notes

The separator is a comma.

### Story 3 — Server download

**Depends on:** 1, 2

**Done when:** the browser downloads the file.

## Open questions

| # | Question | Story | |
|---|:---|---:|---|
| 1 | Which separator: `,` or `\|`? | 2 | ask the users |
| 2 | Which file name? | Step 2 / 3 | |
| 3 | Which model fields? | 1 | |

| Question | Notes |
|---|---|
| Is a byte order mark necessary? | story 2 decides |
| Who owns the server? | Story 3 |

```
| Question | Story |
|---|---|
| Not a question | 2 |
```

## Decision log

| Date | Decision |
|---|---|
| 2026-01-01 | CSV is the first format. |
