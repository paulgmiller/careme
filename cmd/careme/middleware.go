package main

import (
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"careme/internal/auth"
	"careme/internal/logsetup"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	oteltrace "go.opentelemetry.io/otel/trace"
)

const (
	sessionCookieName   = "careme_session_id"
	sessionCookieMaxAge = 30 * 60
)

type logger struct {
	http.Handler
}

type loggingResponseWriter struct {
	http.ResponseWriter
	statusCode int
}

func (lrw *loggingResponseWriter) WriteHeader(code int) {
	lrw.statusCode = code
	lrw.ResponseWriter.WriteHeader(code)
}

func (l *logger) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	lrw := &loggingResponseWriter{w, http.StatusOK}
	l.Handler.ServeHTTP(lrw, r)
	if r.Pattern == "/ready" {
		return
	}

	log := slog.InfoContext
	if lrw.statusCode != http.StatusNotFound && isRecipePollRequest(r) {
		log = slog.DebugContext
	}
	user, _ := logsetup.UserIDFromContext(r.Context())
	if r.Pattern == "" {
		log(r.Context(), "request", "method", r.Method, "url", r.URL.Path, "user", user, "response", lrw.statusCode, "user_agent", r.UserAgent(), "duration", time.Since(start))
		return
	}
	log(r.Context(), "request", "method", r.Method, "url", r.URL.Path, "query", r.URL.Query(), "user", user, "response", lrw.statusCode, "user_agent", r.UserAgent(), "duration", time.Since(start))
}

func isRecipePollRequest(r *http.Request) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/recipes" &&
		r.Header.Get("HX-Request") == "true" &&
		(r.Header.Get("HX-Target") == "shopping-content" || r.Header.Get("HX-Target") == "spin-page-work")
}

type telemetryHandler struct {
	http.Handler
	tracer oteltrace.Tracer
}

func newTelemetryHandler(next http.Handler) http.Handler {
	return &telemetryHandler{
		Handler: next,
		tracer:  otel.Tracer("careme/http"),
	}
}

func (t *telemetryHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/ready" {
		t.Handler.ServeHTTP(w, r)
		return
	}
	// will propogate if this is a service to service call
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))

	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}

	ctx, span := t.tracer.Start(ctx, r.URL.Path, oteltrace.WithSpanKind(oteltrace.SpanKindServer))
	span.SetAttributes(
		attribute.String("http.method", r.Method),
		attribute.String("http.scheme", scheme),
		attribute.String("http.host", r.Host),
		attribute.String("http.target", r.URL.RequestURI()),
		attribute.String("user_agent.original", r.UserAgent()),
	)
	if id, ok := logsetup.UserIDFromContext(ctx); ok {
		span.SetAttributes(attribute.String("enduser.id", id))
	}
	r = r.WithContext(ctx)
	lrw := &loggingResponseWriter{w, http.StatusOK}
	t.Handler.ServeHTTP(lrw, r)
	if sessionID, ok := logsetup.SessionIDFromContext(ctx); ok {
		span.SetAttributes(attribute.String("session.id", sessionID))
	}

	span.SetAttributes(attribute.Int("http.status_code", lrw.statusCode))
	if r.Pattern != "" {
		span.SetName(r.Pattern)
		span.SetAttributes(attribute.String("http.route", r.Pattern))
	}
	if lrw.statusCode >= http.StatusBadRequest {
		span.SetStatus(codes.Error, http.StatusText(lrw.statusCode))
	}
	span.End()
}

type recoverer struct {
	http.Handler
}

func (r *recoverer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	defer func() {
		if err := recover(); err != nil {
			slog.ErrorContext(req.Context(), "panic recovered", "error", err, "stack", debug.Stack())
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}
	}()
	r.Handler.ServeHTTP(w, req)
}

// sessionCookieHandler persists the request session ID on app routes.
type sessionCookieHandler struct {
	http.Handler
}

func (h *sessionCookieHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sessionID, _ := logsetup.SessionIDFromContext(r.Context())
	http.SetCookie(w, sessionCookie(r, sessionID))
	h.Handler.ServeHTTP(w, r)
}

// withSessionID reuses or creates a session ID in the request context before
// tracing and logging, so even mux-generated 404s carry a session ID.
func withSessionID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := logsetup.WithSessionID(r.Context(), readOrCreateSessionID(r))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func readOrCreateSessionID(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return uuid.NewString()
	}
	if _, err := uuid.Parse(cookie.Value); err != nil {
		return uuid.NewString()
	}
	return cookie.Value
}

func sessionCookie(r *http.Request, sessionID string) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookieName,
		Value:    sessionID,
		Path:     "/",
		MaxAge:   sessionCookieMaxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil,
	}
}

func rootMiddleware(authClient auth.AuthClient, mux http.Handler) http.Handler {
	observed := newTelemetryHandler(&logger{&recoverer{mux}})
	return withSessionID(authClient.WithAuthHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, ok := authClient.GetUserIDFromRequest(r); ok {
			r = r.WithContext(logsetup.WithUserID(r.Context(), user))
		}
		observed.ServeHTTP(w, r)
	})))
}
