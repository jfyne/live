# Chat example

Demonstrates a real-time chat room. The `chat` package exposes `chat.NewHandler()`, which is reused by both this standalone app (`cmd/chat`) and the [`cluster`](../cluster) example.

## Features demonstrated

- Typed `live.NewView[ChatInstance]`, `s.Broadcast`, and `live.HandleSelfPayload` for delivering messages across local and PubSub-backed sockets
- `live-submit="send"` form handling
- `live-update="append"` with unique `id="{{$msg.ID}}"` per message so the server does not keep full chat history in memory
- `live-hook="chat"` (`mounted` hook) clearing the input field on submit
- `body.live-connected` CSS rules enabling the form once the WebSocket connects

## Run

From `examples/`:

```bash
go run ./chat/cmd/chat
```

Then open `http://localhost:8080` in multiple browser tabs to send messages between them.

## Tests

From `examples/`:

```bash
go test -race ./chat
```
