package live

import (
	"encoding/json"
	"slices"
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
	T           string          `json:"t"`
	ID          int             `json:"i,omitempty"`
	Data        json.RawMessage `json:"d,omitempty"`
	SelfData    any             `json:"s,omitempty"`
	rawSelfData json.RawMessage
	// uploads are the refs of the files a submit expects to be staged.
	uploads []uint32
}

// UnmarshalJSON keeps standard json.Unmarshal decoding for SelfData (so classic
// handlers continue to see float64 for JSON numbers, even if the caller used
// json.Decoder.UseNumber) while preserving the raw JSON bytes for typed payload
// decoders. Because Event implements json.Unmarshaler, wrapper structs should
// hold Event as a named field rather than embedding it.
func (e *Event) UnmarshalJSON(b []byte) error {
	type wireEvent struct {
		T        string          `json:"t"`
		ID       int             `json:"i,omitempty"`
		Data     json.RawMessage `json:"d,omitempty"`
		SelfData json.RawMessage `json:"s,omitempty"`
		Uploads  []uint32        `json:"u,omitempty"`
	}
	var w wireEvent
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	e.T = w.T
	e.ID = w.ID
	e.Data = w.Data
	e.uploads = w.Uploads
	e.SelfData = nil
	e.rawSelfData = nil
	if len(w.SelfData) > 0 {
		e.rawSelfData = slices.Clone(w.SelfData)
		if err := json.Unmarshal(w.SelfData, &e.SelfData); err != nil {
			return err
		}
	}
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
	// Uploads is set when the client can upload files over the websocket.
	Uploads *uploadConnectData `json:"uploads,omitempty"`
}

type ErrorEvent struct {
	Source Event  `json:"source"`
	Err    string `json:"err"`
}
