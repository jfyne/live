package live

import (
	"bytes"
	"encoding/json"
)

// EventConfig configures an event.
type EventConfig func(e *Event) error

const (
	// EventError indicates an error has occurred.
	EventError = "err"
	// EventPatch a patch event containing a diff.
	EventPatch = "patch"
	// EventAck sent when an event is acknowledged.
	EventAck = "ack"
	// EventConnect sent as soon as the server accepts the
	// WS connection.
	EventConnect = "connect"
	// EventParams sent for a URL parameter update. Can be
	// sent both directions.
	EventParams = "params"
	// EventRedirect sent in order to trigger a browser
	// redirect.
	EventRedirect = "redirect"
)

// Event messages that are sent and received by the
// socket.
type Event struct {
	T        string          `json:"t"`
	ID       int             `json:"i,omitempty"`
	Data     json.RawMessage `json:"d,omitempty"`
	SelfData any             `json:"s,omitempty"`
}

// UnmarshalJSON decodes Event using json.Decoder.UseNumber so large integers
// in SelfData preserve full precision as json.Number across JSON PubSub
// transports while keeping string, bool, map, and slice values intact.
func (e *Event) UnmarshalJSON(b []byte) error {
	type eventAlias Event
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var alias eventAlias
	if err := dec.Decode(&alias); err != nil {
		return err
	}
	*e = Event(alias)
	return nil
}

// Params extract params from inbound message.
func (e Event) Params() (Params, error) {
	if len(e.Data) == 0 {
		return Params{}, nil
	}
	var p Params
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return nil, ErrMessageMalformed
	}
	if p == nil {
		return Params{}, nil
	}
	return p, nil
}

// WithID sets an ID on an event.
func WithID(ID int) EventConfig {
	return func(e *Event) error {
		e.ID = ID
		return nil
	}
}

// connectData is sent to the client with EventConnect.
type connectData struct {
	// ID of the socket serving the connection.
	ID SocketID `json:"id"`
	// Page is the HTML that the client is expected to be showing. It is empty
	// when the server does not know.
	Page string `json:"page,omitempty"`
}

type ErrorEvent struct {
	Source Event  `json:"source"`
	Err    string `json:"err"`
}
