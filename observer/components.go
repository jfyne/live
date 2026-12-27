package observer

import (
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jfyne/live"
	"github.com/jfyne/live/page"
)

//go:embed templates/observer.html
var observerHTML string

const (
	tabOverview   = "overview"
	tabSockets    = "sockets"
	tabGoroutines = "goroutines"
	tabLogs       = "logs"
	tabSystem     = "system"

	drawerComponentID = "stack-drawer"
	noticeTopic       = "observer-notice"
	maxSocketRows     = 200
)

var observerFuncs = template.FuncMap{
	"bytes":       formatBytes,
	"bytesInt":    func(b int) string { return formatBytes(uint64(max(0, b))) },
	"duration":    formatDuration,
	"durationNs":  func(ns uint64) string { return formatDuration(time.Duration(ns)) },
	"uptime":      formatUptime,
	"percent":     formatPercent,
	"sparkline":   SparklineSVG,
	"membar":      MemoryBarSVG,
	"levelName":   func(l slog.Level) string { return l.String() },
	"levelClass":  logLevelClass,
	"statusClass": statusCodeClass,
	"timeFmt":     func(t time.Time) string { return t.Format("15:04:05") },
	"timeMsFmt":   func(t time.Time) string { return t.Format("15:04:05.000") },
	"add":         func(a, b int) int { return a + b },
}

var (
	observerTmpl = template.Must(template.New("observer").Funcs(observerFuncs).Parse(observerHTML))
	drawerTmpl   = template.Must(template.New("drawer").Parse(`
<div class="drawer-backdrop" live-click="{{.Event "close"}}"></div>
<aside class="drawer" role="dialog" aria-label="Goroutine stack trace" live-window-keydown="{{.Event "close"}}" live-key="Escape">
	<div class="drawer-head">
		<div>
			<span class="badge cat-{{.State.Group.Category}}">{{.State.Group.Category}}</span>
			<span class="drawer-count">{{.State.Group.Count}} goroutines</span>
			<h3>{{.State.Group.TopFunc}}</h3>
			<p class="mono muted">{{.State.Group.TopFile}}</p>
		</div>
		<div class="drawer-actions">
			<button type="button" class="btn btn-sm" data-copy-target="obs-stack-pre">Copy Stack</button>
			<button type="button" class="btn btn-sm btn-ghost" live-click="{{.Event "close"}}">Close</button>
		</div>
	</div>
	<pre id="obs-stack-pre" class="stack-pre">{{.State.Group.Stack}}</pre>
</aside>`))
)

type noticePayload struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

type dashboardState struct {
	Tab          string
	Query        string
	EngineFilter string
	CatFilter    string
	LevelFilter  string
	GroupID      string
	RateMs       int
	Paused       bool
	Drawer       *page.Component[stackDrawerState]
}

type stackDrawerState struct {
	Group GoroutineGroup
}

type socketRow struct {
	Engine       string
	ID           string
	IsSelf       bool
	Connected    bool
	Busy         bool
	Uptime       string
	MailboxLen   int
	MailboxLimit int
	MailboxPct   int
	Outgoing     int
	BacklogLen   int
	BacklogBytes uint64
	Events       uint64
	SelfEvents   uint64
	Renders      uint64
	MessagesSent uint64
	LastRender   time.Duration
}

type engineSummary struct {
	Name             string
	ActiveSockets    int
	TotalConnections uint64
	TotalDisconnects uint64
	TotalEvents      uint64
	TotalSelfEvents  uint64
	TotalRenders     uint64
	TotalBroadcasts  uint64
	TotalOverflows   uint64
}

type viewData struct {
	Title        string
	ScriptPath   string
	NavLinks     []NavLink
	AllowActions bool
	State        dashboardState
	SelfSocketID string
	Uptime       time.Duration
	Latest       RuntimePoint
	OtherSys     uint64

	// URLs for tab switching preserving rate.
	OverviewURL   string
	SocketsURL    string
	GoroutinesURL string
	LogsURL       string
	SystemURL     string

	// Sparkline series.
	HeapSeries      []float64
	GoroutineSeries []float64
	GCPauseSeries   []float64
	RPSSeries       []float64

	// Aggregate engine counters.
	EngineNames     []string
	EngineSummaries []engineSummary
	TotalActive     int
	TotalEvents     uint64
	TotalRenders    uint64
	TotalBroadcasts uint64
	TotalOverflows  uint64
	SocketRows      []socketRow
	SocketMatched   int
	SocketOmitted   int

	// Goroutines tab.
	TotalGoroutines int
	GoroutineGroups []GoroutineGroup
	DrawerHTML      template.HTML

	// Logs & Traffic tab.
	HasLogs    bool
	HasTraffic bool
	LogTotal   uint64
	Logs       []LogEntry
	Traffic    TrafficSnapshot

	// System tab.
	Build    BuildInfo
	Deps     []ModuleDep
	Settings []BuildSetting

	// Scoped event names.
	EvTogglePause      string
	EvFilter           string
	EvTriggerGC        string
	EvDisconnectSocket string
	EvClearLogs        string
	EvClearTraffic     string
}

func (s dashboardState) normalized() dashboardState {
	switch s.Tab {
	case tabOverview, tabSockets, tabGoroutines, tabLogs, tabSystem:
	default:
		s.Tab = tabOverview
	}
	switch s.RateMs {
	case 500, 1000, 2000, 5000:
	default:
		s.RateMs = 1000
	}
	switch s.LevelFilter {
	case "debug", "info", "warn", "error":
	default:
		s.LevelFilter = "debug"
	}
	return s
}

func (s dashboardState) toValues() url.Values {
	s = s.normalized()
	v := url.Values{}
	if s.Tab != tabOverview {
		v.Set("tab", s.Tab)
	}
	if s.Query != "" {
		v.Set("q", s.Query)
	}
	if s.EngineFilter != "" {
		v.Set("engine", s.EngineFilter)
	}
	if s.CatFilter != "" {
		v.Set("cat", s.CatFilter)
	}
	if s.LevelFilter != "" && s.LevelFilter != "debug" {
		v.Set("level", s.LevelFilter)
	}
	if s.GroupID != "" && s.Tab == tabGoroutines {
		v.Set("group", s.GroupID)
	}
	if s.RateMs != 1000 {
		v.Set("rate", strconv.Itoa(s.RateMs))
	}
	return v
}

func (s dashboardState) tabURL(tab string) string {
	if tab == s.Tab {
		// Clicking the active tab keeps its filters.
		if q := s.toValues().Encode(); q != "" {
			return "?" + q
		}
		return "?tab=" + tab
	}
	v := url.Values{}
	if tab != tabOverview {
		v.Set("tab", tab)
	}
	if s.RateMs != 1000 {
		v.Set("rate", strconv.Itoa(s.RateMs))
	}
	if q := v.Encode(); q != "" {
		return "?" + q
	}
	return "?tab=overview"
}

func (s dashboardState) GroupURL(groupID string) string {
	next := s
	next.Tab = tabGoroutines
	next.GroupID = groupID
	return "?" + next.toValues().Encode()
}

func (d *Dashboard) newRootComponent() (*page.Component[dashboardState], error) {
	rateChanged := make(chan int, 1)
	notifyRate := func(ms int) {
		select {
		case <-rateChanged:
		default:
		}
		select {
		case rateChanged <- ms:
		default:
		}
	}

	syncDrawer := func(ctx context.Context, c *page.Context[dashboardState]) error {
		st := c.State()
		if st.Tab != tabGoroutines || st.GroupID == "" {
			if st.Drawer != nil {
				_ = c.UnmountID(drawerComponentID)
				c.Update(func(s *dashboardState) { s.Drawer = nil })
			}
			return nil
		}
		groups, _ := CollectGoroutines()
		var matched *GoroutineGroup
		for i := range groups {
			if groups[i].ID == st.GroupID {
				matched = &groups[i]
				break
			}
		}
		if matched == nil {
			if st.Drawer != nil {
				_ = c.UnmountID(drawerComponentID)
				c.Update(func(s *dashboardState) {
					s.Drawer = nil
					s.GroupID = ""
				})
			}
			return nil
		}
		if st.Drawer != nil {
			if st.Drawer.State().Group.ID == matched.ID {
				return c.Send(ctx, st.Drawer, "refresh", *matched)
			}
			_ = c.UnmountID(drawerComponentID)
			c.Update(func(s *dashboardState) { s.Drawer = nil })
		}
		drawer, err := newStackDrawerWithRefresh(*matched)
		if err != nil {
			return err
		}
		if err := c.Mount(drawer); err != nil {
			return err
		}
		c.Update(func(s *dashboardState) { s.Drawer = drawer })
		return nil
	}

	return page.New[dashboardState](
		"observer",
		page.WithState(dashboardState{Tab: tabOverview, RateMs: 1000, LevelFilter: "debug"}),
		page.WithMount(func(_ context.Context, c *page.Context[dashboardState]) (dashboardState, error) {
			st := c.State().normalized()
			if c.Connected() {
				curRate := st.RateMs
				c.Go(func(gctx context.Context) {
					ticker := time.NewTicker(time.Duration(curRate) * time.Millisecond)
					defer ticker.Stop()
					for {
						select {
						case <-gctx.Done():
							return
						case nextRate := <-rateChanged:
							if nextRate > 0 && nextRate != curRate {
								curRate = nextRate
								ticker.Reset(time.Duration(curRate) * time.Millisecond)
							}
						case <-ticker.C:
							if c.State().normalized().Paused {
								continue
							}
							if err := c.Self(gctx, "tick", struct{}{}); err != nil {
								return
							}
						}
					}
				})
			}
			return st, nil
		}),
		page.WithParams(func(ctx context.Context, c *page.Context[dashboardState], p live.Params) error {
			prevRate := c.State().normalized().RateMs
			c.Update(func(s *dashboardState) {
				s.Tab = p.String("tab")
				s.Query = p.String("q")
				s.EngineFilter = p.String("engine")
				s.CatFilter = p.String("cat")
				s.LevelFilter = p.String("level")
				s.GroupID = p.String("group")
				if r := p.Int("rate"); r > 0 {
					s.RateMs = r
				}
				*s = s.normalized()
			})
			if nextRate := c.State().RateMs; nextRate != prevRate {
				notifyRate(nextRate)
			}
			return syncDrawer(ctx, c)
		}),
		page.WithSelf("tick", func(ctx context.Context, c *page.Context[dashboardState], _ any) error {
			if c.State().Drawer != nil && c.State().Tab == tabGoroutines {
				_ = syncDrawer(ctx, c)
			}
			return nil
		}),
		page.WithSelf("close-drawer", func(_ context.Context, c *page.Context[dashboardState], _ any) error {
			if c.State().Drawer != nil {
				_ = c.UnmountID(drawerComponentID)
			}
			c.Update(func(s *dashboardState) {
				s.Drawer = nil
				s.GroupID = ""
			})
			if sock := c.Socket(); sock != nil {
				sock.PatchURL(c.State().toValues())
			}
			return nil
		}),
		page.WithBroadcastPayload(noticeTopic, func(_ context.Context, c *page.Context[dashboardState], n noticePayload) error {
			if sock := c.Socket(); sock != nil && sock.Connected() {
				_ = sock.Send("toast", n)
			}
			return nil
		}),
		page.WithEvent("toggle-pause", func(_ context.Context, c *page.Context[dashboardState], _ live.Params) error {
			c.Update(func(s *dashboardState) {
				s.Paused = !s.Paused
			})
			return nil
		}),
		page.WithEvent("filter", func(ctx context.Context, c *page.Context[dashboardState], p live.Params) error {
			prevRate := c.State().normalized().RateMs
			c.Update(func(s *dashboardState) {
				if q, ok := p["q"]; ok {
					s.Query = fmt.Sprint(q)
				}
				if eng, ok := p["engine"]; ok {
					s.EngineFilter = fmt.Sprint(eng)
				}
				if cat, ok := p["cat"]; ok {
					s.CatFilter = fmt.Sprint(cat)
				}
				if lvl, ok := p["level"]; ok {
					s.LevelFilter = fmt.Sprint(lvl)
				}
				if rateStr, ok := p["rate"]; ok {
					if ms, err := strconv.Atoi(fmt.Sprint(rateStr)); err == nil {
						s.RateMs = ms
					}
				}
				*s = s.normalized()
			})
			if nextRate := c.State().RateMs; nextRate != prevRate {
				notifyRate(nextRate)
			}
			if sock := c.Socket(); sock != nil && sock.Connected() {
				_ = sock.Send("replace-url", c.State().toValues().Encode())
			}
			return syncDrawer(ctx, c)
		}),
		page.WithEvent("trigger-gc", func(_ context.Context, c *page.Context[dashboardState], _ live.Params) error {
			if !d.allowActions {
				return nil
			}
			freed := d.sampler.TriggerGC()
			msg := fmt.Sprintf("GC completed (freed %s)", formatSignedBytes(freed))
			if freed < 0 {
				msg = fmt.Sprintf("GC completed (heap delta %s)", formatSignedBytes(freed))
			}
			_ = c.Broadcast(noticeTopic, noticePayload{Kind: "info", Message: msg})
			return nil
		}),
		page.WithEvent("disconnect-socket", func(_ context.Context, c *page.Context[dashboardState], p live.Params) error {
			if !d.allowActions {
				return nil
			}
			engName := p.String("engine")
			id := p.String("id")
			if engName == "" || id == "" {
				return nil
			}
			selfSock := c.Socket()
			if selfSock != nil && engName == selfEngineName && id == string(selfSock.ID()) {
				_ = selfSock.Send("toast", noticePayload{
					Kind:    "warn",
					Message: "Refusing to disconnect your own observer socket.",
				})
				return nil
			}
			eng, ok := d.findEngine(engName)
			if !ok {
				return nil
			}
			target, err := eng.GetSocket(live.SocketID(id))
			if err != nil {
				if selfSock != nil {
					_ = selfSock.Send("toast", noticePayload{
						Kind:    "warn",
						Message: fmt.Sprintf("Socket %s is already disconnected.", id),
					})
				}
				return nil
			}
			// Run DisconnectSocket asynchronously so a slow target handler never blocks the observer actor.
			go eng.DisconnectSocket(target)
			_ = c.Broadcast(noticeTopic, noticePayload{
				Kind:    "warn",
				Message: fmt.Sprintf("Disconnected socket %s on %s", id, engName),
			})
			return nil
		}),
		page.WithEvent("clear-logs", func(_ context.Context, c *page.Context[dashboardState], _ live.Params) error {
			if !d.allowActions || d.logs == nil {
				return nil
			}
			d.logs.Clear()
			_ = c.Broadcast(noticeTopic, noticePayload{Kind: "info", Message: "Cleared log buffer"})
			return nil
		}),
		page.WithEvent("clear-traffic", func(_ context.Context, c *page.Context[dashboardState], _ live.Params) error {
			if !d.allowActions || d.traffic == nil {
				return nil
			}
			d.traffic.Clear()
			_ = c.Broadcast(noticeTopic, noticePayload{Kind: "info", Message: "Cleared HTTP traffic stats"})
			return nil
		}),
		page.WithRender(func(w io.Writer, rc page.RenderContext[dashboardState]) error {
			vd, err := d.buildViewData(rc)
			if err != nil {
				return err
			}
			return observerTmpl.Execute(w, vd)
		}),
	)
}

func newStackDrawerWithRefresh(group GoroutineGroup) (*page.Component[stackDrawerState], error) {
	return page.New[stackDrawerState](
		drawerComponentID,
		page.WithState(stackDrawerState{Group: group}),
		page.WithTemplate[stackDrawerState](drawerTmpl),
		page.WithEvent("close", func(ctx context.Context, c *page.Context[stackDrawerState], _ live.Params) error {
			return c.NotifyParent(ctx, "close-drawer", nil)
		}),
		page.WithSelfPayload("refresh", func(_ context.Context, c *page.Context[stackDrawerState], g GoroutineGroup) error {
			c.Set(stackDrawerState{Group: g})
			return nil
		}),
	)
}

func (d *Dashboard) buildViewData(rc page.RenderContext[dashboardState]) (viewData, error) {
	st := rc.State.normalized()
	latest := d.sampler.Latest()
	hist := d.sampler.History()

	var selfID string
	if rc.Socket != nil {
		selfID = string(rc.Socket.ID())
	}

	var otherSys uint64
	if used := latest.HeapInuse + latest.HeapIdle + latest.StackInuse; latest.Sys > used {
		otherSys = latest.Sys - used
	}

	vd := viewData{
		Title:              d.title,
		ScriptPath:         d.scriptPath,
		NavLinks:           d.navLinks,
		AllowActions:       d.allowActions,
		State:              st,
		SelfSocketID:       selfID,
		Uptime:             d.sampler.Uptime(),
		Latest:             latest,
		OtherSys:           otherSys,
		OverviewURL:        st.tabURL(tabOverview),
		SocketsURL:         st.tabURL(tabSockets),
		GoroutinesURL:      st.tabURL(tabGoroutines),
		LogsURL:            st.tabURL(tabLogs),
		SystemURL:          st.tabURL(tabSystem),
		HeapSeries:         make([]float64, len(hist)),
		GoroutineSeries:    make([]float64, len(hist)),
		GCPauseSeries:      make([]float64, len(hist)),
		RPSSeries:          make([]float64, len(hist)),
		HasLogs:            d.logs != nil,
		HasTraffic:         d.traffic != nil,
		EvTogglePause:      rc.Event("toggle-pause"),
		EvFilter:           rc.Event("filter"),
		EvTriggerGC:        rc.Event("trigger-gc"),
		EvDisconnectSocket: rc.Event("disconnect-socket"),
		EvClearLogs:        rc.Event("clear-logs"),
		EvClearTraffic:     rc.Event("clear-traffic"),
	}
	for i, pt := range hist {
		vd.HeapSeries[i] = float64(pt.HeapAlloc)
		vd.GoroutineSeries[i] = float64(pt.NumGoroutine)
		vd.GCPauseSeries[i] = float64(pt.LastGCPauseNs) / 1e6
		vd.RPSSeries[i] = pt.ReqPerSec
	}

	q := strings.ToLower(strings.TrimSpace(st.Query))
	now := time.Now()
	vd.EngineNames = make([]string, len(d.engines))
	vd.EngineSummaries = make([]engineSummary, len(d.engines))
	for i, entry := range d.engines {
		snap := entry.engine.Snapshot()
		vd.EngineNames[i] = entry.name
		vd.EngineSummaries[i] = engineSummary{
			Name:             entry.name,
			ActiveSockets:    snap.ActiveSockets,
			TotalConnections: snap.TotalConnections,
			TotalDisconnects: snap.TotalDisconnects,
			TotalEvents:      snap.TotalEvents,
			TotalSelfEvents:  snap.TotalSelfEvents,
			TotalRenders:     snap.TotalRenders,
			TotalBroadcasts:  snap.TotalBroadcasts,
			TotalOverflows:   snap.TotalOverflows,
		}
		vd.TotalActive += snap.ActiveSockets
		vd.TotalEvents += snap.TotalEvents
		vd.TotalRenders += snap.TotalRenders
		vd.TotalBroadcasts += snap.TotalBroadcasts
		vd.TotalOverflows += snap.TotalOverflows

		if st.Tab == tabSockets && (st.EngineFilter == "" || st.EngineFilter == entry.name) {
			for _, s := range snap.Sockets {
				if q != "" &&
					!strings.Contains(strings.ToLower(string(s.ID)), q) &&
					!strings.Contains(strings.ToLower(entry.name), q) {
					continue
				}
				vd.SocketMatched++
				if len(vd.SocketRows) >= maxSocketRows {
					continue
				}
				mbPct := 0
				if s.MailboxLimit > 0 {
					mbPct = min(100, (s.MailboxLen*100)/s.MailboxLimit)
				}
				vd.SocketRows = append(vd.SocketRows, socketRow{
					Engine:       entry.name,
					ID:           string(s.ID),
					IsSelf:       entry.name == selfEngineName && string(s.ID) == selfID,
					Connected:    s.Connected,
					Busy:         s.Busy,
					Uptime:       formatUptime(now.Sub(s.ConnectedAt)),
					MailboxLen:   s.MailboxLen,
					MailboxLimit: s.MailboxLimit,
					MailboxPct:   mbPct,
					Outgoing:     s.OutgoingBuffered,
					BacklogLen:   s.BacklogLen,
					BacklogBytes: uint64(max(0, s.BacklogBytes)),
					Events:       s.EventsHandled,
					SelfEvents:   s.SelfHandled,
					Renders:      s.Renders,
					MessagesSent: s.MessagesSent,
					LastRender:   s.LastRender,
				})
			}
		}
	}
	vd.SocketOmitted = vd.SocketMatched - len(vd.SocketRows)

	if st.Tab == tabGoroutines {
		groups, total := CollectGoroutines()
		vd.TotalGoroutines = total
		for _, g := range groups {
			if st.CatFilter != "" && g.Category != st.CatFilter {
				continue
			}
			if q != "" &&
				!strings.Contains(strings.ToLower(g.TopFunc), q) &&
				!strings.Contains(strings.ToLower(g.TopFile), q) &&
				!strings.Contains(strings.ToLower(g.ID), q) {
				continue
			}
			vd.GoroutineGroups = append(vd.GoroutineGroups, g)
		}
		if st.Drawer != nil {
			html, err := rc.Render(st.Drawer)
			if err != nil {
				return viewData{}, fmt.Errorf("render stack drawer: %w", err)
			}
			vd.DrawerHTML = html
		}
	}

	if st.Tab == tabLogs {
		if d.logs != nil {
			vd.LogTotal = d.logs.Total()
			vd.Logs = d.logs.Entries(parseLogLevel(st.LevelFilter), st.Query, 150)
		}
		if d.traffic != nil {
			ts := d.traffic.Snapshot()
			if q != "" {
				var filtered []RequestEntry
				for _, r := range ts.Recent {
					if strings.Contains(strings.ToLower(r.Path), q) ||
						strings.Contains(strings.ToLower(r.Method), q) ||
						strings.Contains(strconv.Itoa(r.Status), q) {
						filtered = append(filtered, r)
					}
				}
				ts.Recent = filtered
			}
			if len(ts.Recent) > 80 {
				ts.Recent = ts.Recent[:80]
			}
			vd.Traffic = ts
		}
	}

	if st.Tab == tabSystem {
		bi := d.sampler.BuildInfo()
		vd.Build = bi
		if q == "" {
			vd.Deps = bi.Deps
			vd.Settings = bi.Settings
		} else {
			for _, dep := range bi.Deps {
				if strings.Contains(strings.ToLower(dep.Path), q) ||
					strings.Contains(strings.ToLower(dep.Version), q) {
					vd.Deps = append(vd.Deps, dep)
				}
			}
			for _, setting := range bi.Settings {
				if strings.Contains(strings.ToLower(setting.Key), q) ||
					strings.Contains(strings.ToLower(setting.Value), q) {
					vd.Settings = append(vd.Settings, setting)
				}
			}
		}
		slices.SortFunc(vd.Deps, func(a, b ModuleDep) int {
			return strings.Compare(a.Path, b.Path)
		})
	}

	return vd, nil
}

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "error":
		return slog.LevelError
	case "warn":
		return slog.LevelWarn
	case "info":
		return slog.LevelInfo
	default:
		return slog.LevelDebug
	}
}

func logLevelClass(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "lvl-error"
	case l >= slog.LevelWarn:
		return "lvl-warn"
	case l >= slog.LevelInfo:
		return "lvl-info"
	default:
		return "lvl-debug"
	}
}

func statusCodeClass(code int) string {
	switch {
	case code >= 500:
		return "st-5xx"
	case code >= 400:
		return "st-4xx"
	case code >= 300:
		return "st-3xx"
	default:
		return "st-2xx"
	}
}
