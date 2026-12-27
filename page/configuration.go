package page

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/jfyne/live"
)

// RootConstructor builds the root component for a socket.
type RootConstructor func(ctx context.Context, s *live.Socket) (AnyComponent, error)

// WithRoot configures a live.Handler to mount, render, dispatch events/self/
// broadcast/params, and tear down a per-socket page component tree.
//
// Because component handlers are declarative and dispatched via live.Handler's
// fallback hooks, dynamic component IDs never grow Handler maps and WithParams
// runs on initial HTTP GET as well as WebSocket connect and live-patch updates.
func WithRoot(construct RootConstructor) live.HandlerConfig {
	return func(h *live.Handler) error {
		if construct == nil {
			return errors.New("root constructor cannot be nil")
		}
		var pages sync.Map
		h.MountHandler = func(ctx context.Context, s *live.Socket) (any, error) {
			root, err := construct(ctx, s)
			if err != nil {
				return nil, fmt.Errorf("failed to construct root component: %w", err)
			}
			if root == nil {
				return nil, errors.New("root constructor returned nil component")
			}
			p := newPage(ctx, s)
			if s != nil && s.Connected() {
				s.Assign(p)
				pages.Store(s, p)
			}
			if err := p.mountComponent("", root); err != nil {
				_ = p.Unmount()
				if s != nil && s.Connected() {
					pages.Delete(s)
					s.Assign(nil)
				}
				return nil, fmt.Errorf("failed to mount root component: %w", err)
			}
			return p, nil
		}
		h.RenderHandler = func(_ context.Context, rc *live.RenderContext) (io.Reader, error) {
			p, ok := rc.Assigns.(*Page)
			if !ok || p == nil {
				return nil, errors.New("root render data is not a page")
			}
			var buf bytes.Buffer
			if err := p.render(&buf, rc); err != nil {
				return nil, err
			}
			return &buf, nil
		}
		h.HandleFallbackEvent(func(ctx context.Context, s *live.Socket, event string, params live.Params) (any, error) {
			p, ok := s.Assigns().(*Page)
			if !ok || p == nil {
				return s.Assigns(), live.ErrNoEventHandler
			}
			err := p.dispatchEvent(ctx, event, params)
			return s.Assigns(), err
		})
		h.HandleFallbackSelf(func(ctx context.Context, s *live.Socket, event string, data any) (any, error) {
			p, ok := s.Assigns().(*Page)
			if !ok || p == nil {
				return s.Assigns(), live.ErrNoEventHandler
			}
			err := p.dispatchSelf(ctx, event, data)
			return s.Assigns(), err
		})
		h.HandleParams(func(ctx context.Context, s *live.Socket, params live.Params) (any, error) {
			p, ok := s.Assigns().(*Page)
			if !ok || p == nil {
				return s.Assigns(), nil
			}
			err := p.dispatchParams(ctx, params)
			return s.Assigns(), err
		})
		h.HandleUnmount(func(s *live.Socket) error {
			if s == nil {
				return nil
			}
			if v, ok := pages.LoadAndDelete(s); ok {
				if p, ok := v.(*Page); ok && p != nil {
					return p.Unmount()
				}
			}
			p, ok := s.Assigns().(*Page)
			if !ok || p == nil || p.socket != s {
				return nil
			}
			return p.Unmount()
		})
		return nil
	}
}
