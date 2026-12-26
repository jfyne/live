package page

import (
	"context"
	"runtime"
	"sync"
	"weak"

	"github.com/jfyne/live"
)

type handlerRegistry struct {
	mu        sync.RWMutex
	events    map[string]map[live.SocketID]live.EventHandler
	selfs     map[string]map[live.SocketID]live.SelfHandler
	params    map[live.SocketID]map[string]live.EventHandler
	paramIDs  map[live.SocketID][]string
	hasParams bool
}

var (
	registriesMu sync.Mutex
	registries   = map[weak.Pointer[live.Handler]]*handlerRegistry{}
)

func getRegistry(h *live.Handler) *handlerRegistry {
	wp := weak.Make(h)
	registriesMu.Lock()
	defer registriesMu.Unlock()
	if reg, ok := registries[wp]; ok {
		return reg
	}
	reg := &handlerRegistry{
		events:   map[string]map[live.SocketID]live.EventHandler{},
		selfs:    map[string]map[live.SocketID]live.SelfHandler{},
		params:   map[live.SocketID]map[string]live.EventHandler{},
		paramIDs: map[live.SocketID][]string{},
	}
	registries[wp] = reg
	runtime.AddCleanup(h, func(k weak.Pointer[live.Handler]) {
		registriesMu.Lock()
		delete(registries, k)
		registriesMu.Unlock()
	}, wp)
	return reg
}

func socketID(s *live.Socket) live.SocketID {
	if s == nil {
		return ""
	}
	return s.ID()
}

func socketAssigns(s *live.Socket) any {
	if s == nil {
		return nil
	}
	return s.Assigns()
}

func registerEvent(h *live.Handler, s *live.Socket, eventName string, handler live.EventHandler) {
	reg := getRegistry(h)
	id := socketID(s)

	reg.mu.Lock()
	_, installed := reg.events[eventName]
	if !installed {
		reg.events[eventName] = map[live.SocketID]live.EventHandler{}
	}
	reg.events[eventName][id] = handler
	reg.mu.Unlock()

	if installed {
		return
	}
	h.HandleEvent(eventName, func(ctx context.Context, sock *live.Socket, p live.Params) (any, error) {
		sid := socketID(sock)
		reg.mu.RLock()
		bySock := reg.events[eventName]
		fn, ok := bySock[sid]
		if !ok && sid != "" {
			fn, ok = bySock[""]
		}
		reg.mu.RUnlock()
		if !ok {
			return socketAssigns(sock), live.ErrNoEventHandler
		}
		return fn(ctx, sock, p)
	})
}

func registerSelf(h *live.Handler, s *live.Socket, eventName string, handler live.SelfHandler) {
	reg := getRegistry(h)
	id := socketID(s)

	reg.mu.Lock()
	_, installed := reg.selfs[eventName]
	if !installed {
		reg.selfs[eventName] = map[live.SocketID]live.SelfHandler{}
	}
	reg.selfs[eventName][id] = handler
	reg.mu.Unlock()

	if installed {
		return
	}
	h.HandleSelf(eventName, func(ctx context.Context, sock *live.Socket, d any) (any, error) {
		sid := socketID(sock)
		reg.mu.RLock()
		bySock := reg.selfs[eventName]
		fn, ok := bySock[sid]
		if !ok && sid != "" {
			fn, ok = bySock[""]
		}
		reg.mu.RUnlock()
		if !ok {
			return socketAssigns(sock), live.ErrNoEventHandler
		}
		return fn(ctx, sock, d)
	})
}

func registerParams(h *live.Handler, s *live.Socket, compID string, handler live.EventHandler) {
	reg := getRegistry(h)
	id := socketID(s)

	reg.mu.Lock()
	if reg.params[id] == nil {
		reg.params[id] = map[string]live.EventHandler{}
	}
	if _, exists := reg.params[id][compID]; !exists {
		reg.paramIDs[id] = append(reg.paramIDs[id], compID)
	}
	reg.params[id][compID] = handler
	install := !reg.hasParams
	reg.hasParams = true
	reg.mu.Unlock()

	if !install {
		return
	}
	h.HandleParams(func(ctx context.Context, sock *live.Socket, p live.Params) (any, error) {
		sid := socketID(sock)
		reg.mu.RLock()
		var fns []live.EventHandler
		if byComp := reg.params[sid]; len(byComp) > 0 {
			for _, cid := range reg.paramIDs[sid] {
				if fn, ok := byComp[cid]; ok {
					fns = append(fns, fn)
				}
			}
		} else if sid != "" {
			if byComp := reg.params[""]; len(byComp) > 0 {
				for _, cid := range reg.paramIDs[""] {
					if fn, ok := byComp[cid]; ok {
						fns = append(fns, fn)
					}
				}
			}
		}
		reg.mu.RUnlock()
		assigns := socketAssigns(sock)
		for _, fn := range fns {
			var err error
			assigns, err = fn(ctx, sock, p)
			if err != nil {
				return assigns, err
			}
		}
		return assigns, nil
	})
}

func unregisterSocket(h *live.Handler, id live.SocketID) {
	wp := weak.Make(h)
	registriesMu.Lock()
	reg, ok := registries[wp]
	registriesMu.Unlock()
	if !ok {
		return
	}
	reg.mu.Lock()
	for name, bySock := range reg.events {
		delete(bySock, id)
		if len(bySock) == 0 {
			delete(reg.events, name)
		}
	}
	for name, bySock := range reg.selfs {
		delete(bySock, id)
		if len(bySock) == 0 {
			delete(reg.selfs, name)
		}
	}
	delete(reg.params, id)
	delete(reg.paramIDs, id)
	reg.mu.Unlock()
}
