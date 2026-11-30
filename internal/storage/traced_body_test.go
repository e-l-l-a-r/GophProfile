package storage

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type failingBody struct {
	err    error
	closed bool
}

func (f *failingBody) Read([]byte) (int, error) { return 0, f.err }
func (f *failingBody) Close() error             { f.closed = true; return nil }

func TestGet_SpanEndsAfterBodyClose(t *testing.T) {
	s, _ := newFakeS3(t, testBucket)
	ctx := context.Background()
	require.NoError(t, s.EnsureBucket(ctx))
	require.NoError(t, s.Put(ctx, "k", strings.NewReader("abc"), 3, "image/png"))

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	obj, err := s.Get(ctx, "k")
	require.NoError(t, err)
	assert.Empty(t, endedSpans(recorder, "s3.Get"), "спан не должен завершаться до чтения тела")

	_, err = io.ReadAll(obj.Body)
	require.NoError(t, err)
	require.NoError(t, obj.Body.Close())

	spans := endedSpans(recorder, "s3.Get")
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Unset, spans[0].Status().Code)
}

func TestTracedBody_ReadErrorMarksSpan(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	_, span := provider.Tracer("test").Start(context.Background(), "s3.Get")

	body := newTracedBody(&failingBody{err: errors.New("обрыв")}, span)
	_, err := body.Read(make([]byte, 1))
	require.Error(t, err)
	require.NoError(t, body.Close())

	spans := endedSpans(recorder, "s3.Get")
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Error, spans[0].Status().Code)
}

func endedSpans(recorder *tracetest.SpanRecorder, name string) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range recorder.Ended() {
		if s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}
