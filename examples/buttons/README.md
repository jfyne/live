# Buttons example

Demonstrates a counter wired to both button clicks and keyboard events.

## Features demonstrated

- `live-click` for decrement (`dec`) and increment (`inc`) buttons
- `live-window-keyup` filtered with `live-key="ArrowDown"` and `live-key="ArrowUp"`
- Typed `live.NewView[counter]` with atomic `s.Update` state transitions

## Run

From `examples/`:

```bash
go run ./buttons
```

Then open `http://localhost:8080` and click `-` / `+` or press the Up / Down arrow keys.

## Tests

From `examples/`:

```bash
go test -race ./buttons
```
