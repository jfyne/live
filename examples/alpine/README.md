# Alpine example

Demonstrates importing the `@jfyne/live` package, integrating with alpine.js and compiling it with `esbuild`. This
bundles `index.js` into `dist/main.js` which is then embedded and served by the Go binary.

The repo includes `dist/.gitkeep` so `go build ./...` succeeds out of the box. Run the commands below before opening
the example in a browser to generate `dist/main.js`:

## Setup

```bash
cd examples/alpine
npm install
npm run prepare
cd ..
go run ./alpine
```
