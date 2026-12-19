package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"pombal/internal/core"
	"pombal/internal/service"
	"pombal/internal/store"
)

type Server struct {
	svc     *service.Service
	store   store.Store
	apiKey  string
	maxWait time.Duration
	log     *slog.Logger
}

func New(svc *service.Service, st store.Store, apiKey string, maxWait time.Duration, log *slog.Logger) *Server {
	if maxWait <= 0 {
		maxWait = 5 * time.Minute
	}
	return &Server{svc: svc, store: st, apiKey: apiKey, maxWait: maxWait, log: log}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.readyz)

	v1 := http.NewServeMux()
	v1.HandleFunc("GET /v1/providers", s.listProviders)
	v1.HandleFunc("POST /v1/inboxes", s.createInbox)
	v1.HandleFunc("GET /v1/inboxes/{id}", s.getInbox)
	v1.HandleFunc("DELETE /v1/inboxes/{id}", s.deleteInbox)
	v1.HandleFunc("GET /v1/inboxes/{id}/messages", s.listMessages)
	v1.HandleFunc("GET /v1/inboxes/{id}/messages/{mid}", s.getMessage)
	v1.HandleFunc("DELETE /v1/inboxes/{id}/messages/{mid}", s.deleteMessage)
	v1.HandleFunc("GET /v1/inboxes/{id}/wait", s.wait)
	v1.HandleFunc("GET /v1/inboxes/{id}/stream", s.stream)
	mux.Handle("/v1/", s.auth(v1))

	return s.recoverer(s.logRequests(mux))
}

// ---- middleware ---------------------------------------------------------------

func (s *Server) auth(next http.Handler) http.Handler {
	if s.apiKey == "" {
		return next
	}
	want := []byte(s.apiKey)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-API-Key")
		if got == "" {
			if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
				got = strings.TrimPrefix(h, "Bearer ")
			}
		}
		if subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid API key")
			return
		}
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			return
		}
		s.log.Info("http", "method", r.Method, "path", r.URL.Path, "status", rec.status, "dur_ms", time.Since(start).Milliseconds())
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.log.Error("panic", "value", fmt.Sprint(v), "path", r.URL.Path)
				writeError(w, http.StatusInternalServerError, "internal", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ---- handlers -------------------------------------------------------------------

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "not_ready", "store unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) listProviders(w http.ResponseWriter, r *http.Request) {
	check := r.URL.Query().Get("check") == "true"
	writeJSON(w, http.StatusOK, map[string]any{"providers": s.svc.Providers(r.Context(), check)})
}

func (s *Server) createInbox(w http.ResponseWriter, r *http.Request) {
	var req service.CreateRequest
	if r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body: "+err.Error())
			return
		}
	}
	in, err := s.svc.CreateInbox(r.Context(), req)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, in)
}

func (s *Server) getInbox(w http.ResponseWriter, r *http.Request) {
	in, err := s.svc.GetInbox(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, in)
}

func (s *Server) deleteInbox(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DeleteInbox(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	msgs, err := s.svc.ListMessages(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs, "count": len(msgs)})
}

func (s *Server) getMessage(w http.ResponseWriter, r *http.Request) {
	msg, err := s.svc.GetMessage(r.Context(), r.PathValue("id"), r.PathValue("mid"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	if err := s.svc.DeleteMessage(r.Context(), r.PathValue("id"), r.PathValue("mid")); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// wait long-polls until a matching message arrives.
// Query: timeout (Go duration, default 60s), from, subject, since (RFC3339), exclude (comma-separated ids).
func (s *Server) wait(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	timeout := 60 * time.Second
	if v := q.Get("timeout"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid timeout")
			return
		}
		timeout = d
	}
	if timeout > s.maxWait {
		timeout = s.maxWait
	}
	f := service.Filter{From: q.Get("from"), Subject: q.Get("subject"), Exclude: map[string]bool{}}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "since must be RFC3339")
			return
		}
		f.Since = t
	}
	for _, id := range strings.Split(q.Get("exclude"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			f.Exclude[id] = true
		}
	}
	if _, err := s.svc.GetInbox(r.Context(), r.PathValue("id")); err != nil {
		s.fail(w, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	msg, err := s.svc.Wait(ctx, r.PathValue("id"), f)
	if errors.Is(err, context.DeadlineExceeded) && r.Context().Err() == nil {
		writeError(w, http.StatusRequestTimeout, "timeout", "no matching message before timeout")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

// stream pushes new message summaries as Server-Sent Events.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.svc.GetInbox(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	var mu sync.Mutex
	send := func(format string, args ...any) error {
		mu.Lock()
		defer mu.Unlock()
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return err
		}
		return rc.Flush()
	}
	_ = send(": connected\n\n")

	ctx, cancel := context.WithCancel(r.Context())
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(25 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if send(": ping\n\n") != nil {
					cancel()
					return
				}
			}
		}
	}()

	err := s.svc.Stream(ctx, id, func(m core.MessageSummary) error {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		return send("event: message\nid: %s\ndata: %s\n\n", m.ID, b)
	})
	if err != nil && ctx.Err() == nil {
		b, _ := json.Marshal(map[string]string{"error": err.Error()})
		_ = send("event: error\ndata: %s\n\n", b)
	}
}

// ---- helpers ----------------------------------------------------------------------

func (s *Server) fail(w http.ResponseWriter, err error) {
	var attempts *service.AttemptError
	switch {
	case errors.As(err, &attempts):
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error": map[string]any{"code": "no_provider", "message": "all providers failed", "attempts": attempts.Attempts},
		})
	case errors.Is(err, core.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, core.ErrUnknownProvider), errors.Is(err, core.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, core.ErrNotSupported):
		writeError(w, http.StatusNotImplemented, "not_supported", err.Error())
	case errors.Is(err, core.ErrInboxExpired):
		writeError(w, http.StatusGone, "inbox_expired", err.Error())
	case errors.Is(err, core.ErrRateLimited):
		writeError(w, http.StatusTooManyRequests, "rate_limited", err.Error())
	case errors.Is(err, core.ErrUnavailable), errors.Is(err, core.ErrNoProvider):
		writeError(w, http.StatusBadGateway, "provider_unavailable", err.Error())
	case errors.Is(err, context.Canceled):
		// client went away
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "timeout", "provider timed out")
	default:
		s.log.Error("request failed", "err", err)
		writeError(w, http.StatusBadGateway, "provider_error", err.Error())
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": msg}})
}
