# Chart example

Demonstrates integrating Live with a third-party charting library (ApexCharts) using server-side broadcasts.

## Features demonstrated

- Embedding `*live.Engine` in `RandomEngine` to broadcast updates (`e.Broadcast`) every 2 seconds using a single cancelable `time.NewTicker`
- Typed `live.NewView[chartData]` with `live.HandleSelfPayload` updating state from `math/rand/v2` (`rand.Perm(9)`)
- `live-update="ignore"` on `#chart` so Live does not overwrite the ApexCharts DOM
- `live-hook="regenerate"` (`updated` hook) parsing JSON from `#chart-options` and calling `window.chart.updateOptions(...)`

## Run

From `examples/`:

```bash
go run ./chart
```

Then open `http://localhost:8080`.

## Tests

From `examples/`:

```bash
go test -race ./chart
```
