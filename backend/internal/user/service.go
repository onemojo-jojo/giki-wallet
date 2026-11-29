package user

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hash-walker/giki-wallet/internal/auth"
	authdb "github.com/hash-walker/giki-wallet/internal/auth/auth_db"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/user/user_db"
	"github.com/hash-walker/giki-wallet/internal/worker"
	"github.com/hash-walker/giki-wallet/internal/worker/worker_db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

type Service struct {
	userQ   *user_db.Queries
	workerQ *worker_db.Queries
	jobs    *worker.JobWorker
	dbPool  *pgxpool.Pool
}

func NewService(dbPool *pgxpool.Pool, jobs *worker.JobWorker) *Service {
	return &Service{
		userQ:   user_db.New(dbPool),
		workerQ: worker_db.New(dbPool),
		jobs:    jobs,
		dbPool:  dbPool,
	}
}

func (s *Service) CreateUser(ctx context.Context, req RegisterRequest) (*User, error) {

	userType := strings.ToUpper(req.UserType)

	if err := s.validateRegistration(req); err != nil {
		return nil, err
	}

	passwordHash, err := HashPassword(req.Password)

	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
	}

	var user user_db.CreateUserRow
	var verificationToken string

	err = common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		userQ := s.userQ.WithTx(tx)

		isActive := false

		if userType == auth.RoleStudent {
			isActive = true
		}

		var userCreateErr error
		user, userCreateErr = userQ.CreateUser(ctx, user_db.CreateUserParams{
			Name:         req.Name,
			Email:        req.Email,
			PhoneNumber:  req.PhoneNumber,
			AuthProvider: "Local",
			PasswordAlgo: "BCRYPT",
			UserType:     userType,
			PasswordHash: passwordHash,
			IsActive:     isActive,
			IsVerified:   false,
			Gender:       common.StringToText(req.Gender),
		})

		if userCreateErr != nil {
			return translateDBError(userCreateErr)
		}

		if userProfileErr := s.createRoleProfile(ctx, tx, user.ID, req); userProfileErr != nil {
			fmt.Printf("ERROR: Failed to create role profile for user %s: %v\n", user.ID, userProfileErr)
			return userProfileErr
		}

		if userType == auth.RoleStudent {

			tok, tokenErr := generateBase64Token(64)
			if tokenErr != nil {
				return commonerrors.Wrap(commonerrors.ErrInternal, tokenErr)
			}

			verificationToken = tok

			tokenHash := sha256Hex(verificationToken)
			expiresAt := time.Now().UTC().Add(24 * time.Hour)

			err = userQ.CreateAccessToken(ctx, user_db.CreateAccessTokenParams{
				TokenHash: tokenHash,
				UserID:    user.ID,
				Type:      "EMAIL_VERIFICATION",
				ExpiresAt: expiresAt,
			})

			if err != nil {
				return commonerrors.Wrap(commonerrors.ErrDatabase, err)
			}
		}

		return nil
	})

	if err != nil {
		return nil, err
	}

	_ = s.enqueueAccountCreationJob(ctx, verificationToken, req)

	return mapCreateUserRowToUser(user), nil
}

func (s *Service) CreateStudent(ctx context.Context, tx pgx.Tx, payload CreateStudentParams) (Student, error) {
	userQ := s.userQ.WithTx(tx)

	// Validate RegID format (should be at least 4 characters for batch year)
	if len(payload.RegID) < 4 {
		return Student{}, ErrInvalidRegID.WithDetails("format", "Registration ID must be at least 4 characters (e.g., 2024-CS-001)")
	}

	batchYear := payload.RegID[0:4]
	num, err := strconv.Atoi(batchYear)

	if err != nil {
		return Student{}, ErrInvalidRegID.WithDetails("format", "Registration ID must start with a 4-digit year (e.g., 2024-CS-001)")
	}

	studentRow, err := userQ.CreateStudent(ctx, user_db.CreateStudentParams{
		UserID:    payload.UserID,
		RegID:     payload.RegID,
		BatchYear: common.IntToInt4(num),
	})

	if err != nil {
		fmt.Printf("ERROR: Database failure in CreateStudent for RegID %s: %v\n", payload.RegID, err)
		return Student{}, translateDBError(err)
	}

	return mapDBStudentToStudent(studentRow), nil
}

func (s *Service) CreateEmployee(ctx context.Context, tx pgx.Tx, payload CreateEmployeeParams) (Employee, error) {
	userQ := s.userQ.WithTx(tx)

	employeeRow, err := userQ.CreateEmployee(ctx, payload.UserID)

	if err != nil {
		return Employee{}, translateDBError(err)
	}

	return mapDBEmployeeToEmployee(employeeRow), nil
}

func HashPassword(password string) (string, error) {
	hashPassword, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)

	if err != nil {
		return "", err
	}

	return string(hashPassword), nil
}

func generateBase64Token(n int) (string, error) {
	b := make([]byte, n)

	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}

	token := base64.URLEncoding.EncodeToString(b)

	return token, nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (s *Service) validateRegistration(req RegisterRequest) error {
	userType := strings.ToUpper(req.UserType)

	if userType == "" {
		return ErrInvalidUserType
	}

	isGikiEmail := strings.HasSuffix(req.Email, "@giki.edu.pk")
	if !isGikiEmail && userType != auth.RoleEmployee {
		return ErrEmailRestricted
	}

	// Prevent students from signing up as employees
	// Support patterns: uXXXX, gcsXXXX, gcvXXXX, geeXXXX, gemXXXX
	studentPattern := regexp.MustCompile(`^(u|gcm|gcs|ges|gcv|gee|gem|gmm)[0-9]+@giki\.edu\.pk$`)
	if userType == auth.RoleEmployee && studentPattern.MatchString(strings.ToLower(req.Email)) {
		return ErrStudentEmailAsEmployee
	}

	if userType == auth.RoleStudent && req.RegID == "" {
		return ErrMissingRegID
	}

	return nil
}

func (s *Service) createRoleProfile(ctx context.Context, tx pgx.Tx, userID uuid.UUID, req RegisterRequest) error {

	userType := strings.ToUpper(req.UserType)

	switch userType {
	case auth.RoleStudent:
		_, err := s.CreateStudent(ctx, tx, CreateStudentParams{
			UserID: userID,
			RegID:  req.RegID,
		})
		return err

	case auth.RoleEmployee:
		_, err := s.CreateEmployee(ctx, tx, CreateEmployeeParams{
			UserID: userID,
		})
		return err

	default:
		return ErrInvalidUserType.WithDetails("userType", userType)
	}
}

func (s *Service) ListUsers(ctx context.Context, page, pageSize int, search, userType, filterStatus string) (*UsersListWithPagination, error) {
	offset := (page - 1) * pageSize

	rows, err := s.userQ.ListUsers(ctx, user_db.ListUsersParams{
		Search:       search,
		UserType:     userType,
		FilterStatus: filterStatus,
		Limit:        int32(pageSize),
		Offset:       int32(offset),
	})
	if err != nil {
		return nil, translateDBError(err)
	}

	var totalCount int64 = 0
	if len(rows) > 0 {
		totalCount = rows[0].TotalCount
	}

	users := make([]AdminUser, len(rows))
	for i, row := range rows {
		users[i] = mapDBAdminUserToAdminUser(row)
	}

	return &UsersListWithPagination{
		Data:       users,
		TotalCount: totalCount,
		Page:       page,
		PageSize:   pageSize,
	}, nil
}

func (s *Service) UpdateUserStatus(ctx context.Context, userID uuid.UUID, isActive bool) (AdminUser, error) {

	row, err := s.userQ.UpdateUserStatus(ctx, user_db.UpdateUserStatusParams{
		ID:       userID,
		IsActive: isActive,
	})

	if err != nil {
		return AdminUser{}, translateDBError(err)
	}

	return mapDBUpdateUserStatusToAdminUser(row), nil
}

func (s *Service) ApproveEmployee(ctx context.Context, userID uuid.UUID) (AdminUser, error) {
	var adminUser AdminUser
	var verificationToken string
	var email, name string

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		userQ := s.userQ.WithTx(tx)

		dbUser, err := userQ.GetUserByID(ctx, userID)

		if err != nil {
			return translateDBError(err)
		}

		userType := strings.ToUpper(dbUser.UserType)

		if userType != auth.RoleEmployee {
			return ErrNotAnEmployee
		}

		emp, err := userQ.GetEmployeeProfileByUserIDForUpdate(ctx, userID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotAnEmployee
			}
			return translateDBError(err)
		}
		if emp.RejectedAt.Valid {
			return ErrAlreadyRejected
		}

		dbUser, err = userQ.GetUserByID(ctx, userID)
		if err != nil {
			return translateDBError(err)
		}
		if dbUser.IsVerified {
			return ErrAlreadyVerified
		}

		// Generate verification token
		tok, err := generateBase64Token(64)

		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrInternal, err)
		}

		verificationToken = tok
		email = dbUser.Email
		name = dbUser.Name

		tokenHash := sha256Hex(verificationToken)
		expiresAt := time.Now().UTC().Add(48 * time.Hour)

		err = userQ.CreateAccessToken(ctx, user_db.CreateAccessTokenParams{
			TokenHash: tokenHash,
			UserID:    dbUser.ID,
			Type:      "EMAIL_VERIFICATION",
			ExpiresAt: expiresAt,
		})

		if err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		row, err := userQ.UpdateUserStatus(ctx, user_db.UpdateUserStatusParams{
			ID:       dbUser.ID,
			IsActive: true,
		})

		if err != nil {
			return translateDBError(err)
		}

		adminUser = mapDBUpdateUserStatusToAdminUser(row)

		return nil
	})

	if err != nil {
		return AdminUser{}, err
	}

	_ = s.enqueueAccountApprovalJob(ctx, verificationToken, email, name)

	return adminUser, nil
}

func (s *Service) RejectEmployee(ctx context.Context, userID uuid.UUID) (RejectEmployeeResult, error) {
	_, peekErr := s.userQ.GetUserByID(ctx, userID)
	if errors.Is(peekErr, pgx.ErrNoRows) {
		return s.rejectEmployeeForDeletedAccount(ctx, userID)
	}
	if peekErr != nil {
		return RejectEmployeeResult{}, translateDBError(peekErr)
	}

	var result RejectEmployeeResult
	var adminUser AdminUser
	var alreadyRejected bool
	var email, name string

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		userQ := s.userQ.WithTx(tx)
		authQ := authdb.New(s.dbPool).WithTx(tx)

		dbUser, err := userQ.GetUserByID(ctx, userID)
		if err != nil {
			return translateDBError(err)
		}

		userType := strings.ToUpper(dbUser.UserType)
		if userType != auth.RoleEmployee {
			return ErrNotAnEmployee
		}

		emp, err := userQ.GetEmployeeProfileByUserIDForUpdate(ctx, userID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotAnEmployee
			}
			return translateDBError(err)
		}

		dbUser, err = userQ.GetUserByID(ctx, userID)
		if err != nil {
			return translateDBError(err)
		}
		if dbUser.IsVerified {
			return ErrAlreadyVerified
		}

		email = dbUser.Email
		name = dbUser.Name

		if emp.RejectedAt.Valid {
			alreadyRejected = true
			adminUser = adminUserFromGetUserByID(dbUser, emp.RejectedAt)
			return nil
		}

		rejectedProfile, err := userQ.MarkEmployeeRejected(ctx, userID)
		if err != nil {
			return translateDBError(err)
		}

		statusRow, err := userQ.UpdateUserStatus(ctx, user_db.UpdateUserStatusParams{
			ID:       userID,
			IsActive: false,
		})
		if err != nil {
			return translateDBError(err)
		}

		if err := userQ.DeleteAllTokensForUser(ctx, userID); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		if err := authQ.RevokeAllRefreshTokensForUser(ctx, userID); err != nil {
			return commonerrors.Wrap(commonerrors.ErrDatabase, err)
		}

		rejectedAt := rejectedProfile.RejectedAt.Time
		adminUser = mapDBUpdateUserStatusToAdminUserWithRejected(statusRow, rejectedAt)
		return nil
	})

	if err != nil {
		return RejectEmployeeResult{}, err
	}

	result.Email = email
	result.Name = name
	result.AlreadyRejected = alreadyRejected
	result.RejectionCommitted = true
	result.User = &adminUser

	result.NotificationStatus = s.enqueueRejectionNotification(ctx, userID, email, name)
	s.finalizeRejectedAccountDeletion(ctx, userID, &result)

	return result, nil
}

func notificationAllowsAccountDeletion(status string) bool {
	switch status {
	case NotificationStatusEnqueued, NotificationStatusAlreadyQueued, NotificationStatusAlreadyDelivered:
		return true
	default:
		return false
	}
}

func (s *Service) finalizeRejectedAccountDeletion(ctx context.Context, userID uuid.UUID, result *RejectEmployeeResult) {
	if !notificationAllowsAccountDeletion(result.NotificationStatus) {
		if result.NotificationStatus == NotificationStatusEnqueueFailed {
			result.AccountRetained = true
			result.AccountDeleted = false
			result.AccountDeletionFailed = false
		}
		return
	}
	s.applyPostRejectionDelete(ctx, userID, result)
}

func (s *Service) rejectEmployeeForDeletedAccount(ctx context.Context, userID uuid.UUID) (RejectEmployeeResult, error) {
	ledger, err := s.userQ.GetRejectionNotification(ctx, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return RejectEmployeeResult{}, translateDBError(pgx.ErrNoRows)
		}
		return RejectEmployeeResult{}, translateDBError(err)
	}

	var result RejectEmployeeResult
	result.RejectionCommitted = true
	result.AlreadyRejected = true
	result.Email = ledger.Email
	result.Name = ledger.Name
	result.NotificationStatus = s.enqueueRejectionNotification(ctx, userID, ledger.Email, ledger.Name)
	s.finalizeRejectedAccountDeletion(ctx, userID, &result)
	return result, nil
}

func (s *Service) applyPostRejectionDelete(ctx context.Context, userID uuid.UUID, result *RejectEmployeeResult) {
	deleteErr := s.userQ.DeleteUser(ctx, userID)
	if deleteErr == nil {
		result.AccountDeleted = true
		result.AccountRetained = false
		result.AccountDeletionFailed = false
		result.User = nil
		return
	}

	if pgErr, ok := deleteErr.(*pgconn.PgError); ok && pgErr.Code == "23503" {
		result.AccountRetained = true
		result.AccountDeleted = false
		result.AccountDeletionFailed = false
		return
	}

	result.AccountRetained = true
	result.AccountDeleted = false
	result.AccountDeletionFailed = true
	if pgErr, ok := deleteErr.(*pgconn.PgError); ok {
		result.DeletionErrorCode = pgErr.Code
	}
	middleware.LogAppError(
		fmt.Errorf("reject employee: delete user %s after committed rejection: %w", userID, deleteErr),
		"reject-employee-delete",
	)
}

func (s *Service) enqueueRejectionNotification(ctx context.Context, rejectedUserID uuid.UUID, email, name string) string {
	var plan string

	err := common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		userQ := s.userQ.WithTx(tx)
		workerQ := s.workerQ.WithTx(tx)

		_, err := userQ.InsertRejectionNotification(ctx, user_db.InsertRejectionNotificationParams{
			RejectedUserID: rejectedUserID,
			Email:          email,
			Name:           name,
		})
		if err == nil {
			return linkRejectionNotificationJob(ctx, userQ, workerQ, rejectedUserID, email, name, &plan)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return translateDBError(err)
		}

		row, err := userQ.GetRejectionNotificationForUpdate(ctx, rejectedUserID)
		if err != nil {
			return translateDBError(err)
		}

		switch row.DeliveryStatus {
		case "SENT":
			plan = "already_delivered"
		case "PROCESSING":
			plan = "already_queued"
		case "PENDING":
			if row.ActiveJobID.Valid {
				plan = "already_queued"
			} else {
				return linkRejectionNotificationJob(ctx, userQ, workerQ, rejectedUserID, email, name, &plan)
			}
		case "FAILED":
			_, err = userQ.ResetFailedRejectionNotification(ctx, rejectedUserID)
			if errors.Is(err, pgx.ErrNoRows) {
				row, rerr := userQ.GetRejectionNotificationForUpdate(ctx, rejectedUserID)
				if rerr != nil {
					return translateDBError(rerr)
				}
				plan = notificationPlanFromLedgerRow(row)
				return nil
			}
			if err != nil {
				return translateDBError(err)
			}
			return linkRejectionNotificationJob(ctx, userQ, workerQ, rejectedUserID, email, name, &plan)
		default:
			plan = "already_queued"
		}
		return nil
	})
	if err != nil {
		middleware.LogAppError(
			fmt.Errorf("reject employee: claim rejection notification for user %s: %w", rejectedUserID, err),
			"reject-employee-enqueue",
		)
		return NotificationStatusEnqueueFailed
	}

	switch plan {
	case "enqueued":
		return NotificationStatusEnqueued
	case "already_delivered":
		return NotificationStatusAlreadyDelivered
	case "already_queued":
		return NotificationStatusAlreadyQueued
	default:
		return NotificationStatusEnqueueFailed
	}
}

func linkRejectionNotificationJob(
	ctx context.Context,
	userQ *user_db.Queries,
	workerQ *worker_db.Queries,
	rejectedUserID uuid.UUID,
	email, name string,
	plan *string,
) error {
	payload, err := json.Marshal(worker.EmployeeWaitPayload{
		Email:          email,
		Name:           name,
		RejectedUserID: rejectedUserID.String(),
	})
	if err != nil {
		return fmt.Errorf("marshal rejection notification payload: %w", err)
	}

	jobID, err := workerQ.CreateJob(ctx, worker_db.CreateJobParams{
		JobType: "SEND_EMPLOYEE_REJECTED_EMAIL",
		Payload: payload,
		RunAt:   time.Now().UTC(),
	})
	if err != nil {
		return translateDBError(err)
	}

	_, err = userQ.SetRejectionNotificationJob(ctx, user_db.SetRejectionNotificationJobParams{
		RejectedUserID: rejectedUserID,
		ActiveJobID:    pgtype.UUID{Bytes: jobID, Valid: true},
	})
	if err != nil {
		return translateDBError(err)
	}

	*plan = "enqueued"
	return nil
}

func notificationPlanFromLedgerRow(row user_db.GikiWalletEmployeeRejectionNotification) string {
	switch row.DeliveryStatus {
	case "SENT":
		return "already_delivered"
	case "PROCESSING":
		return "already_queued"
	case "FAILED":
		return "delivery_failed"
	case "PENDING":
		if row.ActiveJobID.Valid {
			return "already_queued"
		}
		return "need_enqueue"
	default:
		return "already_queued"
	}
}

func (s *Service) enqueueAccountCreationJob(ctx context.Context, token string, req RegisterRequest) error {
	var err error
	userType := strings.ToUpper(req.UserType)

	switch userType {
	case auth.RoleStudent:
		verifyBase := os.Getenv("FRONTEND_VERIFY_URL")
		if verifyBase == "" {
			verifyBase = "https://giktransport.giki.edu.pk/verify"
		}
		if token == "" {
			return commonerrors.Wrap(commonerrors.ErrInternal, errors.New("missing verification token"))
		}

		err = s.jobs.Enqueue(ctx, "SEND_STUDENT_VERIFY_EMAIL", worker.StudentVerifyPayload{
			Email: req.Email,
			Name:  req.Name,
			Link:  fmt.Sprintf("%s?token=%s", verifyBase, token),
		})

	case auth.RoleEmployee:
		err = s.jobs.Enqueue(ctx, "SEND_EMPLOYEE_WAIT_EMAIL", worker.EmployeeWaitPayload{
			Email: req.Email,
			Name:  req.Name,
		})

	default:
		return commonerrors.New("UNSUPPORTED_USER_TYPE", http.StatusBadRequest, fmt.Sprintf("unsupported user type: %s", req.UserType))
	}

	if err != nil {
		return commonerrors.Wrap(commonerrors.ErrInternal, fmt.Errorf("failed to enqueue %s job: %w", req.UserType, err))
	}

	return nil
}

func (s *Service) enqueueAccountApprovalJob(ctx context.Context, token, email, name string) error {
	verifyBase := os.Getenv("FRONTEND_VERIFY_URL")
	if verifyBase == "" {
		verifyBase = "https://giktransport.giki.edu.pk/verify"
	}

	_ = s.jobs.Enqueue(ctx, "SEND_EMPLOYEE_APPROVED_EMAIL", worker.EmployeeApprovedPayload{
		Email: email,
		Name:  name,
		Link:  fmt.Sprintf("%s?token=%s", verifyBase, token),
	})

	return nil
}

func (s *Service) UpdateUser(ctx context.Context, userID uuid.UUID, req RegisterRequest) (AdminUser, error) {
	row, err := s.userQ.UpdateUserDetails(ctx, user_db.UpdateUserDetailsParams{
		Name:        req.Name,
		Email:       req.Email,
		PhoneNumber: req.PhoneNumber,
		Gender:      req.Gender,
		ID:          userID,
	})
	if err != nil {
		return AdminUser{}, translateDBError(err)
	}

	return mapUpdateUserDetailsRowToAdminUser(row), nil
}

func (s *Service) AdminCreateUser(ctx context.Context, req RegisterRequest) (*User, error) {
	// Generate random password
	password := GenerateRandomPassword(12)
	req.Password = password

	if err := s.validateRegistration(req); err != nil {
		return nil, err
	}

	passwordHash, err := HashPassword(req.Password)
	if err != nil {
		return nil, commonerrors.Wrap(commonerrors.ErrInternal, err)
	}

	var user user_db.CreateUserRow

	err = common.WithTransaction(ctx, s.dbPool, func(tx pgx.Tx) error {
		userQ := s.userQ.WithTx(tx)

		// Admin created users are Active and Verified by default
		isActive := true
		isVerified := true

		var userCreateErr error
		user, userCreateErr = userQ.CreateUser(ctx, user_db.CreateUserParams{
			Name:         req.Name,
			Email:        req.Email,
			PhoneNumber:  req.PhoneNumber,
			AuthProvider: "Local",
			PasswordHash: passwordHash,
			PasswordAlgo: "BCRYPT",
			IsActive:     isActive,
			IsVerified:   isVerified,
			UserType:     strings.ToUpper(req.UserType),
			Gender:       common.StringToText(req.Gender),
		})
		if userCreateErr != nil {
			return userCreateErr
		}

		// Handle Profile Creation
		if strings.ToUpper(req.UserType) == auth.RoleStudent {
			batchYear := pgtype.Int4{Int32: 0, Valid: false}
			if req.BatchYear > 0 {
				batchYear = pgtype.Int4{Int32: req.BatchYear, Valid: true}
			}

			_, err := userQ.CreateStudent(ctx, user_db.CreateStudentParams{
				UserID:    user.ID,
				RegID:     req.RegID,
				BatchYear: batchYear,
			})
			if err != nil {
				return err
			}
		} else if strings.ToUpper(req.UserType) == auth.RoleEmployee {
			_, err := userQ.CreateEmployee(ctx, user.ID)
			if err != nil {
				return err
			}
		}

		// Enqueue the "Account Created" email with the raw password
		err = s.jobs.Enqueue(ctx, "SEND_ACCOUNT_CREATED_EMAIL", worker.AccountCreatedPayload{
			Email:    req.Email,
			Name:     req.Name,
			Password: password,
		})
		if err != nil {
			return err
		}

		return nil
	})

	if err != nil {
		if strings.Contains(err.Error(), "duplicate key value") {
			return nil, commonerrors.ErrEmailTaken
		}
		return nil, translateDBError(err)
	}

	return mapCreateUserRowToUser(user), nil
}

func GenerateRandomPassword(length int) string {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789!@#$%^&*"
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return "DefaultPass123!" // Fallback
	}
	for i := range b {
		b[i] = charset[int(b[i])%len(charset)]
	}
	return string(b)
}

func (s *Service) DeleteUser(ctx context.Context, userID uuid.UUID) error {
	err := s.userQ.DeleteUser(ctx, userID)
	if err != nil {
		if pgErr, ok := err.(*pgconn.PgError); ok && pgErr.Code == "23503" {
			return commonerrors.New("USER_HAS_DATA", http.StatusConflict, "Cannot delete user: User has associated tickets or transactions.")
		}
		return translateDBError(err)
	}
	return nil
}
