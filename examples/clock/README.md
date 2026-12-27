# Clock example

Demonstrates pushing periodic server-side updates to a single connected client.

## Features demonstrated

- Typed `live.NewView[clock]` with `WithViewMount` initializing state when `!s.HasState()`
- Starting socket-scoped background work with `s.Go` (skipped on HTTP GET, canceled on disconnect)
- Using a single `time.NewTicker(time.Second)` sending `s.Self` events handled via `live.HandleSelfPayload`
- Updating both the document `<title>` and `<time>` element live

## Run

From `examples/`:

```bash
go run ./clock
```

Then open `http://localhost:8080`.

## Tests

From `examples/`:

```bash
go test -race ./clock
```
