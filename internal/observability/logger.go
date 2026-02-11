package observability

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

type ctxKey string

const (
	traceIDKey   ctxKey = "trace_id"
	requestIDKey ctxKey = "request_id"
)

type Fields map[string]interface{}

func NewID() string {
	return uuid.NewString()
}

func TraceIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(traceIDKey).(string); ok {
		return v
	}
	return ""
}

func RequestIDFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDKey).(string); ok {
		return v
	}
	return ""
}

func WithTraceAndRequest(ctx context.Context, traceID, requestID string) context.Context {
	if traceID == "" {
		traceID = NewID()
	}
	if requestID == "" {
		requestID = NewID()
	}
	ctx = context.WithValue(ctx, traceIDKey, traceID)
	ctx = context.WithValue(ctx, requestIDKey, requestID)
	return ctx
}

func sanitizeKeyValue(key string, value interface{}) interface{} {
	lower := strings.ToLower(key)
	if strings.Contains(lower, "password") {
		return "***"
	}
	if strings.Contains(lower, "token") || strings.Contains(lower, "authorization") {
		if s, ok := value.(string); ok {
			if len(s) <= 8 {
				return "***"
			}
			return s[:4] + "..." + s[len(s)-4:]
		}
	}
	return value
}

func logJSON(level, event string, ctx context.Context, fields Fields, err error) {
	entry := map[string]interface{}{
		"ts":    time.Now().Format(time.RFC3339Nano),
		"level": level,
		"event": event,
	}

	if traceID := TraceIDFromContext(ctx); traceID != "" {
		entry["trace_id"] = traceID
	}
	if requestID := RequestIDFromContext(ctx); requestID != "" {
		entry["request_id"] = requestID
	}

	for k, v := range fields {
		entry[k] = sanitizeKeyValue(k, v)
	}

	if err != nil {
		entry["error"] = err.Error()
	}

	b, marshalErr := json.Marshal(entry)
	if marshalErr != nil {
		log.Printf(`{"level":"error","event":"log_marshal_failed","error":"%s"}`, marshalErr.Error())
		return
	}
	log.Println(string(b))
}

func Info(ctx context.Context, event string, fields Fields) {
	logJSON("info", event, ctx, fields, nil)
}

func Error(ctx context.Context, event string, err error, fields Fields) {
	logJSON("error", event, ctx, fields, err)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("response does not implement http.Hijacker")
	}
	return h.Hijack()
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Push(target string, opts *http.PushOptions) error {
	p, ok := r.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return p.Push(target, opts)
}

func HTTPTraceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceID := r.Header.Get("X-Trace-ID")
		requestID := r.Header.Get("X-Request-ID")
		if traceID == "" {
			traceID = NewID()
		}
		if requestID == "" {
			requestID = NewID()
		}

		ctx := WithTraceAndRequest(r.Context(), traceID, requestID)
		r = r.WithContext(ctx)
		w.Header().Set("X-Trace-ID", traceID)
		w.Header().Set("X-Request-ID", requestID)

		recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(recorder, r)

		Info(ctx, "http.request", Fields{
			"phase":       "auth_http",
			"method":      r.Method,
			"path":        r.URL.Path,
			"status_code": recorder.status,
			"duration_ms": time.Since(start).Milliseconds(),
			"user_agent":  r.UserAgent(),
			"remote_addr": r.RemoteAddr,
		})
	})
}
