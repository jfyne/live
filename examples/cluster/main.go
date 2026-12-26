package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"gocloud.dev/pubsub"
	_ "gocloud.dev/pubsub/mempubsub"

	"github.com/jfyne/live"
	"github.com/jfyne/live/examples"
	"github.com/jfyne/live/examples/chat"
)

const (
	app      = "chat-app"
	topicURL = "mem://broadcast"
)

type CloudTransport struct {
	topicURL string
	topic    *pubsub.Topic
}

func NewCloudTransport(ctx context.Context, topicURL string) (*CloudTransport, error) {
	topic, err := pubsub.OpenTopic(ctx, topicURL)
	if err != nil {
		return nil, fmt.Errorf("open topic %q: %w", topicURL, err)
	}
	return &CloudTransport{
		topicURL: topicURL,
		topic:    topic,
	}, nil
}

func (c *CloudTransport) Shutdown(ctx context.Context) error {
	return c.topic.Shutdown(ctx)
}

func (c *CloudTransport) Publish(ctx context.Context, topic string, msg live.Event) error {
	data, err := json.Marshal(live.TransportMessage{Topic: topic, Msg: msg})
	if err != nil {
		return fmt.Errorf("could not publish event: %w", err)
	}
	return c.topic.Send(ctx, &pubsub.Message{
		Body: data,
		Metadata: map[string]string{
			"topic": topic,
		},
	})
}

func (c *CloudTransport) Listen(ctx context.Context, p *live.PubSub) error {
	sub, err := pubsub.OpenSubscription(ctx, c.topicURL)
	if err != nil {
		return fmt.Errorf("could not open subscription: %w", err)
	}
	defer sub.Shutdown(context.Background())

	for {
		msg, err := sub.Receive(ctx)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return nil
			}
			return fmt.Errorf("receive message failed: %w", err)
		}

		var t live.TransportMessage
		if err := json.Unmarshal(msg.Body, &t); err != nil {
			slog.Error("malformed pubsub message received", "err", err)
			msg.Ack()
			continue
		}
		p.Receive(t.Topic, t.Msg)
		msg.Ack()
	}
}

func newClusterMux(ctx context.Context, topic string) (http.Handler, *CloudTransport, error) {
	// Create three instances of the same handler to show how they can all
	// receive the same broadcast messages across a PubSub transport.
	nodes := make([]*live.Engine, 3)
	for i := range nodes {
		h, err := chat.NewHandler()
		if err != nil {
			return nil, nil, err
		}
		nodes[i] = live.NewHttpHandler(ctx, h)
	}

	transport, err := NewCloudTransport(ctx, topic)
	if err != nil {
		return nil, nil, err
	}

	ps := live.NewPubSub(ctx, transport)
	for _, node := range nodes {
		ps.Subscribe(app, node)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/one", http.StatusFound)
	})
	mux.Handle("/one", nodes[0])
	mux.Handle("/two", nodes[1])
	mux.Handle("/three", nodes[2])
	mux.Handle("/live.js", live.Javascript{})
	mux.Handle("/auto.js.map", live.JavascriptMap{})

	return mux, transport, nil
}

func run(ctx context.Context) error {
	mux, transport, err := newClusterMux(ctx, topicURL)
	if err != nil {
		return err
	}
	defer func() {
		if err := transport.Shutdown(context.Background()); err != nil {
			slog.Error("transport shutdown failed", "err", err)
		}
	}()

	slog.Info("cluster endpoints", "one", "/one", "two", "/two", "three", "/three")
	return examples.Serve(ctx, ":8080", mux)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("server error", "err", err)
		os.Exit(1)
	}
}
