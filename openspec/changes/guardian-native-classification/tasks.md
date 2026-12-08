<!-- scaffolded by uf vdev -->

## 1. Model and client

- [x] 1.1 `DefaultOllamaModel` and `pkg/redact` `defaultModel` become
  `granite3-guardian:8b`; README, `config/settings.json.example`, doc
  comments and tests follow (FR-001). Golden raw-record fixtures keep
  their recorded identifier.
- [x] 1.2 `ollama.Client.GenerateRaw`: `/api/generate` with `raw: true`,
  `stream: false`, temperature 0, `num_ctx` 8192, a short
  `num_predict`, no `format` (FR-002); tests for the request body and
  error paths.

## 2. Guardian

- [x] 2.1 Rewrite `ollama.Guardian.Classify`: native prompt builder
  (FR-002), gate then categories (FR-003), splitting (FR-004), answer
  parsing with one retry (FR-005), errors returned (FR-006).
  `SensitivityResult` carries `Categories`; remove `Confidence`,
  `Reasoning`, the JSON prompt, its parser and the fence stripper.
- [x] 2.2 Table tests over a fake Ollama: clean message (one request),
  flagged with categories, flagged with no category (`none`), two
  pieces with the sensitive text in the last, unparseable answers,
  transport error, empty message.

## 3. Redaction

- [x] 3.1 `pkg/redact` adapter passes every category through and
  validates each (MR-FR-004 unchanged).
- [x] 3.2 `defaultClassifyTimeout` 10 minutes (FR-007); tests.

## 4. Verification

- [x] 4.1 `go vet ./...`, `go test -race -count=1 ./...`, and the CI
  workflow's other checks.
- [x] 4.2 Classify the probe messages against a real
  `granite3-guardian:8b` and record the results in the PR.
