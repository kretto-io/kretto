// Package actionexecutionstatus is the single place that writes status.ActionExecution.
//
// The record has several writers (the async event worker, reconcile, webhook delivery, a manual replay),
// and each declares the fields it may change (Ownership). Every write follows one path:
//
//	read a fresh copy -> mutate -> check "own fields only" -> merge patch with optimistic lock
//	-> retry on conflict (re-read and mutate again).
package actionexecutionstatus

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

// Field is a status.ActionExecution field owned by a declared writer
type Field string

const (
	FieldState         Field = "state"
	FieldOutcome       Field = "outcome"
	FieldDeletedAt     Field = "deletedAt"
	FieldLastStartTime Field = "lastStartTime"
	FieldAttemptNumber Field = "attemptNumber"
	FieldDelivery      Field = "delivery"
)

type Writer string

const (
	WriterEvent            Writer = "event.worker"
	WriterReconcileState   Writer = "reconcile.state"
	WriterReconcileUnknown Writer = "reconcile.unknown"
	WriterReconcileAttempt Writer = "reconcile.attempt"
	WriterDeliveryInit     Writer = "delivery.init"
	WriterDeliveryAttempt  Writer = "delivery.attempt"
	WriterDeliveryFailed   Writer = "delivery.failed"
	WriterDeliveryFinalize Writer = "delivery.finalize"
	WriterDeliveryReplay   Writer = "delivery.replay"
)

// Intent is what the writer changes and how
type Intent struct {
	Writer Writer

	// HasBase: the caller already read (or created) the record and passed it in exec
	HasBase bool

	// Before is a precondition on the fresh copy; its error is returned as is and not retried
	Before func(*actionv1.ActionExecution) error

	// Mutate applies the changes
	Mutate func(*actionv1.ActionExecution)
}

var (
	// AllFields is the full status vocabulary: the ownership check uses it
	AllFields = []Field{FieldState, FieldOutcome, FieldDeletedAt, FieldLastStartTime, FieldAttemptNumber, FieldDelivery}

	// Ownership is the field ownership matrix
	Ownership = map[Writer][]Field{
		WriterEvent:            {FieldState, FieldOutcome, FieldDeletedAt, FieldLastStartTime, FieldAttemptNumber},
		WriterReconcileState:   {FieldState, FieldOutcome, FieldDeletedAt, FieldAttemptNumber},
		WriterReconcileUnknown: {FieldState, FieldDeletedAt},
		WriterReconcileAttempt: {FieldAttemptNumber},
		WriterDeliveryInit:     {FieldDelivery},
		WriterDeliveryAttempt:  {FieldDelivery},
		WriterDeliveryFailed:   {FieldDelivery},
		WriterDeliveryFinalize: {FieldDelivery},
		WriterDeliveryReplay:   {FieldDelivery},
	}

	// ErrUnknownWriter: the write path is not declared in the ownership matrix
	ErrUnknownWriter = errors.New("actionexecution status: unknown writer")
	// ErrUndeclaredField: the mutation touches a field outside the declared set
	ErrUndeclaredField = errors.New("actionexecution status: mutation touches an undeclared field")
	// ErrConflict: the version conflict outlived the attempts; exec is re-read
	ErrConflict = errors.New("actionexecution status: version conflict not overcome")
)

// Apply writes the status through the declared path
func Apply(ctx context.Context, reader client.Reader, writer client.Client, exec *actionv1.ActionExecution, intent Intent) (bool, error) {
	if _, ok := Ownership[intent.Writer]; !ok {
		return false, fmt.Errorf("%w: %q", ErrUnknownWriter, intent.Writer)
	}

	if intent.Mutate == nil {
		return false, fmt.Errorf("%w: %q without a mutation", ErrUnknownWriter, intent.Writer)
	}

	key := client.ObjectKeyFromObject(exec)

	changed := false

	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		changed = false

		// The first pass may start from the version the caller already read or created
		if !intent.HasBase {
			if getErr := reader.Get(ctx, key, exec); getErr != nil {
				return getErr
			}
		}

		intent.HasBase = false

		if intent.Before != nil {
			if beforeErr := intent.Before(exec); beforeErr != nil {
				return beforeErr
			}
		}

		base := exec.DeepCopy()

		intent.Mutate(exec)

		if ownErr := checkOwnership(intent.Writer, base, exec); ownErr != nil {
			return ownErr
		}

		if reflect.DeepEqual(base.Status, exec.Status) {
			return nil
		}

		changed = true

		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})

		return writer.Status().Patch(ctx, exec, patch)
	})
	if err == nil {
		return changed, nil
	}

	if k8s_errors.IsConflict(err) {
		// Hand the fresh copy to the caller
		if readErr := reader.Get(ctx, key, exec); readErr != nil {
			return false, fmt.Errorf("%w: %w (re-read: %v)", ErrConflict, err, readErr)
		}

		return false, fmt.Errorf("%w: %w", ErrConflict, err)
	}

	return false, err
}

// checkOwnership: the mutation must not touch fields outside the declared set
func checkOwnership(writer Writer, base, changed *actionv1.ActionExecution) error {
	declared := make(map[Field]bool, len(Ownership[writer]))
	for _, field := range Ownership[writer] {
		declared[field] = true
	}

	for _, field := range AllFields {
		if declared[field] {
			continue
		}

		if fieldChanged(field, base, changed) {
			return fmt.Errorf("%w: %q (writer %q)", ErrUndeclaredField, field, writer)
		}
	}

	return nil
}

// fieldChanged reports whether a status field changed
func fieldChanged(field Field, base, changed *actionv1.ActionExecution) bool {
	switch field {
	case FieldState:
		return base.Status.State != changed.Status.State

	case FieldOutcome:
		return !reflect.DeepEqual(base.Status.Outcome, changed.Status.Outcome)

	case FieldDeletedAt:
		return !reflect.DeepEqual(base.Status.DeletedAt, changed.Status.DeletedAt)

	case FieldLastStartTime:
		return !reflect.DeepEqual(base.Status.LastStartTime, changed.Status.LastStartTime)

	case FieldAttemptNumber:
		return !reflect.DeepEqual(base.Status.AttemptNumber, changed.Status.AttemptNumber)

	case FieldDelivery:
		return !reflect.DeepEqual(base.Status.Delivery, changed.Status.Delivery)
	}

	return false
}
