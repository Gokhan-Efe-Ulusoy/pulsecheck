package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDeliveryErrorClassification(t *testing.T) {
	base := errors.New("connection refused")

	permanent, after := classifyDeliveryError(nil)
	if permanent || after != 0 {
		t.Fatalf("nil classification = %v/%s", permanent, after)
	}

	permanent, after = classifyDeliveryError(base)
	if permanent || after != 0 {
		t.Fatalf("plain error classification = %v/%s, want transient", permanent, after)
	}

	permanent, after = classifyDeliveryError(Permanent(base))
	if !permanent || after != 0 {
		t.Fatalf("permanent classification = %v/%s", permanent, after)
	}

	permanent, after = classifyDeliveryError(WithRetryAfter(base, 2*time.Minute))
	if permanent || after != 2*time.Minute {
		t.Fatalf("retry-after classification = %v/%s", permanent, after)
	}

	permanent, after = classifyDeliveryError(WithRetryAfter(Permanent(base), 3*time.Second))
	if !permanent || after != 3*time.Second {
		t.Fatalf("combined classification = %v/%s", permanent, after)
	}

	permanent, after = classifyDeliveryError(Transient(WithRetryAfter(base, 5*time.Second)))
	if permanent || after != 5*time.Second {
		t.Fatalf("transient classification = %v/%s", permanent, after)
	}

	permanent, after = classifyDeliveryError(WithRetryAfter(base, -time.Second))
	if permanent || after != 0 {
		t.Fatalf("negative retry-after = %v/%s, want 0", permanent, after)
	}
}

func TestDeliveryErrorUnwrap(t *testing.T) {
	base := context.DeadlineExceeded
	err := WithRetryAfter(Transient(base), time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("errors.Is lost the cause: %v", err)
	}
	if !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("error text = %q", err.Error())
	}
	var deliveryErr *DeliveryError
	if !errors.As(err, &deliveryErr) {
		t.Fatalf("errors.As failed: %v", err)
	}
	if deliveryErr.IsPermanent() {
		t.Fatal("deadline exceeded marked permanent")
	}
	if deliveryErr.RetryAfterDuration() != time.Second {
		t.Fatalf("retry after = %s", deliveryErr.RetryAfterDuration())
	}
}

func TestDeliveryErrorPreservesWrappedContext(t *testing.T) {
	wrapped := fmt.Errorf("send failed: %w", Permanent(errors.New("bad request")))
	err := WithRetryAfter(wrapped, 2*time.Second)
	if !strings.Contains(err.Error(), "send failed: bad request") {
		t.Fatalf("error text = %q", err.Error())
	}
	permanent, after := classifyDeliveryError(err)
	if !permanent || after != 2*time.Second {
		t.Fatalf("classification = %v/%s", permanent, after)
	}
}

func TestPermanentAndRetryAfterNil(t *testing.T) {
	if Permanent(nil) != nil {
		t.Fatal("Permanent(nil) is not nil")
	}
	if Transient(nil) != nil {
		t.Fatal("Transient(nil) is not nil")
	}
	if WithRetryAfter(nil, time.Second) != nil {
		t.Fatal("WithRetryAfter(nil) is not nil")
	}
}
