# Alpine example

Demonstrates importing the `@jfyne/live` npm package, integrating with Alpine.js, and bundling with `esbuild`. It bundles `index.js` into `dist/main.js`, which is embedded with `//go:embed all:dist` and served by the Go binary at `/static/main.js`.

## Features demonstrated

- Custom client initialization via `new Live(hooks, dom)` with `DOM.onBeforeElUpdated` calling `window.Alpine.clone(from.__x, to)`
- Passing hooks directly to `Live` (`example-hook`)
- Typed `live.NewView[Autocomplete]` handling live autocomplete form events (`live-change="suggest"`, `live-submit="submit"`, `live-click="selected"`, `live-value-id`)

## Setup and run

The repo includes `dist/.gitkeep` so `go build ./...` succeeds out of the box. Run the commands below before opening the example in a browser to generate `dist/main.js`:

```bash
cd examples/alpine
npm install
npm run prepare # or: go generate ./alpine (from examples/)
cd ..
go run ./alpine
```

Then open `http://localhost:8080`.

## Tests

From `examples/`:

```bash
go test -race ./alpine
```
