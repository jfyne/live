package components

import (
	"context"
	"errors"
	"html/template"
	"strings"
	"time"

	"github.com/jfyne/live"
	"github.com/jfyne/live/page"
)

const (
	tick   = "tick"
	remove = "remove"
)

var clockTmpl = template.Must(template.New("clock").Parse(`
	<div id="{{.ID}}">
		<p>{{.State.TZ}}</p>
		<time>{{.State.FormattedTime}}</time>
		<button type="button" live-click="{{.Event "remove"}}">Remove</button>
	</div>
`))

// ClockState holds the state tracked per clock component.
type ClockState struct {
	TZ   string
	Time time.Time
	loc  *time.Location
}

// FormattedTime outputs the time in HH:MM:SS format.
func (c ClockState) FormattedTime() string {
	return c.Time.Format("15:04:05")
}

// Update returns a new ClockState with t converted to the clock's location.
func (c ClockState) Update(t time.Time) ClockState {
	return ClockState{
		TZ:   c.TZ,
		Time: t.In(c.loc),
		loc:  c.loc,
	}
}

// NewClockState creates a new ClockState from an IANA timezone string.
func NewClockState(timezone string) (ClockState, error) {
	tz := strings.TrimSpace(timezone)
	if tz == "" {
		return ClockState{}, errors.New("timezone is required")
	}
	location, err := time.LoadLocation(tz)
	if err != nil {
		return ClockState{}, err
	}
	return ClockState{
		Time: time.Now().In(location),
		loc:  location,
		TZ:   tz,
	}, nil
}

// NewClock creates a new clock component that ticks once per second.
func NewClock(id, timezone string) (*page.Component[ClockState], error) {
	return NewClockWithInterval(id, timezone, time.Second)
}

// NewClockWithInterval creates a new clock component with a custom tick interval.
func NewClockWithInterval(id, timezone string, interval time.Duration) (*page.Component[ClockState], error) {
	if interval <= 0 {
		return nil, errors.New("tick interval must be positive")
	}
	return page.New[ClockState](id,
		page.WithMount(func(_ context.Context, c *page.Context[ClockState]) (ClockState, error) {
			state, err := NewClockState(timezone)
			if err != nil {
				return ClockState{}, err
			}
			c.Go(func(ctx context.Context) {
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case now := <-ticker.C:
						if err := c.Self(ctx, tick, now); err != nil {
							return
						}
					}
				}
			})
			return state, nil
		}),
		page.WithSelfPayload(tick, func(_ context.Context, c *page.Context[ClockState], now time.Time) error {
			c.Update(func(s *ClockState) {
				*s = s.Update(now)
			})
			return nil
		}),
		page.WithEvent(remove, func(ctx context.Context, c *page.Context[ClockState], _ live.Params) error {
			return c.NotifyParent(ctx, removeClock, c.ID())
		}),
		page.WithTemplate[ClockState](clockTmpl),
	)
}
