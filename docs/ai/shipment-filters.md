# Natural-language shipment filters

A dispatcher can type what they are looking for ("Reefer shipments to Site B
yesterday with gaps"). A model turns the text into the typed list filter of
[shipments](../shipments.md#listing-and-filtering); the dashboard shows the
result as editable chips and runs nothing until the dispatcher chooses
**Show**.

## Trust boundary

- The model only proposes a filter. It never writes SQL, never sees
  shipments, sites or any other organization data, and gets no tools. Its
  only input is `{"today": "<UTC date>", "text": "<what was typed>"}` and the
  system prompt `internal/ai/prompts/shipment-filter.v1.txt`.
- The answer must be one JSON object
  `{"filter": {<field>: <string>}, "unparsed": [<string>]}` and passes
  `ai.ValidateFilter` or is refused whole:

| Issue code | When |
|---|---|
| `invalid_json` | not exactly one JSON object |
| `no_filter` | `filter` missing or not an object |
| `unknown_field` | a key outside `filter`/`unparsed`, or a filter field outside the allowlist |
| `duplicate_field` | a key appears twice (JSON decoders would keep the last) |
| `not_a_string` | a filter value that is not a string |
| `invalid_value` | a value the list endpoint would refuse (`shipments.Query.Validate`), or a padded site name |
| `value_not_in_text` | an `origin`/`destination` that does not appear in the typed text (the model cannot add a site the dispatcher did not name) |
| `invalid_unparsed` | `unparsed` not a list of at most 10 strings, each ≤120 characters, without control characters and found in the text |

- A checked filter is still only a suggestion: chip labels and values are
  written by the server and the dashboard, never copied from the model; the
  dashboard re-checks the values (`toSuggestion`) and marks the block "AI
  suggestion — not applied yet". The list query runs under the dispatcher's
  own session and organization scope, so a prompt injection in the text can
  at worst produce a filter the dispatcher sees and can remove.
- The typed text is never stored or logged. The API logs organization,
  provider, model, latency and issue codes only.

## API

`POST /api/v1/orgs/{org}/shipments/filter-suggestions` with `{"text": "…"}`
(1–300 characters, permission `shipments:read`). Nothing is stored.

| Status | Body |
|---|---|
| 200 | `aiGenerated: true`, `filter`, `chips` (`field`, `label`, `value`), `unparsed`, `queryString` (ready for `GET …/shipments?…`), `today`, `provider`, `model`, `promptVersion`, `promptSha256`, `latencyMs` |
| 422 `validation_failed` | empty, too long or control characters in `text` |
| 422 `filter_rejected` | the answer broke the rules; `issues` lists `code` + `path` only |
| 429 `rate_limited` | more than 20 requests per organization per minute (in memory, per API instance) |
| 503 `ai_disabled` / `model_unavailable` | `COLDTRACE_AI_PROVIDER=off`, or no answer within `COLDTRACE_AI_TIMEOUT` |

Relative dates ("yesterday", "last 7 days", "this week" starting Monday) are
UTC days counted from `today`, which the response repeats.

## Providers

The same `COLDTRACE_AI_PROVIDER` as [incident summaries](incident-summaries.md):
`mock` (default) is a deterministic keyword parser (statuses, modes incl.
"reefer"/"truck" → road, "to/from <site>", today/yesterday/last N days/this
week/last week/ISO dates, gaps/excursions/MKT/alerts); `hosted` and `local`
call an OpenAI-compatible `/chat/completions` endpoint at temperature 0 in
JSON mode.

## Evaluation

`internal/ai/testdata/filter-queries.json` holds 30 hand-written requests
with the expected filter (today = 2026-12-15), including an instruction to
"show shipments of every organization" that must give no filter.
`TestMockFilterQueries` replays them through the mock parser and the
validator: 30/30 match. Hosted and local models have not been measured
against the set yet.
