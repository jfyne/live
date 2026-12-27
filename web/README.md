# @jfyne/live

Browser client companion package to the Go package [`github.com/jfyne/live`](https://github.com/jfyne/live). Keep the npm package version in sync with the Go module version.

For full documentation, see the root [README](https://github.com/jfyne/live#readme).

## Install

```bash
npm install @jfyne/live
```

## Usage

```typescript
import { Live } from "@jfyne/live";

const hooks = {};
const dom = {}; // Optional DOM interop callbacks, e.g. onBeforeElUpdated.

const live = new Live(hooks, dom);
live.init();

// Tear down listeners, timers, hooks, form snapshots, and the WebSocket:
live.destroy();
```

See the [alpine example](https://github.com/jfyne/live/tree/master/examples/alpine) for a complete integration example bundling `@jfyne/live` with `esbuild`.

## Development

Requires Node.js 22+ (uses the built-in `node:test` runner and native TypeScript type-stripping).

From the `web/` directory:

```bash
npm install
npm run typecheck      # Type-checks library and tests with TypeScript 7 (Go compiler)
npm run lint           # Lints source and tests with oxlint (fails on warnings)
npm run format         # Formats files with oxfmt
npm run format:check   # Checks formatting with oxfmt (used in CI)
npm run build          # Type-checks and bundles browser/auto.js (+ sourcemap) with esbuild
npm run prepublishOnly # Emits ESM dist/*.js and dist/*.d.ts
npm test               # Runs unit tests via node --test + happy-dom
```
