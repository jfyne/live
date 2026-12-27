package live

import (
	"context"
	"html/template"
	"net/http"
)

// ThermoModel holds the state of our thermostat.
type ThermoModel struct {
	C float32
}

var thermoTmpl = template.Must(template.New("thermo").Parse(`
	<div>{{.State.C}}</div>
	<button live-click="temp-up">+</button>
	<button live-click="temp-down">-</button>
	<!-- Include to make live work -->
	<script src="/live.js"></script>
`))

// Example shows a simple temperature control using the typed View API and the
// "live-click" event.
func Example() {
	// Create a typed View backed by a pre-parsed html/template.
	// WithViewMount initializes the state when a new page loads.
	v, err := NewView[ThermoModel](
		WithViewTemplate[ThermoModel](thermoTmpl),
		WithViewMount(func(_ context.Context, s *SocketOf[ThermoModel]) error {
			if !s.HasState() {
				s.Set(ThermoModel{C: 19.5})
			}
			return nil
		}),
	)
	if err != nil {
		panic(err)
	}

	// Update atomically modifies the socket's ThermoModel snapshot and Live
	// diffs and pushes the minimal DOM patch to the browser.
	v.HandleEvent("temp-up", func(_ context.Context, s *SocketOf[ThermoModel], _ Params) error {
		s.Update(func(m *ThermoModel) { m.C += 0.1 })
		return nil
	})

	v.HandleEvent("temp-down", func(_ context.Context, s *SocketOf[ThermoModel], _ Params) error {
		s.Update(func(m *ThermoModel) { m.C -= 0.1 })
		return nil
	})

	http.Handle("/thermostat", NewHttpHandler(context.Background(), v.Handler()))

	// This serves the JS needed to make live work.
	http.Handle("/live.js", Javascript{})

	http.ListenAndServe(":8080", nil)
}
