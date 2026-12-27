package components

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jfyne/live"
	"github.com/jfyne/live/page"
)

const tick = "tick"

// ClockState the state we are tracking per clock.
type ClockState struct {
	TZ   string
	Time time.Time
	loc  *time.Location
}

// FormattedTime output the time in a nice format.
func (c ClockState) FormattedTime() string {
	return c.Time.Format("15:04:05")
}

// Update returns a new ClockState with the given time in the clock's location.
func (c *ClockState) Update(t time.Time) *ClockState {
	return &ClockState{
		TZ:   c.TZ,
		Time: t.In(c.loc),
		loc:  c.loc,
	}
}

// NewClockState create a new clock state from a timezone string.
func NewClockState(timezone string) (*ClockState, error) {
	if strings.TrimSpace(timezone) == "" {
		return nil, errors.New("timezone is required")
	}
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, err
	}
	return &ClockState{
		Time: time.Now().In(location),
		loc:  location,
		TZ:   timezone,
	}, nil
}

// clockRegister register the clocks events.
func clockRegister(c *page.Component) error {
	// The clock listens for a tick event and updates its state without
	// mutating the previous snapshot.
	c.HandleSelf(tick, func(ctx context.Context, d any) (any, error) {
		clock, ok := c.State.(*ClockState)
		if !ok {
			return nil, fmt.Errorf("no clock data")
		}
		now, ok := d.(time.Time)
		if !ok {
			return clock, fmt.Errorf("expected time.Time for tick, got %T", d)
		}
		return clock.Update(now), nil
	})
	return nil
}

// clockMount initialise the clock component.
func clockMount(timezone string) page.MountHandler {
	return func(ctx context.Context, c *page.Component) error {
		state, err := NewClockState(timezone)
		if err != nil {
			return err
		}
		c.State = state

		// Only start ticking after the timezone validates and on a live
		// websocket connection; the single ticker stops on disconnect.
		if c.Socket.Connected() {
			go func() {
				ticker := time.NewTicker(time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case now := <-ticker.C:
						if err := c.Self(ctx, c.Socket, tick, now); err != nil {
							return
						}
					}
				}
			}()
		}
		return nil
	}
}

// clockRender render the clock component.
func clockRender(w io.Writer, c *page.Component) error {
	// The page.HTML helper function renders a go template and passes in the
	// component state.
	return page.HTML(`
        <div>
            <p>{{.TZ}}</p>
            <time>{{.FormattedTime}}</time>
        </div>
    `, c).Render(w)
}

// NewClock create a new clock component.
func NewClock(ID string, h *live.Handler, s *live.Socket, timezone string) (*page.Component, error) {
	return page.NewComponent(ID, h, s,
		page.WithRegister(clockRegister),
		page.WithMount(clockMount(timezone)),
		page.WithRender(clockRender),
	)
}
