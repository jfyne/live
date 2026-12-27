# Components package

Reusable library package demonstrating Live's typed `page.Component[S]` API. It is not a standalone binary; run it via the [`clocks`](../clocks) example.

## Components

- `NewPage` / `NewPageWithInterval` (`page.go`) — Root `page.Component[PageState]` rendered with [`gomponents`](https://github.com/maragudk/gomponents). Uses `rc.Event` to scope `validate-tz` and `add-time` events, validates empty and invalid timezones cleanly, mounts child clocks via `cmp.Mount`, unmounts them via `cmp.UnmountID` when notified via `remove-clock`, and renders children with `rc.Node`.
- `NewClock` / `NewClockWithInterval` (`clock.go`) — Typed `page.Component[ClockState]` rendered with a pre-parsed `html/template` via `page.WithTemplate`. Validates timezones via `time.LoadLocation`, runs a cancelable ticker with `c.Go`, updates state via `page.WithSelfPayload`, and notifies its parent via `c.NotifyParent` when its Remove button is clicked.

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
