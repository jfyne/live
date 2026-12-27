package observer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jfyne/live"
	"github.com/jfyne/live/page"
)

const (
	defaultTitle          = "Live Observer"
	defaultScriptPath     = "/live.js"
	defaultSampleInterval = time.Second
	selfEngineName        = "observer"
)

// NavLink defines an optional navigation link shown in the observer header.
type NavLink struct {
	Label string
	Href  string
}

type engineEntry struct {
	name   string
	engine *live.Engine
}

// Option configures a Dashboard.
type Option func(*Dashboard) error

// Dashboard is a mountable http.Handler serving the live observer UI.
type Dashboard struct {
	title          string
	scriptPath     string
	sampleInterval time.Duration
	includeSelf    bool
	allowActions   bool
	navLinks       []NavLink
	engines        []engineEntry
	logs           *LogBuffer
	traffic        *TrafficTracker

	engine  *live.Engine
	sampler *runtimeSampler
}

// WithTitle sets the dashboard header and page title.
func WithTitle(title string) Option {
	return func(d *Dashboard) error {
		title = strings.TrimSpace(title)
		if title == "" {
			return errors.New("observer title cannot be empty")
		}
		d.title = title
		return nil
	}
}

// WithEngine registers a live.Engine to monitor under name.
func WithEngine(name string, engine *live.Engine) Option {
	return func(d *Dashboard) error {
		name = strings.TrimSpace(name)
		if name == "" {
			return errors.New("engine name cannot be empty")
		}
		if engine == nil {
			return fmt.Errorf("engine %q cannot be nil", name)
		}
		for i, existing := range d.engines {
			if existing.name == name {
				d.engines[i].engine = engine
				return nil
			}
		}
		d.engines = append(d.engines, engineEntry{name: name, engine: engine})
		return nil
	}
}

// WithIncludeSelf controls whether the observer includes its own internal
// live.Engine in the Sockets tab (defaults to true).
func WithIncludeSelf(include bool) Option {
	return func(d *Dashboard) error {
		d.includeSelf = include
		return nil
	}
}

// WithLogBuffer attaches a LogBuffer to display in the Logs & Traffic tab.
func WithLogBuffer(buf *LogBuffer) Option {
	return func(d *Dashboard) error {
		d.logs = buf
		return nil
	}
}

// WithTrafficTracker attaches a TrafficTracker to display in the Logs & Traffic tab.
func WithTrafficTracker(tracker *TrafficTracker) Option {
	return func(d *Dashboard) error {
		d.traffic = tracker
		return nil
	}
}

// WithSampleInterval sets the background runtime sampling interval (clamped to >= 250ms).
func WithSampleInterval(interval time.Duration) Option {
	return func(d *Dashboard) error {
		if interval <= 0 {
			return errors.New("sample interval must be positive")
		}
		d.sampleInterval = interval
		return nil
	}
}

// WithActions enables or disables mutating actions (Trigger GC, Disconnect Socket, Clear).
// Enabled by default; set to false for read-only observer deployments.
func WithActions(allow bool) Option {
	return func(d *Dashboard) error {
		d.allowActions = allow
		return nil
	}
}

// WithScriptPath sets the URL used in the <script src="..."> tag for live.js.
// Defaults to "/live.js".
func WithScriptPath(path string) Option {
	return func(d *Dashboard) error {
		path = strings.TrimSpace(path)
		if path == "" {
			return errors.New("script path cannot be empty")
		}
		d.scriptPath = path
		return nil
	}
}

// WithNavLink adds an external link to the observer header (e.g. back to the app).
func WithNavLink(label, href string) Option {
	return func(d *Dashboard) error {
		label = strings.TrimSpace(label)
		href = strings.TrimSpace(href)
		if label == "" || href == "" {
			return errors.New("nav link label and href cannot be empty")
		}
		d.navLinks = append(d.navLinks, NavLink{Label: label, Href: href})
		return nil
	}
}

// New creates a new Dashboard whose background runtime sampler and live engine
// are scoped to ctx.
func New(ctx context.Context, opts ...Option) (*Dashboard, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	d := &Dashboard{
		title:          defaultTitle,
		scriptPath:     defaultScriptPath,
		sampleInterval: defaultSampleInterval,
		includeSelf:    true,
		allowActions:   true,
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("observer option cannot be nil")
		}
		if err := opt(d); err != nil {
			return nil, err
		}
	}

	h := live.NewHandler(
		page.WithRoot(func(_ context.Context, _ *live.Socket) (page.AnyComponent, error) {
			return d.newRootComponent()
		}),
	)
	d.engine = live.NewHttpHandler(ctx, h)

	if d.includeSelf {
		hasSelf := false
		for _, entry := range d.engines {
			if entry.name == selfEngineName {
				hasSelf = true
				break
			}
		}
		if !hasSelf {
			d.engines = append(d.engines, engineEntry{name: selfEngineName, engine: d.engine})
		}
	}

	d.sampler = newRuntimeSampler(ctx, d.sampleInterval, func() (int, float64) {
		var active int
		for _, entry := range d.engines {
			active += entry.engine.Snapshot().ActiveSockets
		}
		var rps float64
		if d.traffic != nil {
			rps = d.traffic.Snapshot().ReqPerSec
		}
		return active, rps
	})

	return d, nil
}

// Engine returns the observer's internal live.Engine.
func (d *Dashboard) Engine() *live.Engine {
	if d == nil {
		return nil
	}
	return d.engine
}

// ServeHTTP serves the embedded live.js client bundle, its sourcemap, and the
// observer HTML/WebSocket handler.
func (d *Dashboard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if d == nil || d.engine == nil {
		http.Error(w, "observer not initialized", http.StatusInternalServerError)
		return
	}
	if r.URL.Path == d.scriptPath || strings.HasSuffix(r.URL.Path, "/live.js") {
		(live.Javascript{}).ServeHTTP(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/auto.js.map") {
		(live.JavascriptMap{}).ServeHTTP(w, r)
		return
	}
	d.engine.ServeHTTP(w, r)
}

func (d *Dashboard) findEngine(name string) (*live.Engine, bool) {
	for _, entry := range d.engines {
		if entry.name == name {
			return entry.engine, true
		}
	}
	return nil, false
}
