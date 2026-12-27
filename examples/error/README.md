# Error example

Demonstrates both client-facing event errors and HTTP-level `h.ErrorHandler` customization.

## Features demonstrated

- Returning an error from an event handler (`live-click="problem"` with `live-value-msg`), causing Live to push an `"err"` event to the client
- Handling the `"err"` event in a `live-hook="err"` hook via `this.handleEvent("err", ...)`
- Typed `live.NewView[struct{}]` with `live.WithViewError` (and a nil check on `live.Writer(ctx)`) responding with `http.Error` (uncomment the `WithViewMount` block in `main.go` to trigger an HTTP 400 on initial load)

## Run

From `examples/`:

```bash
go run ./error
```

Then open `http://localhost:8080` and click **Make a problem**.

## Tests

From `examples/`:

```bash
go test -race ./error
```
