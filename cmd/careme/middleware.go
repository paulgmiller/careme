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

// App middleware supplies the request carrying the session and Clerk claims.
type appRequestKey struct{}

type loggingResponseWriter struct {
	http.ResponseWriter
	statusCode int
}

func (w *loggingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *loggingResponseWriter) WriteHeader(code int) {
	if w.statusCode == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.statusCode = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *loggingResponseWriter) Write(p []byte) (int, error) {
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func logRequest(r *http.Request, route string, status int, duration time.Duration) {
	if route == "/ready" {
		return
	}
	log := slog.InfoContext
	if status != http.StatusNotFound && isRecipePollRequest(r) {
		log = slog.DebugContext
	}
	attrs := []any{"method", r.Method, "url", r.URL.Path, "response", status, "user_agent", r.UserAgent(), "duration", duration}
	if route != "" {
		user := ""
		if claims, ok := clerk.SessionClaimsFromContext(r.Context()); ok && claims != nil {
			user = claims.Subject
		}
		attrs = append(attrs, "query", r.URL.Query(), "user", user, "form", r.Form)
	}
	log(r.Context(), "request", attrs...)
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
	start := time.Now()
	ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
	ctx = logsetup.WithSessionID(ctx, readSessionID(r))
	var appRequest *http.Request
	ctx = context.WithValue(ctx, appRequestKey{}, &appRequest)

	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}

	ctx, span := t.tracer.Start(ctx, r.URL.Path, oteltrace.WithSpanKind(oteltrace.SpanKindServer))
	defer span.End()
	span.SetAttributes(
		attribute.String("http.method", r.Method),
		attribute.String("http.scheme", scheme),
		attribute.String("http.host", r.Host),
		attribute.String("http.target", r.URL.RequestURI()),
		attribute.String("user_agent.original", r.UserAgent()),
	)
	r = r.WithContext(ctx)
	lrw := &loggingResponseWriter{ResponseWriter: w}
	t.Handler.ServeHTTP(lrw, r)

	status := lrw.statusCode
	if status == 0 {
		status = http.StatusOK
	}
	logRequestContext := r
	if appRequest != nil {
		logRequestContext = appRequest
	}
	if sessionID, ok := logsetup.SessionIDFromContext(logRequestContext.Context()); ok {
		span.SetAttributes(attribute.String("session.id", sessionID))
	}
	if claims, ok := clerk.SessionClaimsFromContext(logRequestContext.Context()); ok && claims != nil && claims.Subject != "" {
		span.SetAttributes(attribute.String("enduser.id", claims.Subject))
	}
	span.SetAttributes(attribute.Int("http.status_code", status))
	if r.Pattern != "" {
		span.SetName(r.Pattern)
		span.SetAttributes(attribute.String("http.route", r.Pattern))
	}
	if status >= http.StatusBadRequest {
		span.SetStatus(codes.Error, http.StatusText(status))
	}
	logRequest(logRequestContext, r.Pattern, status, time.Since(start))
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
	sessionID, ok := logsetup.SessionIDFromContext(r.Context())
	if !ok {
		sessionID = readSessionID(r)
		if sessionID == "" {
			sessionID = uuid.NewString()
		}
	}
	ctx := logsetup.WithSessionID(r.Context(), sessionID)
	http.SetCookie(w, sessionCookie(r, sessionID))
	r = r.WithContext(ctx)
	if appRequest, ok := ctx.Value(appRequestKey{}).(**http.Request); ok {
		*appRequest = r
	}
	h.Handler.ServeHTTP(w, r)
}

func readSessionID(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return ""
	}
	if _, err := uuid.Parse(cookie.Value); err != nil {
		return ""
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

func appMiddleware(h http.Handler) http.Handler {
	return &sessionIDHandler{h}
}
