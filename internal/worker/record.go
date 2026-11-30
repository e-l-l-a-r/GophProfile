package worker

import (
	"context"
	"errors"

	"github.com/e-l-l-a-r/gophprofile/internal/broker"
	"github.com/e-l-l-a-r/gophprofile/internal/telemetry"
)

// withProcessingRecord учитывает итог обработки после восстановления из
// паники: паника не должна выглядеть успехом в метриках, а сама паника
// передаётся дальше, в брокер, который отправит сообщение в очередь
// недоставленных.
func withProcessingRecord(ctx context.Context, operation string, msg broker.Message, handler broker.Handler) (err error) {
	panicked := true
	defer func() {
		if panicked {
			err = errPanic
		}
		telemetry.RecordProcessing(ctx, operation, err)
	}()

	err = handler(ctx, msg)
	panicked = false

	return err
}

var errPanic = errors.New("паника при обработке сообщения")
