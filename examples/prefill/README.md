# Prefill example

Demonstrates a pre-populated edit form (`Test User`, age `35`) with live validation and guarded saving.

## Features demonstrated

- Pre-filling form inputs from initial `live.NewView[model]` state in `WithViewMount`
- Live form validation via `live-change="validate"`
- Form submission via `live-submit="save"`
- Unicode rune-count validation (name must be 6–10 runes)
- Preserving existing state when submitting invalid values

## Run

From `examples/`:

```bash
go run ./prefill
```

Then open `http://localhost:8080`.

## Tests

From `examples/`:

```bash
go test -race ./prefill
```
