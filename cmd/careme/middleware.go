package main

import (
	"context"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"careme/internal/logsetup"

	"github.com/clerk/clerk-sdk-go/v2"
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
	r = requestForLog(r)
	user := ""
	if claims, ok := clerk.SessionClaimsFromContext(r.Context()); ok {
		user = claims.Subject
	}

	log := slog.InfoContext
	if lrw.statusCode != http.StatusNotFound && isRecipePollRequest(r) {
		log = slog.DebugContext
	}
	if r.Pattern == "" {
		log(r.Context(), "request", "method", r.Method, "url", r.URL.Path, "response", lrw.statusCode, "user_agent", r.UserAgent(), "duration", time.Since(start))
		return
	}
	log(r.Context(), "request", "method", r.Method, "url", r.URL.Path, "query", r.URL.Query(), "response", lrw.statusCode, "user", user, "user_agent", r.UserAgent(), "form", r.Form, "duration", time.Since(start))
}

// Clerk and session middleware pass a request copy containing the app identity.
type appRequestKey struct{}

func requestForLog(r *http.Request) *http.Request {
	if app, ok := r.Context().Value(appRequestKey{}).(**http.Request); ok && *app != nil {
		return *app
	}
	return r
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
	// will propogate if this is a service to service call
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))

	if cookie, err := r.Cookie(sessionCookieName); err == nil && uuid.Validate(cookie.Value) == nil {
		ctx = logsetup.WithSessionID(ctx, cookie.Value)
	}
	var appRequest *http.Request
	ctx = context.WithValue(ctx, appRequestKey{}, &appRequest)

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
	r = r.WithContext(ctx)
	lrw := &loggingResponseWriter{w, http.StatusOK}
	t.Handler.ServeHTTP(lrw, r)
	ctx = requestForLog(r).Context()
	if sessionID, ok := logsetup.SessionIDFromContext(ctx); ok {
		span.SetAttributes(attribute.String("session.id", sessionID))
	}
	if claims, ok := clerk.SessionClaimsFromContext(ctx); ok && claims != nil && claims.Subject != "" {
		span.SetAttributes(attribute.String("enduser.id", claims.Subject))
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

type sessionIDHandler struct {
	http.Handler
}

func (h *sessionIDHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sessionID := readOrCreateSessionID(r)
	ctx := logsetup.WithSessionID(r.Context(), sessionID)
	http.SetCookie(w, sessionCookie(r, sessionID))
	r = r.WithContext(ctx)
	if app, ok := ctx.Value(appRequestKey{}).(**http.Request); ok {
		*app = r
	}
	h.Handler.ServeHTTP(w, r)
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

func rootMiddleware(h http.Handler) http.Handler {
	return newTelemetryHandler(&logger{&recoverer{h}})
}
