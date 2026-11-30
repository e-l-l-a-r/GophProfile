package storage

import (
	"io"

	"go.opentelemetry.io/otel/trace"

	"github.com/e-l-l-a-r/gophprofile/internal/telemetry"
)

// tracedBody завершает спан чтения при закрытии тела: объект читается после
// возврата из Get, поэтому ошибка чтения и время передачи видны в спане.
type tracedBody struct {
	io.ReadCloser
	span trace.Span
	err  error
	done bool
}

func newTracedBody(body io.ReadCloser, span trace.Span) io.ReadCloser {
	return &tracedBody{ReadCloser: body, span: span}
}

func (b *tracedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.err = err
	}
	return n, err
}

func (b *tracedBody) Close() error {
	err := b.ReadCloser.Close()
	if !b.done {
		b.done = true
		if b.err == nil {
			b.err = err
		}
		telemetry.EndSpan(b.span, &b.err)
	}
	return err
}
