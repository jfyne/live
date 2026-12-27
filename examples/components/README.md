# Components package

Reusable library package demonstrating Live's `page.Component` API. It is not a standalone binary; run it via the [`clocks`](../clocks) example.

## Components

- `NewPage` (`page.go`) — Root page component rendered with [`gomponents`](https://github.com/maragudk/gomponents). Uses `cmp.Event` to scope `validate-tz` and `add-time` events, validates timezone names with `NewClockState`, dynamically initializes child clocks via `page.Init(ctx, ...)` so tickers stop on disconnect, and renders children with `page.Render`.
- `NewClock` (`clock.go`) — Clock component rendered with `page.HTML`. Validates timezones via `time.LoadLocation`, rejects empty names, starts a single cancelable `time.NewTicker(time.Second)` only when `c.Socket.Connected()` is true, and updates immutable `*ClockState` snapshots on `tick` via `c.HandleSelf`.

## Run

From `examples/`:

```bash
go run ./clocks
```

## Tests

From `examples/`:

```bash
go test -race ./components
```
