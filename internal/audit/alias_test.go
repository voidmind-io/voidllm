package audit_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/config"
)

// Every string of a logged event is a copy: the caller may hand in views of a
// buffer it reuses before the event is written.
func TestLogger_EventDoesNotAliasTheCaller(t *testing.T) {
	t.Parallel()
	database := newTestDB(t, "TestLogger_EventDoesNotAliasTheCaller")
	logger := audit.NewLogger(database, config.AuditConfig{BufferSize: 10, FlushInterval: time.Hour}, discardLogger())

	ev := audit.Event{Timestamp: time.Now().UTC()}
	want := map[string]string{}
	var buffers [][]byte
	v := reflect.ValueOf(&ev).Elem()
	for i := range v.NumField() {
		if v.Field(i).Kind() != reflect.String {
			continue
		}
		name := v.Type().Field(i).Name
		buf := []byte("value-of-" + name)
		buffers = append(buffers, buf)
		want[name] = string(buf)
		v.Field(i).SetString(unsafe.String(&buf[0], len(buf)))
	}

	logger.Log(ev)
	for _, buf := range buffers {
		copy(buf, strings.Repeat("#", len(buf)))
	}
	logger.Start()
	logger.Stop()

	res, err := audit.Query(t.Context(), database, audit.QueryParams{Limit: 10})
	if err != nil || len(res.Events) != 1 {
		t.Fatalf("events = %+v, err = %v", res.Events, err)
	}
	got := reflect.ValueOf(res.Events[0])
	delete(want, "ID") // assigned when the event is written
	for name, value := range want {
		if s := got.FieldByName(name).String(); s != value {
			t.Errorf("%s = %q, want %q", name, s, value)
		}
	}
}

// Parameters and headers of a request stay those of that request in its event,
// although the request context is reused before the event is written.
func TestMiddleware_EventSurvivesContextReuse(t *testing.T) {
	t.Parallel()
	logger, database := setupMiddlewareLogger(t, "TestMiddleware_EventSurvivesContextReuse")
	app := fiber.New()
	app.Use(apierror.RequestIDMiddleware())
	api := app.Group("/api/v1", audit.Middleware(logger))
	api.Patch("/orgs/:org_id", handlerWithStatus(http.StatusOK))
	handle := app.Handler()

	requests := []struct{ org, requestID string }{
		{"org-aaaaaaaa", "11111111-1111-7111-8111-111111111111"},
		{"org-bbbbbbbb", "22222222-2222-7222-8222-222222222222"},
	}
	fctx := &fasthttp.RequestCtx{}
	for _, r := range requests {
		fctx.Request.Reset()
		fctx.Response.Reset()
		fctx.Request.Header.SetMethod(http.MethodPatch)
		fctx.Request.SetRequestURI("/api/v1/orgs/" + r.org)
		fctx.Request.Header.Set("X-Request-Id", r.requestID)
		handle(fctx)
	}
	logger.Stop()

	res, err := audit.Query(t.Context(), database, audit.QueryParams{Limit: 10})
	if err != nil || len(res.Events) != len(requests) {
		t.Fatalf("events = %+v, err = %v", res.Events, err)
	}
	for i, r := range requests {
		ev := res.Events[len(requests)-1-i] // newest first
		if ev.ResourceID != r.org || ev.RequestID != r.requestID {
			t.Errorf("event %d = resource %q request %q, want %q %q", i, ev.ResourceID, ev.RequestID, r.org, r.requestID)
		}
	}
}
