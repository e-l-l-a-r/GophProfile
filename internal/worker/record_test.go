package worker

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/e-l-l-a-r/gophprofile/internal/broker"
)

func processingStatus(t *testing.T) string {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	assert.Panics(t, func() {
		_ = withProcessingRecord(context.Background(), "upload", broker.Message{},
			func(context.Context, broker.Message) error { panic("бум") })
	})

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "avatars.processing" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				status, _ := dp.Attributes.Value("status")
				return status.AsString()
			}
		}
	}
	t.Fatal("метрика avatars.processing не записана")
	return ""
}

func TestProcessingRecord_PanicCountsAsError(t *testing.T) {
	assert.Equal(t, "error", processingStatus(t), "паника не должна выглядеть успехом в метриках")
}

func TestProcessingRecord_ReturnsError(t *testing.T) {
	err := withProcessingRecord(context.Background(), "delete", broker.Message{},
		func(context.Context, broker.Message) error { return errors.New("сбой") })
	require.Error(t, err)
}
