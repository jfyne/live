package components

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	g "github.com/maragudk/gomponents"
	c "github.com/maragudk/gomponents/components"
	h "github.com/maragudk/gomponents/html"

	"github.com/jfyne/live"
	"github.com/jfyne/live/page"
)

const (
	validateTZ  = "validate-tz"
	addTime     = "add-time"
	removeClock = "remove-clock"
)

// PageState holds the state tracked for the world clocks page.
type PageState struct {
	Title           string
	ValidationError string
	Clocks          []*page.Component[ClockState]
	nextID          int
}

func validateTimezone(raw string) (string, string) {
	tz := strings.TrimSpace(raw)
	if tz == "" {
		return "", "Timezone is required"
	}
	if _, err := NewClockState(tz); err != nil {
		return "", fmt.Sprintf("Timezone %s does not exist", tz)
	}
	return tz, ""
}

func pageRender(w io.Writer, rc page.RenderContext[PageState]) error {
	state := rc.State
	// Here we use the gomponents library to do typed rendering.
	// https://github.com/maragudk/gomponents
	return c.HTML5(c.HTML5Props{
		Title:    state.Title,
		Language: "en",
		Head: []g.Node{
			h.StyleEl(h.Type("text/css"),
				g.Raw(`body {font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif, "Apple Color Emoji", "Segoe UI Emoji", "Segoe UI Symbol"; }`),
			),
		},
		Body: []g.Node{
			h.H1(g.Text("World Clocks")),
			h.Form(
				h.ID("tz-form"),
				g.Attr("live-change", rc.Event(validateTZ)),
				g.Attr("live-submit", rc.Event(addTime)),
				h.Div(
					h.P(g.Text("Try Europe/London or America/New_York")),
					h.Input(h.Name("tz")),
					g.If(state.ValidationError != "", h.Span(g.Text(state.ValidationError))),
				),
				h.Input(h.Type("submit"), g.If(state.ValidationError != "", h.Disabled())),
			),
			h.Div(
				g.Group(g.Map(state.Clocks, func(cl *page.Component[ClockState]) g.Node {
					return rc.Node(cl)
				})),
			),
			h.Script(h.Src("/live.js")),
		},
	}).Render(w)
}

// NewPage creates a new world clocks page component with 1-second ticks.
func NewPage(id, title string) (*page.Component[PageState], error) {
	return NewPageWithInterval(id, title, time.Second)
}

// NewPageWithInterval creates a new world clocks page component with a custom tick interval.
func NewPageWithInterval(id, title string, tickInterval time.Duration) (*page.Component[PageState], error) {
	return page.New[PageState](id,
		page.WithState(PageState{
			Title:  title,
			Clocks: []*page.Component[ClockState]{},
		}),
		page.WithEvent(validateTZ, func(_ context.Context, cmp *page.Context[PageState], p live.Params) error {
			_, msg := validateTimezone(p.String("tz"))
			cmp.Update(func(s *PageState) {
				s.ValidationError = msg
			})
			return nil
		}),
		page.WithEvent(addTime, func(_ context.Context, cmp *page.Context[PageState], p live.Params) error {
			tz, msg := validateTimezone(p.String("tz"))
			if msg != "" {
				cmp.Update(func(s *PageState) {
					s.ValidationError = msg
				})
				return nil
			}
			clockID := fmt.Sprintf("clock-%d", cmp.State().nextID+1)
			clock, err := NewClockWithInterval(clockID, tz, tickInterval)
			if err != nil {
				cmp.Update(func(s *PageState) {
					s.ValidationError = err.Error()
				})
				return nil
			}
			if err := cmp.Mount(clock); err != nil {
				return err
			}
			cmp.Update(func(s *PageState) {
				s.nextID++
				s.ValidationError = ""
				s.Clocks = append(slices.Clone(s.Clocks), clock)
			})
			return nil
		}),
		page.WithSelfPayload(removeClock, func(_ context.Context, cmp *page.Context[PageState], clockID string) error {
			if err := cmp.UnmountID(clockID); err != nil {
				return err
			}
			cmp.Update(func(s *PageState) {
				s.Clocks = slices.DeleteFunc(slices.Clone(s.Clocks), func(cl *page.Component[ClockState]) bool {
					return cl.ID() == clockID
				})
			})
			return nil
		}),
		page.WithRender(pageRender),
	)
}
