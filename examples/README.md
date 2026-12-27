# Live Examples

This directory is its own Go module (`github.com/jfyne/live/examples`) using a local `replace github.com/jfyne/live => ../.` directive in [`go.mod`](./go.mod).

## Quick start

Run any runnable example from inside `examples/`:

```bash
cd examples
go run ./buttons
```

Then open `http://localhost:8080`.

Special cases:

- **Chat** lives at `cmd/chat`: `go run ./chat/cmd/chat`
- **Alpine** bundles JS before running in the browser: run `npm install && npm run prepare` in `examples/alpine/` first (or `go generate ./alpine` after `npm install`)
- **Components** is a reusable library package used by [`clocks`](./clocks) (not a standalone binary)

Build and test all examples:

```bash
cd examples
go build ./...
go test -race ./...
```

## Shared helpers

Standard examples reuse [`examples.go`](./examples.go) and [`root.html`](./root.html):

- `RootHTML` — embedded base HTML layout loading `/live.js`
- `ParseTemplates` — parses `RootHTML` with an example's embedded `view.html` and optional `template.FuncMap`
- `Serve` — runs `http.Server` with `ReadHeaderTimeout: 5s` and graceful `SIGINT`/`SIGTERM` shutdown (5s timeout)

## Examples

| Example | Run command | URL | Demonstrates |
| --- | --- | --- | --- |
| [alpine](./alpine) | `go run ./alpine` (build JS first) | `http://localhost:8080` | `@jfyne/live` npm package, `new Live(hooks, dom)`, Alpine.js `onBeforeElUpdated`, `live.NewView` |
| [buttons](./buttons) | `go run ./buttons` | `http://localhost:8080` | Typed `live.NewView` counter with `s.Update`, `live-click`, `live-window-keyup`, `live-key` |
| [chart](./chart) | `go run ./chart` | `http://localhost:8080` | ApexCharts, `live.NewView`, `Engine.Broadcast`, `live.HandleSelfPayload`, `live-update="ignore"`, `live-hook` |
| [chat](./chat) | `go run ./chat/cmd/chat` | `http://localhost:8080` | Multi-tab chat, `live.NewView`, `s.Broadcast`, `live.HandleSelfPayload`, `live-update="append"`, `live-hook` |
| [classic](./classic) | `go run ./classic` | `http://localhost:8080` | Backwards-compatible untyped `live.NewHandler` API (`.Assigns`, `MountHandler`, `HandleEvent`, `HandleSelf`, `HandleParams`, `UnmountHandler`) |
| [clock](./clock) | `go run ./clock` | `http://localhost:8080` | Typed `live.NewView`, `s.Go` ticker, `s.Self`, `live.HandleSelfPayload` |
| [clocks](./clocks) | `go run ./clocks` | `http://localhost:8080` | World Clocks app running [`components`](./components) with `page.WithRoot` |
| [cluster](./cluster) | `go run ./cluster` | `http://localhost:8080` (`/one`, `/two`, `/three`) | `live.PubSub` across 3 `chat` nodes via `gocloud.dev/pubsub` (`mem://broadcast`) |
| [components](./components) | Library (run via [`clocks`](./clocks)) | — | Reusable typed `page.Component[S]` implementations with `gomponents` and pre-parsed `html/template` |
| [error](./error) | `go run ./error` | `http://localhost:8080` | Event `"err"` hook handling and `live.WithViewError` |
| [observer](./observer) | `go run ./observer` | `http://localhost:8080` (`/`, `/playground`) | Drop-in [`observer`](../observer) dashboard inspecting live sockets, actor mailboxes, SVG sparklines, goroutine stacks, `slog` logs, and HTTP traffic |
| [pagination](./pagination) | `go run ./pagination` | `http://localhost:8080` | `live.NewView`, `v.HandleParams`, client `live-patch`, server `s.PatchURL` |
| [prefill](./prefill) | `go run ./prefill` | `http://localhost:8080` | `live.NewView`, pre-populated form, `live-change`, `live-submit`, rune-count validation |
| [todo](./todo) | `go run ./todo` | `http://localhost:8080` | `live.NewView`, form validation, `live-debounce="blur"`, checkboxes, `live-value-id` toggle |
| [uploads](./uploads) | `go run ./uploads` | `http://localhost:8080` | `live.NewView`, `s.AllowUploads`, `ValidateUploads`, `ConsumeUploads`, custom error formatting |
