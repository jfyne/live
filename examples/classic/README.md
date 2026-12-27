# Classic handler example

Demonstrates the original untyped `live.NewHandler` API, preserved for backwards compatibility. For new applications, prefer `live.NewView[S]` for single-view pages (see the other examples) and `page.Component[S]` when you need reusable stateful widgets (see [`clocks`](../clocks) and [`components`](../components)).

## Features demonstrated

- `live.NewHandler` with `live.WithTemplateRenderer` and `.Assigns` templates
- `h.MountHandler` returning untyped socket assigns
- `h.HandleEvent` and `h.HandleSelf` (including calling `s.Self` from inside `HandleEvent`)
- `h.HandleParams` running on initial SSR GET and WebSocket `live-patch` navigation
- `h.UnmountHandler` firing on WebSocket disconnect

## Run

From `examples/`:

```bash
go run ./classic
```

Then open `http://localhost:8080`.

## Tests

From `examples/`:

```bash
go test -race ./classic
```
