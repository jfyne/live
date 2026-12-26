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
```

See the [alpine example](https://github.com/jfyne/live/tree/master/examples/alpine) for a complete integration example bundling `@jfyne/live` with `esbuild`.

## Development

From the `web/` directory:

```bash
npm install
npm run build # Type-checks with tsc -noemit and bundles browser/auto.js (+ sourcemap)
npm test      # Runs Jest tests (socket, patch, and sync specs)
```
