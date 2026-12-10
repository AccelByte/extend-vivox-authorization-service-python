// Copyright (c) 2023-2025 AccelByte Inc. All Rights Reserved.
// This is licensed software from AccelByte Inc, for limitations
// and restrictions contact your company contract manager.

package observability

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRedactURLAttributes(t *testing.T) {
	attrs := []attribute.KeyValue{
		attribute.String("url.full", "https://example.com/iam/v3/link?code=secret&state=s"),
		attribute.String("http.url", "https://alice:s3cret@example.com/old?token=secret"),
		attribute.String("http.request.method", "GET"),
		attribute.Int("http.response.status_code", 200),
	}
	original := append([]attribute.KeyValue(nil), attrs...)

	got, changed := redactURLAttributes(attrs)
	if !changed {
		t.Fatal("changed = false, want true")
	}
	want := map[attribute.Key]string{
		"url.full":            "https://example.com/iam/v3/link?code=REDACTED&state=REDACTED",
		"http.url":            "https://example.com/old?token=REDACTED",
		"http.request.method": "GET",
	}
	for _, kv := range got {
		if w, ok := want[kv.Key]; ok && kv.Value.AsString() != w {
			t.Errorf("%s = %q, want %q", kv.Key, kv.Value.AsString(), w)
		}
	}
	for i := range attrs {
		if attrs[i] != original[i] {
			t.Errorf("input attribute %s was modified", attrs[i].Key)
		}
	}
}

func TestRedactURLAttributesLeavesCleanURLsAlone(t *testing.T) {
	attrs := []attribute.KeyValue{attribute.String("url.full", "https://example.com/records")}
	if _, changed := redactURLAttributes(attrs); changed {
		t.Error("changed = true for a URL with nothing to redact, want false")
	}
}

func TestRedactURLStringUnparsable(t *testing.T) {
	if got := redactURLString("http://alice:s3cret@[::1:bad/x"); got != "REDACTED" {
		t.Errorf("redactURLString = %q, want the whole value replaced", got)
	}
}

// A span recorded by otelhttp is exported with its URL redacted, other spans in the batch pass
// through, and the span itself is not modified.
func TestRedactingExporterRedactsOtelHTTPSpans(t *testing.T) {
	exported := tracetest.NewInMemoryExporter()
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(newRedactingExporter(exported)),
		sdktrace.WithSpanProcessor(recorder),
	))
	defer otel.SetTracerProvider(previous)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	_, plain := otel.Tracer("app").Start(context.Background(), "Plain")
	plain.End()
	resp, err := (&http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)}).Get(server.URL + "/link?code=secret")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	spans := exported.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("want 2 exported spans, got %d", len(spans))
	}
	for _, s := range spans {
		for _, kv := range s.Attributes {
			if redactedURLKeys[kv.Key] && strings.Contains(kv.Value.AsString(), "secret") {
				t.Errorf("exported %s = %q, want the query redacted", kv.Key, kv.Value.AsString())
			}
		}
	}

	for _, s := range recorder.Ended() {
		for _, kv := range s.Attributes() {
			if kv.Key == "url.full" && !strings.Contains(kv.Value.AsString(), "code=secret") {
				t.Errorf("recorded url.full = %q; the exporter must not modify the span itself", kv.Value.AsString())
			}
		}
	}
}

func TestRedactURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "no query",
			raw:  "https://example.com/cloudsave/v1/records",
			want: "https://example.com/cloudsave/v1/records",
		},
		{
			name: "single value",
			raw:  "https://example.com/oauth?code=secret",
			want: "https://example.com/oauth?code=REDACTED",
		},
		{
			name: "several parameters",
			raw:  "https://example.com/oauth?code=secret&state=other-secret",
			want: "https://example.com/oauth?code=REDACTED&state=REDACTED",
		},
		{
			name: "repeated parameter",
			raw:  "https://example.com/oauth?token=one&token=two",
			want: "https://example.com/oauth?token=REDACTED",
		},
		{
			name: "user info",
			raw:  "https://alice:s3cret@example.com/records?code=secret",
			want: "https://example.com/records?code=REDACTED",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := url.Parse(tt.raw)
			if err != nil {
				t.Fatalf("parse %q: %v", tt.raw, err)
			}
			if got := redactURL(u); got != tt.want {
				t.Errorf("redactURL(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestRedactURLNil(t *testing.T) {
	if got := redactURL(nil); got != "" {
		t.Errorf("redactURL(nil) = %q, want empty", got)
	}
}

func TestRedactURLLeavesTheOriginalUnchanged(t *testing.T) {
	const raw = "https://alice:s3cret@example.com/oauth?code=secret"
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}

	redactURL(u)

	if got := u.String(); got != raw {
		t.Errorf("original URL = %q, want %q", got, raw)
	}
}
