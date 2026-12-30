package transport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/transport/transport_db"
	"github.com/hash-walker/giki-wallet/internal/wallet"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	confirmationEnqueueTimeout = 5 * time.Second
	cancellationEnqueueTimeout = 30 * time.Second // one job per cancelled ticket
)

type Service struct {
	q      *transport_db.Queries
	wallet *wallet.Service
	worker *worker.JobWorker
	dbPool *pgxpool.Pool

	dashboardCache map[string]tripCacheEntry
	cacheMutex     sync.RWMutex
	loc            *time.Location
}

func NewService(dbPool *pgxpool.Pool, walletService *wallet.Service, worker *worker.JobWorker, loc *time.Location) *Service {
	return &Service{
		q:              transport_db.New(dbPool),
		wallet:         walletService,
		worker:         worker,
		dbPool:         dbPool,
		dashboardCache: make(map[string]tripCacheEntry),
		loc:            loc,
	}
}

// =============================================================================
// 1. TRIP MANAGEMENT (The New Logic)
// =============================================================================

func (s *Service) GetWeeklyTrips(ctx context.Context, startDate, endDate time.Time) ([]TripResponse, error) {

	cacheKey := fmt.Sprintf("%d_%d", startDate.Unix(), endDate.Unix())

	s.cacheMutex.RLock()
	entry, found := s.dashboardCache[cacheKey]
	s.cacheMutex.RUnlock()

	if found && time.Now().Before(entry.expiresAt) {
		return entry.data, nil
	}

	s.cacheMutex.Lock()
	defer s.cacheMutex.Unlock()

	entry, found = s.dashboardCache[cacheKey]
	if found && time.Now().Before(entry.expiresAt) {
		return entry.data, nil
	}

	rows, err := s.q.GetTripsForWeekWithStops(ctx, transport_db.GetTripsForWeekWithStopsParams{
		DepartureTime:   startDate,
		DepartureTime_2: endDate,
	})

	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	data := mapDbTripsForWeekToResponse(rows)

	if len(s.dashboardCache) > 100 {
		s.dashboardCache = make(map[string]tripCacheEntry)
	}

	s.dashboardCache[cacheKey] = tripCacheEntry{
		data:      data,
		expiresAt: time.Now().Add(5 * time.Second),
	}

	return data, nil
}

func (s *Service) CreateTrip(ctx context.Context, req CreateTripRequest) (uuid.UUID, error) {

	// 1. Validate Input Early
	if req.TotalCapacity <= 0 {
		return uuid.Nil, commonerrors.ErrInvalidInput
	}

	if req.BasePrice < 0 {
		return uuid.Nil, commonerrors.ErrInvalidInput
	}

	if req.BookingOpenOffsetMinutes <= req.BookingCloseOffsetMinutes {
		return uuid.Nil, commonerrors.New(commonerrors.ErrInvalidInput.Code, commonerrors.ErrInvalidInput.StatusCode, "booking open offset must be greater than close offset")
	}

	var tripID uuid.UUID
	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)

		basePrice := common.AmountToLowestUnit(req.BasePrice)

		var createErr error
		tripID, createErr = qtx.CreateTrip(ctx, transport_db.CreateTripParams{
			RouteID:                   req.RouteID,
			DepartureTime:             req.DepartureTime,
			BookingOpenOffsetMinutes:  req.BookingOpenOffsetMinutes,
			BookingCloseOffsetMinutes: req.BookingCloseOffsetMinutes,
			TotalCapacity:             int32(req.TotalCapacity),
			AvailableSeats:            int32(req.TotalCapacity),
			BasePrice:                 basePrice,
			BusType:                   req.BusType,
			Direction:                 req.Direction,
		})

		if createErr != nil {
			return commonerrors.Wrap(ErrTripCreationFailed, createErr)
		}

		for i, stop := range req.Stops {
			err := qtx.CreateTripStop(ctx, transport_db.CreateTripStopParams{
				TripID:        tripID,
				StopID:        stop.StopID,
				SequenceOrder: int32(i + 1),
			})
			if err != nil {
				return commonerrors.Wrap(ErrTripCreationFailed, err)
			}
		}

		return nil
	})

	if err != nil {
		return uuid.Nil, err
	}

	return tripID, nil
}

func (s *Service) UpdateTrip(ctx context.Context, tripID uuid.UUID, req CreateTripRequest) error {
	if req.TotalCapacity <= 0 {
		return commonerrors.ErrInvalidInput
	}
	if req.BasePrice < 0 {
		return commonerrors.ErrInvalidInput
	}
	if req.BookingOpenOffsetMinutes <= req.BookingCloseOffsetMinutes {
		return commonerrors.New(commonerrors.ErrInvalidInput.Code, commonerrors.ErrInvalidInput.StatusCode, "booking open offset must be greater than close offset")
	}

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)

		if _, err := qtx.GetTripForUpdate(ctx, tripID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTripNotFound
			}
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		confirmedCount, err := qtx.GetTripBookingCount(ctx, tripID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		holdCount, err := qtx.CountHoldsByTripID(ctx, tripID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		remaining := int64(req.TotalCapacity) - confirmedCount - holdCount
		if remaining < 0 {
			return commonerrors.New(
				commonerrors.ErrConflict.Code,
				commonerrors.ErrConflict.StatusCode,
				fmt.Sprintf(
					"cannot reduce capacity to %d: %d confirmed ticket(s) and %d outstanding hold(s) require at least %d seat(s)",
					req.TotalCapacity,
					confirmedCount,
					holdCount,
					confirmedCount+holdCount,
				),
			)
		}

		if err := qtx.UpdateTrip(ctx, transport_db.UpdateTripParams{
			ID:                        tripID,
			DepartureTime:             req.DepartureTime,
			BookingOpenOffsetMinutes:  req.BookingOpenOffsetMinutes,
			BookingCloseOffsetMinutes: req.BookingCloseOffsetMinutes,
			TotalCapacity:             int32(req.TotalCapacity),
			AvailableSeats:            int32(remaining),
			BasePrice:                 common.AmountToLowestUnit(req.BasePrice),
			BusType:                   req.BusType,
		}); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		return nil
	})

	return err
}

func (s *Service) DeleteTrip(ctx context.Context, tripID uuid.UUID) error {
	count, err := s.q.GetTripBookingCount(ctx, tripID)
	if err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	if count > 0 {
		return ErrTripHasBookings
	}

	if err := s.q.DeleteTrip(ctx, tripID); err != nil {
		if pgErr, ok := err.(*pgconn.PgError); ok && pgErr.Code == "23503" {
			return commonerrors.New(commonerrors.ErrConflict.Code, commonerrors.ErrConflict.StatusCode, "Cannot delete trip: dependent records exist (e.g. holds/stops). Please cancel instead.")
		}
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	return nil
}

// =============================================================================
// 2. ROUTE INFO
// =============================================================================

func (s *Service) RoutesList(ctx context.Context) ([]Route, error) {
	rows, err := s.q.GetAllRoutes(ctx)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	routes := make([]Route, len(rows))
	for i, row := range rows {
		routes[i] = mapDBRouteToRoute(row)
	}
	return routes, nil
}

func (s *Service) GetRouteTemplate(ctx context.Context, routeID uuid.UUID) (*RouteTemplateResponse, error) {
	routeTemplateRows, err := s.q.GetRouteStopsDetails(ctx, routeID)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	if len(routeTemplateRows) == 0 {
		return nil, ErrRouteNotFound
	}

	weeklyScheduleRows, err := s.q.GetRouteWeeklySchedule(ctx, routeID)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	return mapDBRouteTemplateToRouteTemplate(routeTemplateRows, weeklyScheduleRows), nil
}

// =============================================================================
// 3. BOOKING & HOLD LOGIC
// =============================================================================

func (s *Service) HoldSeats(ctx context.Context, userID uuid.UUID, userRole string, req HoldSeatsRequest) (*HoldSeatsResponse, error) {

	var holds []HoldTicketResponse

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)

		if _, lockErr := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", userID.String()); lockErr != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, lockErr)
		}

		trip, tripErr := qtx.GetTrip(ctx, req.TripID)
		if tripErr != nil {
			if errors.Is(tripErr, pgx.ErrNoRows) {
				return ErrTripNotFound
			}
			return commonerrors.Wrap(commonerrors.ErrDatabase, tripErr)
		}

		if userRole != "TRANSPORT_ADMIN" && userRole != "SUPER_ADMIN" {
			if !strings.EqualFold(trip.BusType, userRole) {
				return ErrBusTypeMismatch
			}

			if trip.ComputedStatus == "FULL" {
				return ErrTripFull
			}
			if trip.ComputedStatus != "OPEN" {
				return ErrTripNotOpen
			}
		}

		if err := validateHoldCount(req.Count); err != nil {
			return err
		}

		if err := validateTripPickupDropoff(ctx, qtx, req.TripID, req.PickupStopID, req.DropoffStopID); err != nil {
			return err
		}

		rule, quotaErr := qtx.GetQuotaRule(ctx, transport_db.GetQuotaRuleParams{
			UserRole:  userRole,
			Direction: trip.Direction,
		})

		if quotaErr != nil {
			if errors.Is(quotaErr, pgx.ErrNoRows) {
				return ErrNoQuotaPolicy
			}
			return commonerrors.Wrap(commonerrors.ErrDatabase, quotaErr)
		}

		weekStart, weekEnd := s.quotaWeekBounds(trip.DepartureTime)
		usage, usageErr := qtx.GetWeeklyTicketCountByDirection(ctx, transport_db.GetWeeklyTicketCountByDirectionParams{
			UserID:    userID,
			Direction: trip.Direction,
			WeekStart: weekStart,
			WeekEnd:   weekEnd,
		})

		if usageErr != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, usageErr)
		}

		extraBookings, overrideErr := s.GetQuotaExtraBookings(ctx, tx, userID, trip.Direction, trip.DepartureTime)
		if overrideErr != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, overrideErr)
		}
		if (usage + int64(req.Count)) > int64(rule.WeeklyLimit)+int64(extraBookings) {
			return ErrQuotaExceeded
		}

		if int64(req.Count) > int64(trip.AvailableSeats) {
			return ErrTripFull
		}

		// Lock as late as possible, so bookings for a busy trip do not queue through the checks above.
		// CancelTrip may have finished since the trip was read, so check again under the lock.
		if err := lockTrips(ctx, qtx, req.TripID); err != nil {
			return err
		}
		lockedTrip, err := qtx.GetTrip(ctx, req.TripID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		if lockedTrip.ComputedStatus == "CANCELLED" {
			return ErrTripNotOpen
		}

		holdDuration := 3 * time.Minute
		if userRole == "TRANSPORT_ADMIN" || userRole == "SUPER_ADMIN" || userRole == "EMPLOYEE" {
			holdDuration = 7 * time.Minute
		}
		expiry := time.Now().Add(holdDuration)

		for i := 0; i < req.Count; i++ {
			// Decrement seat
			_, decErr := qtx.DecreaseTripSeat(ctx, req.TripID)
			if decErr != nil {
				if common.IsUniqueConstraintViolation(decErr) || strings.Contains(decErr.Error(), "available_seats") || errors.Is(decErr, pgx.ErrNoRows) {
					return ErrTripFull
				}
				return commonerrors.Wrap(commonerrors.ErrDatabase, decErr)
			}

			// Create hold
			hold, holdErr := qtx.CreateBlankHold(ctx, transport_db.CreateBlankHoldParams{
				TripID:        req.TripID,
				UserID:        userID,
				PickupStopID:  req.PickupStopID,
				DropoffStopID: req.DropoffStopID,
				ExpiresAt:     expiry,
			})

			if holdErr != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, holdErr)
			}

			holds = append(holds, HoldTicketResponse{
				HoldID:    hold.ID,
				ExpiresAt: expiry,
			})
		}

		return nil // Transaction commits here automatically
	})

	if err != nil {
		return nil, err
	}

	return &HoldSeatsResponse{Holds: holds}, nil
}

func (s *Service) ConfirmBatch(ctx context.Context, userID uuid.UUID, userRole string, items []ConfirmItem) (*ConfirmBatchResponse, error) {

	if len(items) == 0 {
		return &ConfirmBatchResponse{Tickets: []BookTicketResponse{}}, nil
	}

	var tickets []BookTicketResponse
	tripCache := make(map[uuid.UUID]transport_db.GetTripRow)
	routeCache := make(map[uuid.UUID]transport_db.GetRouteDetailsForTripRow)

	shouldChargeWallet := strings.ToUpper(userRole) == "STUDENT" || strings.ToUpper(userRole) == "EMPLOYEE"

	var emailDetails []worker.TicketDetail
	var totalPrice int

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)

		if _, lockErr := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", userID.String()); lockErr != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, lockErr)
		}

		var err error

		// Find the trips first, because trips are locked before their holds.
		uniqueTripIDs := make(map[uuid.UUID]struct{})
		for _, item := range items {
			hold, err := qtx.GetHold(ctx, item.HoldID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrHoldExpired
				}
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
			if hold.UserID != userID {
				return commonerrors.ErrUnauthorized
			}
			uniqueTripIDs[hold.TripID] = struct{}{}
		}

		tripIDs := make([]uuid.UUID, 0, len(uniqueTripIDs))
		for id := range uniqueTripIDs {
			tripIDs = append(tripIDs, id)
		}
		if err := lockTrips(ctx, qtx, tripIDs...); err != nil {
			return err
		}

		for _, tripID := range tripIDs {
			trip, err := qtx.GetTrip(ctx, tripID)
			if err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
			if err := validateTripAcceptsConfirmation(trip, userRole, time.Now()); err != nil {
				return err
			}
			tripCache[tripID] = trip
		}

		holds := make([]transport_db.GikiTransportTripHold, len(items))
		for i, item := range items {
			hold, err := qtx.GetHoldForUpdate(ctx, item.HoldID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrHoldExpired
				}
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
			holds[i] = hold
		}

		var userWalletID, revenueWalletID uuid.UUID
		if shouldChargeWallet {
			revenueWalletID, err = s.lockRevenueWallet(ctx, tx)
			if err != nil {
				return err
			}
			userWallet, err := s.wallet.GetOrCreateWallet(ctx, tx, userID)
			if err != nil {
				return err
			}
			userWalletID = userWallet.ID
		}

		quotaRuleCache := make(map[string]transport_db.GetQuotaRuleRow)

		for i, item := range items {
			hold := holds[i]

			if time.Now().After(hold.ExpiresAt) {
				return ErrHoldExpired
			}

			passengerName, nameErr := normalizePassengerName(item.PassengerName)
			if nameErr != nil {
				return nameErr
			}
			passengerRelation, relationErr := normalizePassengerRelation(item.PassengerRelation)
			if relationErr != nil {
				return relationErr
			}

			trip := tripCache[hold.TripID]
			price := trip.BasePrice

			quotaCacheKey := userRole + "\x00" + trip.Direction
			rule, ok := quotaRuleCache[quotaCacheKey]
			if !ok {
				rule, err = qtx.GetQuotaRule(ctx, transport_db.GetQuotaRuleParams{
					UserRole:  userRole,
					Direction: trip.Direction,
				})
				if err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return ErrNoQuotaPolicy
					}
					return commonerrors.Wrap(commonerrors.ErrDatabase, err)
				}
				quotaRuleCache[quotaCacheKey] = rule
			}
			if err := validateDependentBookingAllowed(passengerRelation, rule.AllowDependentBooking); err != nil {
				return err
			}

			if err := validateTripPickupDropoff(ctx, qtx, hold.TripID, hold.PickupStopID, hold.DropoffStopID); err != nil {
				return err
			}

			var routeDetails transport_db.GetRouteDetailsForTripRow
			if cachedRoute, exists := routeCache[hold.TripID]; exists {
				routeDetails = cachedRoute
			} else {
				routeDetails, err = qtx.GetRouteDetailsForTrip(ctx, hold.TripID)
				if err != nil {
					routeDetails = transport_db.GetRouteDetailsForTripRow{RouteName: "Unknown Route", Direction: "Unknown"}
				} else {
					routeCache[hold.TripID] = routeDetails
				}
			}

			var ticketRow transport_db.ConfirmBookingWithDetailsRow
			var bookingErr error
			var finalCode string

			for range 5 {
				code := ticketCodeForConfirm()
				ticketRow, bookingErr = qtx.ConfirmBookingWithDetails(ctx, transport_db.ConfirmBookingWithDetailsParams{
					TripID:            hold.TripID,
					UserID:            userID,
					TicketCode:        code,
					PickupStopID:      hold.PickupStopID,
					DropoffStopID:     hold.DropoffStopID,
					PassengerName:     passengerName,
					PassengerRelation: passengerRelation,
					PricePaid:         price,
				})

				if bookingErr == nil {
					finalCode = code
					break
				}

				// ON CONFLICT DO NOTHING yields no row when (trip_id, ticket_code) already exists.
				if errors.Is(bookingErr, pgx.ErrNoRows) {
					continue
				}

				return commonerrors.Wrap(commonerrors.ErrDatabase, bookingErr)
			}

			if bookingErr != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, bookingErr)
			}

			ticketID := ticketRow.ID

			if err := qtx.DeleteHold(ctx, item.HoldID); err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}

			if shouldChargeWallet && price > 0 {
				err := s.wallet.ExecuteTransaction(
					ctx,
					tx,
					userWalletID,
					revenueWalletID,
					int64(price),
					"TRANSPORT_BOOKING",
					ticketID.String(),
					fmt.Sprintf("Ticket for %s", passengerName),
				)
				if err != nil {
					return err
				}
			}

			tickets = append(tickets, BookTicketResponse{
				TicketID: ticketID,
				Status:   "CONFIRMED",
			})

			emailDetails = append(emailDetails, worker.TicketDetail{
				SerialNo:      strconv.Itoa(int(ticketRow.SerialNo)),
				TicketCode:    finalCode,
				PassengerName: passengerName,
				RouteName:     routeDetails.RouteName,
				TripTime:      trip.DepartureTime.In(s.loc).Format("Mon, 02 Jan 15:04"),
				Price:         int(price / 100),
			})
			totalPrice += int(price)

		}

		return nil

	})

	if err != nil {
		return nil, err
	}

	// The booking is committed, so the email job must not depend on the request's deadline.
	enqueueCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), confirmationEnqueueTimeout)
	defer cancel()
	_ = s.enqueueTicketConfirmationJob(enqueueCtx, userID, emailDetails, totalPrice)

	return &ConfirmBatchResponse{Tickets: tickets}, nil
}

func (s *Service) enqueueTicketConfirmationJob(ctx context.Context, userID uuid.UUID, tickets []worker.TicketDetail, totalPrice int) error {

	user, err := s.q.GetUserEmailAndName(ctx, userID)
	if err != nil {
		middleware.LogAppError(err, "Failed to fetch user for email")
		return err
	}

	payload := worker.TicketConfirmedPayload{
		Email:      user.Email,
		UserName:   user.Name,
		TotalPrice: totalPrice / 100,
		Tickets:    tickets,
	}

	if err = s.worker.Enqueue(ctx, "SEND_TICKET_CONFIRMATION", payload); err != nil {
		middleware.LogAppError(err, "Failed to enqueue ticket email")
		return err
	}

	return nil
}

func (s *Service) GetUserQuota(ctx context.Context, userID uuid.UUID, userRole string) (*QuotaResponse, error) {

	directions := []string{"OUTBOUND", "INBOUND"}
	resp := &QuotaResponse{}
	now := time.Now()

	for _, dir := range directions {
		// 1. Get rule
		rule, err := s.q.GetQuotaRule(ctx, transport_db.GetQuotaRuleParams{
			UserRole:  userRole,
			Direction: dir,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue // Skip if no policy for this direction
			}
			return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		// 2. Get usage
		weekStart, weekEnd := s.quotaWeekBounds(now)
		usage, err := s.q.GetWeeklyTicketCountByDirection(ctx, transport_db.GetWeeklyTicketCountByDirectionParams{
			UserID:    userID,
			Direction: dir,
			WeekStart: weekStart,
			WeekEnd:   weekEnd,
		})
		if err != nil {
			return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		extraBookings, err := s.GetQuotaExtraBookings(ctx, s.dbPool, userID, dir, now)
		if err != nil {
			return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		limit := int(rule.WeeklyLimit) + extraBookings
		quotaUsage := QuotaUsage{
			Limit:     limit,
			Used:      int(usage),
			Remaining: limit - int(usage),
		}

		if dir == "OUTBOUND" {
			resp.Outbound = quotaUsage
		} else {
			resp.Inbound = quotaUsage
		}
	}

	return resp, nil
}

// quotaWeekBounds returns [start, end) for the quota week containing referenceTime in s.loc (Monday 00:00 local).
func (s *Service) quotaWeekBounds(referenceTime time.Time) (start, end time.Time) {
	local := referenceTime.In(s.loc)
	daysSinceMonday := (int(local.Weekday()) + 6) % 7
	start = time.Date(local.Year(), local.Month(), local.Day()-daysSinceMonday, 0, 0, 0, 0, s.loc)
	end = start.AddDate(0, 0, 7)
	return start, end
}

func (s *Service) GetQuotaExtraBookings(ctx context.Context, db transport_db.DBTX, userID uuid.UUID, direction string, referenceTime time.Time) (int, error) {
	weekStart, _ := s.quotaWeekBounds(referenceTime)
	var extra int
	err := db.QueryRow(ctx, `
		SELECT COALESCE(MAX(extra_bookings), 0)
		FROM giki_transport.user_quota_overrides
		WHERE user_id = $1 AND direction = $2 AND week_start = $3::date AND expires_at > statement_timestamp()
	`, userID, direction, weekStart.Format("2006-01-02")).Scan(&extra)
	return extra, err
}

func (s *Service) SetQuotaOverrides(ctx context.Context, actorID uuid.UUID, req QuotaOverrideRequest) (int, error) {
	if len(req.UserIDs) == 0 || len(req.UserIDs) > 1000 || (req.Direction != "INBOUND" && req.Direction != "OUTBOUND") || req.ExtraBookings < 1 || req.ExtraBookings > 10 || !req.ExpiresAt.After(time.Now()) {
		return 0, commonerrors.ErrInvalidInput
	}
	weekStart, err := time.ParseInLocation("2006-01-02", req.WeekStart, s.loc)
	if err != nil || weekStart.Weekday() != time.Monday || weekStart.Format("2006-01-02") != req.WeekStart {
		return 0, commonerrors.ErrInvalidInput
	}
	weekEnd := weekStart.AddDate(0, 0, 7)
	if req.ExpiresAt.After(weekEnd) || !req.ExpiresAt.After(weekStart) {
		return 0, commonerrors.ErrInvalidInput
	}
	seen := make(map[uuid.UUID]struct{}, len(req.UserIDs))
	ids := make([]uuid.UUID, 0, len(req.UserIDs))
	for _, id := range req.UserIDs {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	err = common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
		INSERT INTO giki_transport.user_quota_overrides
			(user_id, direction, week_start, extra_bookings, expires_at, reason, granted_by)
		SELECT u.id, $2, $3::date, $4, $5, $6, $7
		FROM unnest($1::uuid[]) AS ids(id)
		JOIN giki_wallet.users u ON u.id = ids.id AND u.user_type = 'STUDENT'
		ON CONFLICT (user_id, direction, week_start) DO UPDATE SET
			extra_bookings = EXCLUDED.extra_bookings,
			expires_at = EXCLUDED.expires_at,
			reason = EXCLUDED.reason,
			granted_by = EXCLUDED.granted_by,
			created_at = NOW()
	`, ids, req.Direction, req.WeekStart, req.ExtraBookings, req.ExpiresAt, req.Reason, actorID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		if int(tag.RowsAffected()) != len(ids) {
			return commonerrors.New(commonerrors.ErrInvalidInput.Code, commonerrors.ErrInvalidInput.StatusCode, "all user_ids must belong to active student accounts")
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(ids), nil
}

func (s *Service) DeleteQuotaOverrides(ctx context.Context, userIDs []uuid.UUID, direction, week string) (int64, error) {
	if len(userIDs) == 0 || len(userIDs) > 1000 || (direction != "INBOUND" && direction != "OUTBOUND") {
		return 0, commonerrors.ErrInvalidInput
	}
	weekStart, err := time.ParseInLocation("2006-01-02", week, s.loc)
	if err != nil || weekStart.Weekday() != time.Monday || weekStart.Format("2006-01-02") != week {
		return 0, commonerrors.ErrInvalidInput
	}
	tag, err := s.dbPool.Exec(ctx, `
		DELETE FROM giki_transport.user_quota_overrides
		WHERE user_id = ANY($1::uuid[]) AND direction = $2 AND week_start = $3::date
	`, userIDs, direction, week)
	if err != nil {
		return 0, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	return tag.RowsAffected(), nil
}

func (s *Service) GetActiveHolds(ctx context.Context, userID uuid.UUID) ([]ActiveHoldResponse, error) {
	rows, err := s.q.GetActiveHoldsByUserID(ctx, userID)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	resp := make([]ActiveHoldResponse, 0, len(rows))
	for _, row := range rows {
		resp = append(resp, ActiveHoldResponse{
			ID:        row.ID,
			TripID:    row.TripID,
			ExpiresAt: row.ExpiresAt,
			Direction: row.Direction,
			RouteName: row.RouteName,
		})
	}

	return resp, nil
}

func (s *Service) ReleaseAllHolds(ctx context.Context, userID uuid.UUID) error {

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)

		// Taken by HoldSeats too, so no hold can appear on a trip that is not locked below.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", userID.String()); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		activeHolds, err := qtx.GetActiveHoldsByUserID(ctx, userID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		heldTripIDs := make([]uuid.UUID, 0, len(activeHolds))
		for _, hold := range activeHolds {
			heldTripIDs = append(heldTripIDs, hold.TripID)
		}
		if err := lockTrips(ctx, qtx, heldTripIDs...); err != nil {
			return err
		}

		tripIDs, err := qtx.DeleteAllActiveHoldsByUserID(ctx, userID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		for _, tripID := range tripIDs {
			if err = qtx.IncrementTripSeat(ctx, tripID); err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
		}

		return nil
	})

	if err != nil {
		return err
	}

	return nil
}

func (s *Service) CancelTicketWithRole(ctx context.Context, requestingUserID uuid.UUID, ticketID uuid.UUID, userRole string) error {

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)

		ticket, err := qtx.GetTicketForCancellation(ctx, ticketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrCancellationClosed
			}
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		if ticket.UserID != requestingUserID {
			return commonerrors.ErrUnauthorized
		}

		// Read again under the trip lock: CancelTrip or another request may have cancelled it.
		if err := lockTrips(ctx, qtx, ticket.TripID); err != nil {
			return err
		}
		ticket, err = qtx.GetTicketForCancellation(ctx, ticketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrCancellationClosed
			}
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		if strings.ToUpper(userRole) == "STUDENT" || strings.ToUpper(userRole) == "EMPLOYEE" {
			refundAmount := ticket.BasePrice

			if refundAmount > 0 {
				// SAFETY CHECK: Verify that a corresponding TRANSPORT_BOOKING debit exists
				// before issuing a refund. This prevents crediting money that was never debited
				// (e.g., due to race conditions or partial failures).
				debitExists, verifyErr := s.wallet.VerifyBookingDebitExists(ctx, tx, ticketID.String())
				if verifyErr != nil {
					return commonerrors.Wrap(commonerrors.ErrDatabase, verifyErr)
				}

				if !debitExists {
					middleware.LogAppError(
						fmt.Errorf("ALERT: cancel requested for ticket %s but no TRANSPORT_BOOKING debit found, skipping refund", ticketID),
						"cancel-ticket-no-debit",
					)
				} else {
					revenueWalletID, err := s.lockRevenueWallet(ctx, tx)
					if err != nil {
						return err
					}
					userWallet, err := s.wallet.GetOrCreateWallet(ctx, tx, ticket.UserID)
					if err != nil {
						return commonerrors.Wrap(commonerrors.ErrDatabase, err)
					}

					err = s.wallet.ExecuteTransaction(
						ctx,
						tx,
						revenueWalletID,
						userWallet.ID,
						int64(refundAmount),
						"REFUND",
						ticketID.String(),
						"Trip cancellation refund",
					)
					if err != nil {
						return ErrRefundFailed
					}
				}
			}
		}

		if err := qtx.SetTicketCancelled(ctx, ticketID); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		if err := qtx.IncrementTripSeat(ctx, ticket.TripID); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		return nil
	})

	if err != nil {
		return err
	}

	return nil
}

func (s *Service) GetUserTickets(ctx context.Context, userID uuid.UUID) ([]MyTicketResponse, error) {
	rows, err := s.q.GetUserTicketsByID(ctx, userID)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	return mapDBTicketsToResponse(rows), nil
}

// confirmTicketCodeGen is set by integration tests to deterministically exercise code collisions.
var confirmTicketCodeGen func() string

func ticketCodeForConfirm() string {
	if confirmTicketCodeGen != nil {
		return confirmTicketCodeGen()
	}
	return GenerateRandomCode()
}

func GenerateRandomCode() string {
	const charset = "0123456789"
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	b := make([]byte, 5)
	for i := range b {
		b[i] = charset[rng.Intn(len(charset))]
	}
	return string(b)
}

// ═══════════════════════════════════════════════════════════════════════════
// 5. REVENUE & TRANSACTIONS
// ═══════════════════════════════════════════════════════════════════════════

func (s *Service) GetRevenueTransactions(ctx context.Context, page, pageSize int) (*wallet.LedgerHistoryWithPagination, error) {
	revenueWalletID, err := s.wallet.GetSystemWalletByName(ctx, wallet.TransportSystemWallet, wallet.SystemWalletRevenue)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
	}

	return s.wallet.GetWalletHistory(ctx, revenueWalletID, page, pageSize)
}
func (s *Service) ExportTripData(ctx context.Context, tripIDs []uuid.UUID) ([]byte, error) {
	// 1. Get all ticket rows (only trips WITH confirmed tickets will appear here)
	rows, err := s.q.GetTripsForExport(ctx, tripIDs)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	// 2. Get trip info for ALL requested trips (including those with zero tickets)
	allTrips, err := s.q.GetTripInfoForExport(ctx, tripIDs)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	type TripGroup struct {
		TripID        uuid.UUID
		RouteName     string
		DepartureTime time.Time
		BusType       string
		Direction     string
		Tickets       []transport_db.GetTripsForExportRow
	}

	trips := make(map[uuid.UUID]*TripGroup)
	var tripOrder []*TripGroup

	// 3. Seed all trips from the info query (guarantees every selected trip is included)
	for _, info := range allTrips {
		tg := &TripGroup{
			TripID:        info.TripID,
			RouteName:     info.RouteName,
			DepartureTime: info.DepartureTime,
			BusType:       info.BusType,
			Direction:     info.Direction,
			Tickets:       []transport_db.GetTripsForExportRow{},
		}
		trips[info.TripID] = tg
		tripOrder = append(tripOrder, tg)
	}

	// 4. Attach ticket rows to their trip groups
	for _, row := range rows {
		tg, exists := trips[row.TripID]
		if !exists {
			continue // shouldn't happen, but defensive
		}
		tg.Tickets = append(tg.Tickets, row)
	}

	// 5. Create ZIP buffer
	buf := new(bytes.Buffer)
	zipWriter := zip.NewWriter(buf)

	for _, tg := range tripOrder {
		safeRouteName := strings.ReplaceAll(tg.RouteName, " ", "_")
		safeRouteName = strings.ReplaceAll(safeRouteName, "/", "-")
		filename := fmt.Sprintf("%s_%s_%s_%s.csv", safeRouteName, tg.Direction, tg.BusType, tg.DepartureTime.In(s.loc).Format("20060102_1504"))

		// FIX: Use CreateHeader with proper Modified time (fixes 1979 date bug)
		header := &zip.FileHeader{
			Name:     filename,
			Method:   zip.Deflate,
			Modified: tg.DepartureTime,
		}
		f, err := zipWriter.CreateHeader(header)
		if err != nil {
			return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
		}

		w := csv.NewWriter(f)

		// Header Info
		_ = w.Write([]string{"GIKI TRANSPORT - TRIP MANIFEST"})
		_ = w.Write([]string{"Route", tg.RouteName})
		_ = w.Write([]string{"Bus", tg.BusType})
		_ = w.Write([]string{"Departure", tg.DepartureTime.In(s.loc).Format("Mon, 02 Jan 15:04")})
		_ = w.Write([]string{"Direction", tg.Direction})
		_ = w.Write([]string{"Total Passengers", strconv.Itoa(len(tg.Tickets))})
		_ = w.Write([]string{}) // Empty row

		if len(tg.Tickets) == 0 {
			_ = w.Write([]string{"No confirmed passengers for this trip."})
		} else {
			// Pre-calculate counts per stop
			stopCounts := make(map[string]int)
			for _, t := range tg.Tickets {
				stopCounts[t.StopName]++
			}

			// Group by Stops
			currentStop := ""
			for _, ticket := range tg.Tickets {
				// If new stop, print stop header
				if ticket.StopName != currentStop {
					if currentStop != "" {
						_ = w.Write([]string{})
					}
					currentStop = ticket.StopName
					count := stopCounts[currentStop]
					_ = w.Write([]string{"STOP: " + strings.ToUpper(currentStop), "TOTAL: " + strconv.Itoa(count)})
					_ = w.Write([]string{"Serial", "Ticket Code", "Passenger Name", "Mobile Number", "Email"})
				}

				_ = w.Write([]string{
					strconv.Itoa(int(ticket.SerialNo)),
					ticket.TicketCode,
					ticket.PassengerName,
					ticket.UserPhoneNumber,
					ticket.UserEmail,
				})
			}
		}

		w.Flush()
		if err := w.Error(); err != nil {
			return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
		}
	}

	if err := zipWriter.Close(); err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
	}

	return buf.Bytes(), nil
}
func (s *Service) AdminGetTickets(ctx context.Context, startDate, endDate time.Time, busType, status, search string, page, pageSize int) (*AdminTicketPaginationResponse, error) {
	limit := int32(pageSize)
	offset := int32((page - 1) * pageSize)

	rows, err := s.q.GetTicketsForAdmin(ctx, transport_db.GetTicketsForAdminParams{
		StartDate: startDate,
		EndDate:   endDate,
		BusType:   busType,
		Status:    status,
		Search:    search,
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}

	var totalCount int64
	if len(rows) > 0 {
		totalCount = rows[0].TotalCount
	}

	// Fetch weekly stats (independent of pagination/filters)
	stats, err := s.q.GetWeeklyTicketStats(ctx, transport_db.GetWeeklyTicketStatsParams{
		DepartureTime:   startDate,
		DepartureTime_2: endDate,
	})
	if err != nil {
		// Log error but continue, or return? For now let's just return what we have or zero stats
		// Ideally we should log this.
	}

	return &AdminTicketPaginationResponse{
		Data:       mapAdminTicketsToItem(rows),
		TotalCount: totalCount,
		Page:       page,
		PageSize:   pageSize,
		Stats: &WeeklyStats{
			StudentCount:   stats.StudentCount,
			EmployeeCount:  stats.EmployeeCount,
			TotalConfirmed: stats.TotalConfirmed,
		},
	}, nil
}

// =============================================================================
// MANUAL STATUS MANAGEMENT
// =============================================================================

func validateTripManualStatusOverride(manualStatus string) error {
	switch manualStatus {
	case "", "OPEN", "CLOSED":
		return nil
	case "CANCELLED":
		return commonerrors.New(commonerrors.ErrInvalidInput.Code, commonerrors.ErrInvalidInput.StatusCode, "use trip cancellation to cancel trips")
	default:
		return commonerrors.New(commonerrors.ErrInvalidInput.Code, commonerrors.ErrInvalidInput.StatusCode, "manual_status must be OPEN, CLOSED, or empty")
	}
}

func (s *Service) UpdateTripManualStatus(ctx context.Context, tripID uuid.UUID, manualStatus string) error {
	if err := validateTripManualStatusOverride(manualStatus); err != nil {
		return err
	}

	rows, err := s.q.UpdateTripManualStatus(ctx, transport_db.UpdateTripManualStatusParams{
		ID:           tripID,
		ManualStatus: common.StringToText(manualStatus),
	})
	if err != nil {
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	if rows == 0 {
		return s.tripManualStatusUpdateBlocked(ctx, tripID)
	}
	return nil
}

func (s *Service) BatchUpdateTripManualStatus(ctx context.Context, tripIDs []uuid.UUID, manualStatus string) (int64, error) {
	if err := validateTripManualStatusOverride(manualStatus); err != nil {
		return 0, err
	}
	if len(tripIDs) == 0 {
		return 0, commonerrors.ErrInvalidInput
	}

	rows, err := s.q.BatchUpdateTripManualStatus(ctx, transport_db.BatchUpdateTripManualStatusParams{
		Column1:      tripIDs,
		ManualStatus: common.StringToText(manualStatus),
	})
	if err != nil {
		return 0, commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	return rows, nil
}

func (s *Service) tripManualStatusUpdateBlocked(ctx context.Context, tripID uuid.UUID) error {
	var manualStatus pgtype.Text
	err := s.dbPool.QueryRow(ctx, `SELECT manual_status FROM giki_transport.trip WHERE id = $1`, tripID).Scan(&manualStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return commonerrors.Wrap(commonerrors.ErrNotFound, err)
		}
		return commonerrors.Wrap(commonerrors.ErrDatabase, err)
	}
	if manualStatus.Valid && manualStatus.String == "CANCELLED" {
		return commonerrors.New(commonerrors.ErrInvalidInput.Code, commonerrors.ErrInvalidInput.StatusCode, "cannot change manual status of a cancelled trip")
	}
	return commonerrors.Wrap(commonerrors.ErrNotFound, fmt.Errorf("trip %s", tripID))
}

// CancelTrip releases a trip's holds, refunds its confirmed tickets and marks it cancelled.
// Cancelling again is safe: only tickets that are still confirmed are refunded.
func (s *Service) CancelTrip(ctx context.Context, tripID uuid.UUID) error {
	var tickets []transport_db.GetConfirmedTicketsForTripRow
	var err error
	for range cancelTripAttempts {
		tickets, err = s.cancelTripOnce(ctx, tripID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "40P01" {
			break
		}
	}
	if err != nil {
		return err
	}

	// The cancellation is committed, so the emails must not depend on the request's deadline.
	enqueueCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancellationEnqueueTimeout)
	defer cancel()
	for _, ticket := range tickets {
		user, err := s.q.GetUserEmailAndName(enqueueCtx, ticket.UserID)
		if err != nil {
			middleware.LogAppError(err, "admin-trip-cancellation-email")
			continue
		}
		if err := s.worker.Enqueue(enqueueCtx, "SEND_TICKET_CANCELLED", worker.TicketCancelledPayload{
			Email:        user.Email,
			UserName:     user.Name,
			TicketCode:   ticket.TicketCode,
			RouteName:    ticket.RouteName,
			RefundAmount: int(ticket.BasePrice / 100),
			Reason:       "Administrative Cancellation",
		}); err != nil {
			middleware.LogAppError(err, "admin-trip-cancellation-email")
		}
	}

	return nil
}

// cancelTripOnce returns the tickets it cancelled.
func (s *Service) cancelTripOnce(ctx context.Context, tripID uuid.UUID) ([]transport_db.GetConfirmedTicketsForTripRow, error) {
	var tickets []transport_db.GetConfirmedTicketsForTripRow

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		qtx := s.q.WithTx(tx)

		// Every path that adds or cancels a ticket or hold locks the trip, so both sets are fixed from here.
		if err := lockTrips(ctx, qtx, tripID); err != nil {
			return err
		}

		releasedSeats, err := qtx.DeleteHoldsByTripID(ctx, tripID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		tickets, err = qtx.GetConfirmedTicketsForTrip(ctx, tripID)
		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		if len(tickets) > 0 {
			if _, err := s.lockRevenueWallet(ctx, tx); err != nil {
				return err
			}
		}
		for _, ticket := range tickets {
			if ticket.BasePrice <= 0 {
				continue
			}
			// Tickets booked by an admin have a price but no debit, so there is nothing to refund.
			debitExists, err := s.wallet.VerifyBookingDebitExists(ctx, tx, ticket.TicketID.String())
			if err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
			if !debitExists {
				middleware.LogAppError(
					fmt.Errorf("no TRANSPORT_BOOKING debit found for ticket %s, skipping refund", ticket.TicketID),
					"cancel-trip-no-debit",
				)
				continue
			}
			if err := s.wallet.RefundTicket(
				ctx, tx,
				ticket.UserID,
				int64(ticket.BasePrice),
				ticket.TicketID.String(),
				fmt.Sprintf("Refund for cancelled trip %s", ticket.RouteName),
			); err != nil {
				return commonerrors.Wrap(ErrRefundFailed, err)
			}
		}

		if err := qtx.CancelTicketsByTripID(ctx, tripID); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}
		for range releasedSeats + int64(len(tickets)) {
			if err := qtx.IncrementTripSeat(ctx, tripID); err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
		}

		if _, err := qtx.UpdateTripManualStatus(ctx, transport_db.UpdateTripManualStatusParams{
			ID:           tripID,
			ManualStatus: common.StringToText("CANCELLED"),
		}); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		return nil
	})
	return tickets, err
}
