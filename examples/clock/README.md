# Clock example

Demonstrates pushing periodic server-side updates to a single connected client.

## Features demonstrated

- Starting background work only when `s.Connected()` is true (WebSocket mount, not initial HTTP GET)
- Using a single `time.NewTicker(time.Second)` that stops when `ctx.Done()` fires
- Sending self events with `s.Self` and handling them via `HandleSelf`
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
