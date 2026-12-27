# Observer example

Runs the drop-in [`github.com/jfyne/live/observer`](../../observer) dashboard at `/` alongside a `/playground` workload LiveView so you can generate real traffic, mailbox activity, heap allocations, goroutine spikes, and structured logs in one tab while inspecting them live in another.

## Run

From `examples/`:

```bash
go run ./observer
```

Then open:

- Observer dashboard: `http://localhost:8080/`
- Workload playground: `http://localhost:8080/playground`

Set `ADDR=:9090` to listen on a different address.

## What to try

1. Open `/` and `/playground` side by side.
2. In `/playground`, click **Slow Handler (1.5s)** and watch the socket flip to `busy` in the **Sockets** tab (and queue events in its mailbox).
3. Click **Disconnect** next to the playground socket in **Sockets**, and watch the playground tab auto-reconnect with fresh state.
4. Click **Spawn 25 Workers**, switch to **Goroutines**, filter by `other` or `live`, and click **Inspect** to open the live stack trace drawer (`Esc` closes it).
5. Click **Allocate 16 MiB**, then **Release Memory**, then **Trigger GC** in the Observer header to watch the SVG Heap sparkline spike and drop.
6. Click **Emit Structured Logs** and **Generate HTTP Traffic**, then open **Logs & Traffic** (`4`).

## Keyboard shortcuts

- `1`–`5` — switch tabs
- `/` — focus search filter
- `p` — pause / resume live ticks
- `Esc` — close goroutine stack drawer

## Tests

From `examples/`:

```bash
go test -race ./observer
```
