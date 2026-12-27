package page

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/jfyne/live"
)

// Page owns the mounted component tree for a single socket.
// It is stored in socket.Assigns(), so cleanup happens automatically on
// disconnect or HTTP state TTL expiration with no global registry.
type Page struct {
	socket     *live.Socket
	ctx        context.Context
	cancel     context.CancelFunc
	root       AnyComponent
	components map[string]AnyComponent
	parents    map[string]string
	children   map[string][]string
	order      []string
	unmounted  bool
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
	}
}

func (p *Page) mountComponent(parentID string, comp AnyComponent) error {
	if comp == nil {
		return errors.New("component cannot be nil")
	}
	id := comp.ID()
	if id == "" || strings.Contains(id, eventSeparator) {
		return fmt.Errorf("%w: %q", ErrInvalidComponentID, id)
	}
	if p.unmounted {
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
		_ = p.unmountComponent(id, true)
		return err
	}
	return nil
}

func (p *Page) unmountComponent(id string, skipSelfUnmount bool) error {
	comp, ok := p.components[id]
	if !ok {
		return nil
	}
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
		if err := comp.unmount(); err != nil {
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
	var err error
	if p.root != nil {
		err = p.unmountComponent(p.root.ID(), false)
	}
	p.cancel()
	return err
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
	if compID, eventName, ok := strings.Cut(rawEvent, eventSeparator); ok {
		if comp, exists := p.components[compID]; exists {
			return comp.dispatchSelf(ctx, eventName, data)
		}
	}
	var matched bool
	var errs []error
	for _, id := range slices.Clone(p.order) {
		comp, ok := p.components[id]
		if !ok || !comp.hasBroadcast(rawEvent) {
			continue
		}
		matched = true
		if err := comp.dispatchBroadcast(ctx, rawEvent, data); err != nil {
			errs = append(errs, err)
		}
	}
	if !matched {
		return fmt.Errorf("no self or broadcast handler for %q: %w", rawEvent, live.ErrNoEventHandler)
	}
	return errors.Join(errs...)
}

func (p *Page) dispatchParams(ctx context.Context, params live.Params) error {
	var errs []error
	for _, id := range slices.Clone(p.order) {
		comp, ok := p.components[id]
		if !ok || !comp.hasParams() {
			continue
		}
		if err := comp.dispatchParams(ctx, params); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (p *Page) sendTo(ctx context.Context, targetID, event string, data any) error {
	comp, ok := p.components[targetID]
	if !ok {
		return fmt.Errorf("target component %q: %w", targetID, ErrComponentNotMounted)
	}
	return comp.dispatchSelf(ctx, event, data)
}

func (p *Page) render(w io.Writer, rc *live.RenderContext) error {
	if p == nil || p.root == nil {
		return live.ErrNoRenderer
	}
	return p.root.render(w, rc)
}
