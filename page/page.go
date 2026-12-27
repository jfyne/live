package page

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/jfyne/live"
)

type pendingGoTask struct {
	comp AnyComponent
	ctx  context.Context
	fn   func(context.Context)
}

// Page owns the mounted component tree for a single socket.
// It requires an in-memory live.SocketStateStore.
//
// WithUnmount runs on WebSocket disconnect and dynamic Context.Unmount /
// UnmountID calls, not on HTTP GET renders (matching live.Handler.UnmountHandler).
// Acquire long-lived resources only when c.Connected() is true.
type Page struct {
	socket        *live.Socket
	ctx           context.Context
	cancel        context.CancelFunc
	root          AnyComponent
	components    map[string]AnyComponent
	parents       map[string]string
	children      map[string][]string
	unmounting    map[string]bool
	order         []string
	lastParams    live.Params
	hasLastParams bool
	inParamsPass  bool
	paramsSeen    map[string]bool
	goMu          sync.Mutex
	mountDepth    int
	pendingGo     []pendingGoTask
	unmounted     bool
}

func newPage(ctx context.Context, s *live.Socket) *Page {
	pageCtx, cancel := context.WithCancel(ctx)
	return &Page{
		socket:     s,
		ctx:        pageCtx,
		cancel:     cancel,
		components: map[string]AnyComponent{},
		parents:    map[string]string{},
		children:   map[string][]string{},
		unmounting: map[string]bool{},
	}
}

func (p *Page) deferGo(comp AnyComponent, ctx context.Context, fn func(context.Context)) bool {
	p.goMu.Lock()
	defer p.goMu.Unlock()
	if p.mountDepth <= 0 {
		return false
	}
	p.pendingGo = append(p.pendingGo, pendingGoTask{comp: comp, ctx: ctx, fn: fn})
	return true
}

func (p *Page) flushPendingGo() {
	p.goMu.Lock()
	tasks := p.pendingGo
	p.pendingGo = nil
	p.goMu.Unlock()
	if len(tasks) == 0 || p.socket == nil || !p.socket.Connected() || p.unmounted {
		return
	}
	for _, task := range tasks {
		if task.comp.isMounted() && task.ctx.Err() == nil {
			go task.fn(task.ctx)
		}
	}
}

func (p *Page) mountComponent(parentID string, comp AnyComponent) error {
	if comp == nil {
		return errors.New("component cannot be nil")
	}
	id := comp.ID()
	if !isValidComponentID(id) {
		return fmt.Errorf("%w: %q", ErrInvalidComponentID, id)
	}
	if p.unmounted || (parentID != "" && p.unmounting[parentID]) {
		return ErrComponentNotMounted
	}
	if comp.isMounted() {
		return fmt.Errorf("%w: %q", ErrComponentAlreadyMounted, id)
	}
	if _, exists := p.components[id]; exists {
		return fmt.Errorf("%w: %q", ErrDuplicateComponentID, id)
	}

	parentCtx := p.ctx
	if parentID != "" {
		parent, ok := p.components[parentID]
		if !ok {
			return fmt.Errorf("parent %q: %w", parentID, ErrComponentNotMounted)
		}
		parentCtx = parent.context()
	}

	p.goMu.Lock()
	p.mountDepth++
	p.goMu.Unlock()
	succeeded := false
	skipSelfUnmount := true
	defer func() {
		if !succeeded {
			_ = p.unmountComponent(id, skipSelfUnmount)
		}
		p.goMu.Lock()
		p.mountDepth--
		shouldFlush := p.mountDepth == 0
		discardAll := shouldFlush && !succeeded && parentID == ""
		if discardAll {
			p.pendingGo = nil
		}
		p.goMu.Unlock()
		if shouldFlush && !discardAll {
			p.flushPendingGo()
		}
	}()

	childCtx, cancel := context.WithCancel(parentCtx)
	p.components[id] = comp
	if parentID == "" {
		p.root = comp
	} else {
		p.parents[id] = parentID
		p.children[parentID] = append(p.children[parentID], id)
	}
	p.order = append(p.order, id)

	if err := comp.mount(childCtx, p, parentID, cancel); err != nil {
		return err
	}
	skipSelfUnmount = false
	if p.hasLastParams && !p.inParamsPass && comp.hasParams() {
		if err := comp.dispatchParams(childCtx, p.lastParams); err != nil {
			return err
		}
	}
	succeeded = true
	return nil
}

func (p *Page) unmountExact(child AnyComponent) error {
	if child == nil {
		return nil
	}
	id := child.ID()
	cur, ok := p.components[id]
	if !ok || cur != child {
		return nil
	}
	return p.unmountComponent(id, false)
}

func runUnmountHook(comp AnyComponent) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("component unmount panic", "component", comp.ID(), "panic", rec, "stack", string(debug.Stack()))
			err = fmt.Errorf("component %q unmount panic: %v", comp.ID(), rec)
		}
	}()
	return comp.unmount()
}

func (p *Page) unmountComponent(id string, skipSelfUnmount bool) error {
	if p.unmounting[id] {
		return nil
	}
	comp, ok := p.components[id]
	if !ok {
		return nil
	}
	p.unmounting[id] = true
	defer delete(p.unmounting, id)
	var errs []error
	// Tear down children in reverse mount order before the parent.
	kids := slices.Clone(p.children[id])
	for _, kid := range slices.Backward(kids) {
		if err := p.unmountComponent(kid, false); err != nil {
			errs = append(errs, err)
		}
	}

	comp.cancelContext()
	if !skipSelfUnmount {
		if err := runUnmountHook(comp); err != nil {
			errs = append(errs, err)
		}
	}
	comp.markUnmounted()

	delete(p.children, id)
	if parentID, hasParent := p.parents[id]; hasParent {
		delete(p.parents, id)
		p.children[parentID] = slices.DeleteFunc(p.children[parentID], func(cid string) bool {
			return cid == id
		})
		if len(p.children[parentID]) == 0 {
			delete(p.children, parentID)
		}
	}
	delete(p.components, id)
	delete(p.paramsSeen, id)
	p.order = slices.DeleteFunc(p.order, func(cid string) bool {
		return cid == id
	})
	if p.root == comp {
		p.root = nil
	}
	return errors.Join(errs...)
}

// Unmount tears down the entire component tree in reverse mount order and
// cancels the page context. It is safe to call more than once.
func (p *Page) Unmount() error {
	if p == nil || p.unmounted {
		return nil
	}
	p.unmounted = true
	defer p.cancel()
	if p.root != nil {
		return p.unmountComponent(p.root.ID(), false)
	}
	return nil
}

func (p *Page) dispatchEvent(ctx context.Context, rawEvent string, params live.Params) error {
	compID, eventName, ok := strings.Cut(rawEvent, eventSeparator)
	if !ok {
		return fmt.Errorf("no event handler for %q: %w", rawEvent, live.ErrNoEventHandler)
	}
	comp, exists := p.components[compID]
	if !exists {
		return fmt.Errorf("no component %q for event %q: %w", compID, rawEvent, live.ErrNoEventHandler)
	}
	return comp.dispatchEvent(ctx, eventName, params)
}

func (p *Page) dispatchSelf(ctx context.Context, rawEvent string, data any) error {
	var matchedComp AnyComponent
	var matchedEvent string
	if compID, eventName, ok := strings.Cut(rawEvent, eventSeparator); ok {
		if comp, exists := p.components[compID]; exists {
			if comp.hasSelf(eventName) {
				return comp.dispatchSelf(ctx, eventName, data)
			}
			matchedComp = comp
			matchedEvent = eventName
		}
	}
	var errs []error
	matchedBroadcast := false
	for _, id := range slices.Clone(p.order) {
		comp, ok := p.components[id]
		if !ok || !comp.hasBroadcast(rawEvent) {
			continue
		}
		matchedBroadcast = true
		if err := comp.dispatchBroadcast(ctx, rawEvent, data); err != nil {
			errs = append(errs, err)
		}
	}
	if !matchedBroadcast && matchedComp != nil {
		return fmt.Errorf("component %q missing self handler for %q: %w", matchedComp.ID(), matchedEvent, ErrNoSelfHandler)
	}
	return errors.Join(errs...)
}

func (p *Page) dispatchParams(ctx context.Context, params live.Params) error {
	p.lastParams = params
	p.hasLastParams = true
	p.inParamsPass = true
	p.paramsSeen = map[string]bool{}
	defer func() {
		p.inParamsPass = false
		p.paramsSeen = nil
	}()

	var errs []error
	for {
		progressed := false
		for _, id := range slices.Clone(p.order) {
			if p.paramsSeen[id] {
				continue
			}
			p.paramsSeen[id] = true
			progressed = true
			comp, ok := p.components[id]
			if !ok || !comp.hasParams() {
				continue
			}
			if err := comp.dispatchParams(ctx, params); err != nil {
				errs = append(errs, err)
			}
		}
		if !progressed {
			break
		}
	}
	return errors.Join(errs...)
}

func (p *Page) sendTo(ctx context.Context, targetID, event string, data any) error {
	comp, ok := p.components[targetID]
	if !ok {
		return fmt.Errorf("target component %q: %w", targetID, ErrComponentNotMounted)
	}
	return comp.dispatchSelf(live.WithoutRawSelfData(ctx), event, data)
}

func (p *Page) sendExact(ctx context.Context, target AnyComponent, event string, data any) error {
	if target == nil {
		return ErrComponentNotMounted
	}
	id := target.ID()
	cur, ok := p.components[id]
	if !ok || cur != target {
		return fmt.Errorf("target component %q: %w", id, ErrComponentNotMounted)
	}
	return cur.dispatchSelf(live.WithoutRawSelfData(ctx), event, data)
}

func (p *Page) render(w io.Writer, rc *live.RenderContext) error {
	if p == nil || p.root == nil {
		return live.ErrNoRenderer
	}
	return p.root.render(w, rc)
}
