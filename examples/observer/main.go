package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jfyne/live"
	"github.com/jfyne/live/observer"
)

//go:embed playground.html
var playgroundHTML string

var playgroundTmpl = template.Must(template.New("playground").Parse(playgroundHTML))

const (
	maxRetainedChunks = 4 // 4 * 16 MiB = 64 MiB cap
	chunkBytes        = 16 << 20
)

type playgroundState struct {
	Count         int
	Pings         int
	ActiveWorkers int
	RetainedMB    int
	LastAction    string
}

type broadcastPing struct {
	From string
	At   string
}

type workload struct {
	mu      sync.Mutex
	chunks  [][]byte
	workers atomic.Int64
	pings   atomic.Int64
}

func (w *workload) allocChunk() int {
	buf := make([]byte, chunkBytes)
	// Touch each page so the heap retains real mapped memory until released + GC.
	for i := 0; i < len(buf); i += 4096 {
		buf[i] = byte(i)
	}
	w.mu.Lock()
	if len(w.chunks) < maxRetainedChunks {
		w.chunks = append(w.chunks, buf)
	}
	mb := len(w.chunks) * (chunkBytes >> 20)
	w.mu.Unlock()
	return mb
}

func (w *workload) releaseAll() {
	w.mu.Lock()
	w.chunks = nil
	w.mu.Unlock()
}

func (w *workload) retainedMB() int {
	w.mu.Lock()
	mb := len(w.chunks) * (chunkBytes >> 20)
	w.mu.Unlock()
	return mb
}

func newApp(ctx context.Context, baseURL func() string) (http.Handler, *observer.Dashboard, *live.Engine, *observer.LogBuffer, *observer.TrafficTracker, error) {
	logs := observer.NewLogBuffer(500)
	traffic := observer.NewTrafficTracker(200)
	wl := &workload{}

	v, err := live.NewView[playgroundState](
		live.WithViewTemplate[playgroundState](playgroundTmpl),
		live.WithViewMount(func(_ context.Context, s *live.SocketOf[playgroundState]) error {
			if !s.HasState() {
				s.Set(playgroundState{
					Pings:      int(wl.pings.Load()),
					RetainedMB: wl.retainedMB(),
					LastAction: "Ready — open Observer in another tab to watch live",
				})
			}
			return nil
		}),
	)
	if err != nil {
		return nil, nil, nil, nil, nil, fmt.Errorf("create playground view: %w", err)
	}

	syncStats := func(s *live.SocketOf[playgroundState], msg string) {
		s.Update(func(st *playgroundState) {
			st.Pings = int(wl.pings.Load())
			st.ActiveWorkers = int(wl.workers.Load())
			st.RetainedMB = wl.retainedMB()
			if msg != "" {
				st.LastAction = msg
			}
		})
	}

	v.HandleEvent("inc", func(_ context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		s.Update(func(st *playgroundState) {
			st.Count++
			st.LastAction = "Incremented counter"
		})
		return nil
	})

	v.HandleEvent("dec", func(_ context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		s.Update(func(st *playgroundState) {
			st.Count--
			st.LastAction = "Decremented counter"
		})
		return nil
	})

	v.HandleEvent("ping", func(_ context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		wl.pings.Add(1)
		slog.Info("broadcast ping", "from", string(s.ID()))
		if err := s.Broadcast("ping", broadcastPing{
			From: string(s.ID()),
			At:   time.Now().Format("15:04:05"),
		}); err != nil {
			return err
		}
		syncStats(s, "Sent shared broadcast ping")
		return nil
	})

	live.HandleSelfPayload(v, "ping", func(_ context.Context, s *live.SocketOf[playgroundState], p broadcastPing) error {
		syncStats(s, fmt.Sprintf("Ping from %s at %s", p.From, p.At))
		return nil
	})

	v.HandleEvent("burst", func(evCtx context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		const n = 25
		for range n {
			if err := s.Self(evCtx, "burst-step", 1); err != nil {
				return err
			}
		}
		syncStats(s, fmt.Sprintf("Queued %d self events", n))
		return nil
	})

	live.HandleSelfPayload(v, "burst-step", func(_ context.Context, s *live.SocketOf[playgroundState], delta int) error {
		s.Update(func(st *playgroundState) {
			st.Count += delta
		})
		return nil
	})

	v.HandleEvent("slow", func(evCtx context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		timer := time.NewTimer(1500 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			syncStats(s, "Slow handler completed (1.5s)")
			return nil
		case <-evCtx.Done():
			return evCtx.Err()
		}
	})

	v.HandleEvent("alloc", func(_ context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		mb := wl.allocChunk()
		slog.Info("allocated heap chunk", "retained_mb", mb)
		syncStats(s, fmt.Sprintf("Retaining %d MiB (cap %d MiB)", mb, maxRetainedChunks*(chunkBytes>>20)))
		return nil
	})

	v.HandleEvent("release", func(_ context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		wl.releaseAll()
		slog.Info("released retained heap chunks")
		syncStats(s, "Released retained heap — click Trigger GC in Observer")
		return nil
	})

	v.HandleEvent("workers", func(_ context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		const count = 25
		slog.Info("spawning temporary workers", "count", count, "duration", "5s")
		for i := range count {
			wl.workers.Add(1)
			s.Go(func(gctx context.Context) {
				defer wl.workers.Add(-1)
				t := time.NewTimer(5 * time.Second)
				defer t.Stop()
				_ = i
				select {
				case <-t.C:
				case <-gctx.Done():
				}
			})
		}
		syncStats(s, fmt.Sprintf("Spawned %d workers (exit in 5s)", count))
		return nil
	})

	v.HandleEvent("logs", func(_ context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		id := string(s.ID())
		slog.Debug("cache lookup", "socket", id, "hit", true)
		slog.Info("order processed", "socket", id, "items", 3, "latency_ms", 14)
		slog.Warn("retrying upstream", "socket", id, "attempt", 2)
		slog.Error("payment webhook timeout", "socket", id, "status", 504)
		syncStats(s, "Emitted Debug/Info/Warn/Error slog entries")
		return nil
	})

	v.HandleEvent("traffic", func(_ context.Context, s *live.SocketOf[playgroundState], _ live.Params) error {
		url := baseURL()
		if url == "" {
			syncStats(s, "HTTP base URL unavailable")
			return nil
		}
		s.Go(func(gctx context.Context) {
			client := &http.Client{Timeout: 2 * time.Second}
			for i := range 12 {
				reqCtx, cancel := context.WithTimeout(gctx, time.Second)
				path := fmt.Sprintf("/api/work/%d", i%3)
				if i%4 == 3 {
					path = "/api/fail"
				}
				req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url+path, nil)
				if err == nil {
					resp, doErr := client.Do(req)
					if doErr == nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						resp.Body.Close()
					}
				}
				cancel()
			}
			_ = s.Self(gctx, "refresh", struct{}{})
		})
		syncStats(s, "Generating 12 HTTP requests (2xx + 5xx)")
		return nil
	})

	live.HandleSelfPayload(v, "refresh", func(_ context.Context, s *live.SocketOf[playgroundState], _ struct{}) error {
		syncStats(s, "Finished generating HTTP traffic")
		return nil
	})

	playgroundEngine := live.NewHttpHandler(ctx, v.Handler())
	dash, err := observer.New(
		ctx,
		observer.WithTitle("Live Observer"),
		observer.WithEngine("playground", playgroundEngine),
		observer.WithLogBuffer(logs),
		observer.WithTrafficTracker(traffic),
		observer.WithSampleInterval(500*time.Millisecond),
		observer.WithNavLink("Playground ↗", "/playground"),
	)
	if err != nil {
		return nil, nil, nil, nil, nil, fmt.Errorf("create observer: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/playground", playgroundEngine)
	mux.HandleFunc("/api/work/", func(w http.ResponseWriter, r *http.Request) {
		delay := time.Duration(5+rand.IntN(45)) * time.Millisecond
		select {
		case <-time.After(delay):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("/api/fail", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("simulated error"))
	})
	mux.Handle("/", dash)

	return traffic.Middleware(mux), dash, playgroundEngine, logs, traffic, nil
}

func run(ctx context.Context, addr string) error {
	var lnAddr atomic.Value
	lnAddr.Store("")

	handler, _, _, logs, _, err := newApp(ctx, func() string {
		s, _ := lnAddr.Load().(string)
		return s
	})
	if err != nil {
		return err
	}

	slog.SetDefault(slog.New(logs.Wrap(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))))

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	host := ln.Addr().String()
	if strings.HasPrefix(host, "[::]:") {
		host = "127.0.0.1:" + strings.TrimPrefix(host, "[::]:")
	}
	url := "http://" + host
	lnAddr.Store(url)

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	slog.Info("live observer ready", "observer", url+"/", "playground", url+"/playground")

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	addr := ":8080"
	if v := os.Getenv("ADDR"); v != "" {
		addr = v
	}
	if err := run(ctx, addr); err != nil {
		slog.Error("server error", "err", err)
		os.Exit(1)
	}
}
