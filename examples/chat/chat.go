package chat

import (
	"context"
	"embed"
	"fmt"
	"html/template"

	"github.com/jfyne/live"
)

const (
	send       = "send"
	newmessage = "newmessage"
)

//go:embed layout.html view.html
var templatesFS embed.FS

type Message struct {
	ID   string // Unique ID per message so that we can use `live-update`.
	User string
	Msg  string
}

type ChatInstance struct {
	Messages []Message
}

func NewHandler() (*live.Handler, error) {
	t, err := template.ParseFS(templatesFS, "layout.html", "view.html")
	if err != nil {
		return nil, fmt.Errorf("parse chat templates: %w", err)
	}

	v, err := live.NewView[ChatInstance](
		live.WithViewTemplate[ChatInstance](t),
		live.WithViewMount(func(_ context.Context, s *live.SocketOf[ChatInstance]) error {
			if !s.HasState() {
				s.Set(ChatInstance{
					Messages: []Message{
						{ID: live.NewID(), User: "Room", Msg: "Welcome to chat " + string(s.ID())},
					},
				})
			}
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}

	// Handle user sending a message. Returning nil cannot revert the broadcast update.
	v.HandleEvent(send, func(_ context.Context, s *live.SocketOf[ChatInstance], p live.Params) error {
		msg := p.String("message")
		if msg == "" {
			return nil
		}
		data := Message{
			ID:   live.NewID(),
			User: string(s.ID()),
			Msg:  msg,
		}
		if err := s.Broadcast(newmessage, data); err != nil {
			return fmt.Errorf("failed broadcasting new message: %w", err)
		}
		return nil
	})

	// Handle the broadcasted events (both direct struct and JSON-decoded PubSub maps).
	live.HandleSelfPayload(v, newmessage, func(_ context.Context, s *live.SocketOf[ChatInstance], msg Message) error {
		// Here we don't append to messages as we don't want to use
		// loads of memory. `live-update="append"` handles the appending
		// of messages in the DOM.
		s.Set(ChatInstance{Messages: []Message{msg}})
		return nil
	})

	return v.Handler(), nil
}
