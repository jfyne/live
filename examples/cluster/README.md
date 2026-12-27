# Cluster example

Demonstrates broadcasting Live events across multiple server instances using `live.PubSub` and a custom transport (`CloudTransport`) backed by `gocloud.dev/pubsub` (`mem://broadcast`). It mounts three independent [`chat`](../chat) `live.Engine` nodes at `/one`, `/two`, and `/three`.

## Features demonstrated

- Implementing `live.PubSub` transport with `Publish` and `Listen`
- Subscribing multiple `*live.Engine` nodes to a shared topic (`chat-app`)
- Graceful topic and subscription shutdown on context cancellation
- Acknowledging and logging malformed JSON messages without crashing the listener

## Run

From `examples/`:

```bash
go run ./cluster
```

Open `http://localhost:8080` (redirects to `/one`), then open `http://localhost:8080/one`, `http://localhost:8080/two`, and `http://localhost:8080/three` in separate tabs to see messages broadcast across all three nodes.

## Tests

From `examples/`:

```bash
go test -race ./cluster
```
