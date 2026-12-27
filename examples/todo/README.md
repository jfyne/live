# Todo example

Demonstrates a todo list with live form validation, debounced input events, checkboxes, and item toggling.

## Features demonstrated

- Form validation (`live-change="validate"`) and submission (`live-submit="save"`)
- `live-debounce="blur"` on the task input (validates 10–20 runes)
- Reading checkbox state with `p.Checkbox("complete")`
- Toggling task completion via `live-click="done"` and `live-value-id`
- Typed `live.NewView[model]` with atomic `s.Update` cloning the task slice

## Run

From `examples/`:

```bash
go run ./todo
```

Then open `http://localhost:8080`.

## Tests

From `examples/`:

```bash
go test -race ./todo
```
