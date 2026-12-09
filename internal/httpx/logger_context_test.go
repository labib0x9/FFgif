package httpx_test

import (
	"context"
	"testing"

	"github.com/labib0x9/ffgif/internal/httpx"
)

func TestLoggerContext(t *testing.T) {
	ctx := context.Background()

	if id := httpx.GetRequestID(ctx); id != "" {
		t.Errorf("expected empty request ID for bare context, got %s", id)
	}

	testID := "test-request-id-999"
	ctxWithID := httpx.WithLoggerContext(ctx, testID)

	if id := httpx.GetRequestID(ctxWithID); id != testID {
		t.Errorf("expected request ID %s, got %s", testID, id)
	}
}
