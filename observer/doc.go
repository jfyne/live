// Package observer provides a drop-in, real-time runtime and socket observer
// dashboard built with github.com/jfyne/live and github.com/jfyne/live/page.
//
// It inspects Go runtime memory and GC statistics, grouped goroutine stack
// traces, structured slog output, HTTP request traffic, and live Engine /
// Socket actor mailboxes using zero external dependencies.
//
// # Security
//
// Observer exposes sensitive operational data including goroutine stack traces,
// logs, module versions, and active socket IDs, and by default enables mutating
// actions such as triggering GC and disconnecting sockets. Protect the mounted
// handler behind authentication middleware or bind it to an internal interface
// in production. Pass WithActions(false) for read-only access.
//
// # Quick Start
//
//	logs := observer.NewLogBuffer(500)
//	slog.SetDefault(slog.New(logs.Wrap(slog.NewTextHandler(os.Stderr, nil))))
//	traffic := observer.NewTrafficTracker(200)
//
//	dash, err := observer.New(
//		ctx,
//		observer.WithEngine("app", appEngine),
//		observer.WithLogBuffer(logs),
//		observer.WithTrafficTracker(traffic),
//		observer.WithScriptPath("/debug/live/live.js"),
//	)
//	if err != nil {
//		return err
//	}
//	mux := http.NewServeMux()
//	mux.Handle("/", appEngine)
//	mux.Handle("/debug/live/", dash)
//	http.ListenAndServe(":8080", traffic.Middleware(mux))
package observer
