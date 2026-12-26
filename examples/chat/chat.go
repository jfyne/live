package chat

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"slices"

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

func NewMessage(data any) Message {
	// This can handle both the chat example, and the cluster example.
	switch m := data.(type) {
	case Message:
		return m
	case map[string]any:
		id, _ := m["ID"].(string)
		user, _ := m["User"].(string)
		msg, _ := m["Msg"].(string)
		return Message{
			ID:   id,
			User: user,
			Msg:  msg,
		}
	}
	return Message{}
}

type ChatInstance struct {
	Messages []Message
}

func NewChatInstance(s *live.Socket) ChatInstance {
	m, ok := s.Assigns().(ChatInstance)
	if !ok {
		return ChatInstance{
			Messages: []Message{
				{ID: live.NewID(), User: "Room", Msg: "Welcome to chat " + string(s.ID())},
			},
		}
	}
	return ChatInstance{Messages: slices.Clone(m.Messages)}
}

func NewHandler() (*live.Handler, error) {
	t, err := template.ParseFS(templatesFS, "layout.html", "view.html")
	if err != nil {
		return nil, fmt.Errorf("parse chat templates: %w", err)
	}

	h := live.NewHandler(live.WithTemplateRenderer(t))

	// Set the mount function for this handler.
	h.MountHandler = func(ctx context.Context, s *live.Socket) (any, error) {
		return NewChatInstance(s), nil
	}

	// Handle user sending a message.
	h.HandleEvent(send, func(ctx context.Context, s *live.Socket, p live.Params) (any, error) {
		m := NewChatInstance(s)
		msg := p.String("message")
		if msg == "" {
			return m, nil
		}
		data := Message{
			ID:   live.NewID(),
			User: string(s.ID()),
			Msg:  msg,
		}
		if err := s.Broadcast(newmessage, data); err != nil {
			return m, fmt.Errorf("failed broadcasting new message: %w", err)
		}
		return NewChatInstance(s), nil
	})

	// Handle the broadcasted events.
	h.HandleSelf(newmessage, func(ctx context.Context, s *live.Socket, data any) (any, error) {
		// Here we don't append to messages as we don't want to use
		// loads of memory. `live-update="append"` handles the appending
		// of messages in the DOM.
		return ChatInstance{Messages: []Message{NewMessage(data)}}, nil
	})

	return h, nil
}
