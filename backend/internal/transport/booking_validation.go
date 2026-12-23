package transport

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/jackc/pgx/v5"
)

const (
	maxPassengerNameLen     = 100
	maxPassengerRelationLen = 20
)

var allowedPassengerRelations = map[string]struct{}{
	"SELF":   {},
	"SPOUSE": {},
	"CHILD":  {},
	"PARENT": {},
	"GUEST":  {},
}

type tripStopQuerier interface {
	GetTripStopSequence(ctx context.Context, arg transport_db.GetTripStopSequenceParams) (int32, error)
}

func validateHoldCount(count int) error {
	if count < 1 {
		return ErrInvalidHoldCount
	}
	return nil
}

func normalizePassengerName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", ErrInvalidPassengerName
	}
	if utf8.RuneCountInString(trimmed) > maxPassengerNameLen {
		return "", commonerrors.New(ErrInvalidPassengerName.Code, ErrInvalidPassengerName.StatusCode, "Passenger name is too long")
	}
	return trimmed, nil
}

func normalizePassengerRelation(relation string) (string, error) {
	trimmed := strings.TrimSpace(strings.ToUpper(relation))
	if trimmed == "" {
		return "", ErrInvalidPassengerRelation
	}
	if utf8.RuneCountInString(trimmed) > maxPassengerRelationLen {
		return "", commonerrors.New(ErrInvalidPassengerRelation.Code, ErrInvalidPassengerRelation.StatusCode, "Passenger relation is too long")
	}
	if _, ok := allowedPassengerRelations[trimmed]; !ok {
		return "", ErrInvalidPassengerRelation
	}
	return trimmed, nil
}

func validateDependentBookingAllowed(relation string, allowDependent bool) error {
	if relation == "SELF" {
		return nil
	}
	if !allowDependent {
		return ErrDependentBookingNotAllowed
	}
	return nil
}

func validateTripPickupDropoff(ctx context.Context, q tripStopQuerier, tripID, pickupStopID, dropoffStopID uuid.UUID) error {
	if pickupStopID == dropoffStopID {
		return ErrInvalidTripStop
	}

	pickupSeq, err := q.GetTripStopSequence(ctx, transport_db.GetTripStopSequenceParams{
		TripID: tripID,
		StopID: pickupStopID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidTripStop
		}
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	dropoffSeq, err := q.GetTripStopSequence(ctx, transport_db.GetTripStopSequenceParams{
		TripID: tripID,
		StopID: dropoffStopID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidTripStop
		}
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	if pickupSeq >= dropoffSeq {
		return ErrInvalidTripStop
	}
	return nil
}
