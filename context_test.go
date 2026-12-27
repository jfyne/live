package live

import (
	"context"
	"testing"
)

func TestContextRequestAndWriterNil(t *testing.T) {
	ctx := context.Background()
	if Request(ctx) != nil {
		t.Error("expected nil Request on empty context")
	}
	if Writer(ctx) != nil {
		t.Error("expected nil Writer on empty context")
	}
}
