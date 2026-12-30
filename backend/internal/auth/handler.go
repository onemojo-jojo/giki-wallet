package auth

import (
	"context"
	"encoding/json"
	std_errors "errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hash-walker/giki-wallet/internal/audit"
	"github.com/hash-walker/giki-wallet/internal/common"
	commonerrors "github.com/hash-walker/giki-wallet/internal/common/errors"
	"github.com/hash-walker/giki-wallet/internal/middleware"
	"github.com/hash-walker/giki-wallet/internal/turnstile"
)

type loginCredentialService interface {
	Login(ctx context.Context, params LoginParams) (*LoginResult, error)
}

type refreshTokenService interface {
	RefreshToken(ctx context.Context, refreshToken string) (*TokenPairs, error)
}

type Handler struct {
	service                *Service
	loginSvc               loginCredentialService
	refreshSvc             refreshTokenService
	audit                  *audit.Service
	turnstile              turnstile.Verifier
	refreshTokenCookiePath string
}

const (
	refreshTokenCookieName = "refresh_token"
	refreshTokenMaxAge     = 60 * 24 * 60 * 60
)

func NewHandler(service *Service, audit *audit.Service, refreshTokenCookiePath string, verifier turnstile.Verifier) *Handler {
	return &Handler{
		service:                service,
		loginSvc:               service,
		refreshSvc:             service,
		audit:                  audit,
		turnstile:              verifier,
		refreshTokenCookiePath: refreshTokenCookiePath,
	}
}

func (h *Handler) setRefreshTokenCookie(w http.ResponseWriter, token string, maxAge int) {
	path := h.refreshTokenCookiePath
	if path == "" {
		path = "/auth/refresh"
	}

	http.SetCookie(w, &http.Cookie{
		Name:     refreshTokenCookieName,
		Value:    token,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

func (h *Handler) clearRefreshTokenCookie(w http.ResponseWriter) {
	h.setRefreshTokenCookie(w, "", -1)
}

// Authenticate is a middleware that validates the JWT token
func (h *Handler) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := middleware.GetRequestID(r.Context())

		userID, userRole, err := h.validateRequest(r)
		if err != nil {
			middleware.HandleError(w, err, requestID)
			return
		}

		ctx := WithUser(r.Context(), userID, userRole)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireLogin redirects to a specified path if authentication fails
func (h *Handler) RequireLogin(redirectOnFail string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID, userRole, err := h.validateRequest(r)
			if err != nil {
				http.Redirect(w, r, redirectOnFail, http.StatusFound)
				return
			}

			ctx := WithUser(r.Context(), userID, userRole)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func (h *Handler) validateRequest(r *http.Request) (uuid.UUID, string, error) {
	tokenString, err := getTokenFromRequest(r)
	if err != nil {
		return uuid.Nil, "", err
	}

	claims, err := ValidateJWT(tokenString, h.service.jwtSecret)
	if err != nil {
		return uuid.Nil, "", err
	}

	userID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return uuid.Nil, "", commonerrors.Wrap(ErrInvalidToken, err)
	}

	return userID, claims.UserType, nil
}

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())

	var params LoginParams

	if r.Body == nil {
		middleware.HandleError(w, commonerrors.ErrMissingRequestBody, requestID)
		return
	}

	if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		middleware.HandleError(w, commonerrors.Wrap(commonerrors.ErrInvalidJSON, err), requestID)
		return
	}

	if params.Email == "" || params.Password == "" {
		middleware.HandleError(w, commonerrors.ErrMissingField.WithDetails("fields", "email, password"), requestID)
		return
	}

	// Capture IP and User Agent
	ip := common.GetClientIP(r)
	userAgent := r.UserAgent()

	if h.turnstile == nil {
		middleware.HandleError(w, commonerrors.ErrInternal, requestID)
		return
	}

	if err := h.turnstile.Verify(r.Context(), params.TurnstileToken, ip, turnstile.LoginAction); err != nil {
		if h.audit != nil {
			_ = h.audit.LogSecurityEvent(r.Context(), audit.Event{
				Action:    audit.ActionLoginCaptcha,
				Details:   map[string]interface{}{"email": params.Email, "code": captchaFailureCode(err)},
				IPAddress: ip,
				UserAgent: userAgent,
				Status:    audit.StatusFailure,
			})
		}
		middleware.HandleError(w, err, requestID)
		return
	}

	// 1. Log Attempt
	if h.audit != nil {
		_ = h.audit.LogSecurityEvent(r.Context(), audit.Event{
			Action:    audit.ActionLoginAttempt,
			Details:   map[string]interface{}{"email": params.Email},
			IPAddress: ip,
			UserAgent: userAgent,
			Status:    audit.StatusSuccess,
		})
	}

	loginSvc := h.loginSvc
	if loginSvc == nil {
		loginSvc = h.service
	}

	res, err := loginSvc.Login(r.Context(), params)

	if err != nil {
		// 2. Log Failure
		if h.audit != nil {
			_ = h.audit.LogSecurityEvent(r.Context(), audit.Event{
				Action:    audit.ActionLoginFailure,
				Details:   map[string]interface{}{"email": params.Email, "error": err.Error()},
				IPAddress: ip,
				UserAgent: userAgent,
				Status:    audit.StatusFailure,
			})
		}
		middleware.HandleError(w, err, requestID)
		return
	}

	// 3. Log Success
	if h.audit != nil {
		_ = h.audit.LogSecurityEvent(r.Context(), audit.Event{
			ActorID:   &res.User.ID,
			Action:    audit.ActionLoginSuccess,
			TargetID:  &res.User.ID,
			IPAddress: ip,
			UserAgent: userAgent,
			Status:    audit.StatusSuccess,
		})
	}

	h.setRefreshTokenCookie(w, res.Tokens.RefreshToken, refreshTokenMaxAge)

	response := ToLoginResponse(*res)
	common.ResponseWithJSON(w, http.StatusOK, response, requestID)
}

func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())
	userID, _ := GetUserIDFromContext(r.Context())
	ip := common.GetClientIP(r)

	if userID != uuid.Nil {
		_ = h.audit.LogSecurityEvent(r.Context(), audit.Event{
			ActorID:   &userID,
			Action:    audit.ActionLogout,
			IPAddress: ip,
			UserAgent: r.UserAgent(),
			Status:    audit.StatusSuccess,
		})
	}

	h.clearRefreshTokenCookie(w)
	w.WriteHeader(http.StatusNoContent)
	_ = requestID
}

func (h *Handler) Me(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())

	userID, ok := GetUserIDFromContext(r.Context())
	if !ok {
		middleware.HandleError(w, commonerrors.ErrUnauthorized, requestID)
		return
	}

	u, err := h.service.GetUserByID(r.Context(), userID)

	if err != nil {
		middleware.HandleError(w, err, requestID)
		return
	}

	common.ResponseWithJSON(w, http.StatusOK, ToLoginResponse(LoginResult{User: u}), requestID)
}

func (h *Handler) VerifyEmail(w http.ResponseWriter, r *http.Request) {

	requestID := middleware.GetRequestID(r.Context())

	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		middleware.HandleError(w, commonerrors.ErrMissingField.WithDetails("fields", "token"), requestID)
		return
	}

	res, err := h.service.VerifyEmailAndIssueTokens(r.Context(), token)

	if err != nil {
		middleware.HandleError(w, err, requestID)
		return
	}

	h.setRefreshTokenCookie(w, res.Tokens.RefreshToken, refreshTokenMaxAge)

	common.ResponseWithJSON(w, http.StatusOK, ToLoginResponse(*res), requestID)
}

func (h *Handler) RefreshToken(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())

	cookie, err := r.Cookie(refreshTokenCookieName)
	if err != nil || cookie.Value == "" {
		middleware.HandleError(w, ErrInvalidRefreshToken, requestID)
		return
	}

	tokenPair, err := h.refreshSvc.RefreshToken(r.Context(), cookie.Value)
	if err != nil {
		// Keep the cookie on server-side failures: the token may still be valid.
		// A failed commit is the exception. The rotation may have been saved, and sending the
		// old token again would count as reuse and sign the user out on every device.
		var appErr *commonerrors.AppError
		if std_errors.As(err, &appErr) &&
			(appErr.StatusCode == http.StatusUnauthorized || appErr.Code == commonerrors.ErrTransactionCommit.Code) {
			h.clearRefreshTokenCookie(w)
		}
		middleware.HandleError(w, err, requestID)
		return
	}

	h.setRefreshTokenCookie(w, tokenPair.RefreshToken, refreshTokenMaxAge)

	common.ResponseWithJSON(w, http.StatusOK, ToRefreshTokenResponse(*tokenPair), requestID)
}

func (h *Handler) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())
	var req struct {
		Email          string `json:"email"`
		TurnstileToken string `json:"turnstile_token"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.HandleError(w, commonerrors.Wrap(commonerrors.ErrInvalidJSON, err), requestID)
		return
	}

	ip := common.GetClientIP(r)
	if err := turnstile.Check(r.Context(), h.turnstile, req.TurnstileToken, ip, turnstile.ForgotPasswordAction); err != nil {
		if h.audit != nil {
			_ = h.audit.LogSecurityEvent(r.Context(), audit.Event{
				Action:    audit.ActionCaptchaFailure,
				Details:   map[string]interface{}{"email": req.Email, "action": turnstile.ForgotPasswordAction, "code": captchaFailureCode(err)},
				IPAddress: ip,
				UserAgent: r.UserAgent(),
				Status:    audit.StatusFailure,
			})
		}
		middleware.HandleError(w, err, requestID)
		return
	}

	if err := h.service.RequestPasswordReset(r.Context(), req.Email); err != nil {
		// We still log this event for security monitoring
		middleware.HandleError(w, err, requestID)
		return
	}

	common.ResponseWithJSON(w, http.StatusOK, map[string]string{"message": "If an account exists with that email, a password reset link has been sent."}, requestID)
}

func (h *Handler) ResetPassword(w http.ResponseWriter, r *http.Request) {
	requestID := middleware.GetRequestID(r.Context())
	var req struct {
		Token          string `json:"token"`
		Password       string `json:"password"`
		TurnstileToken string `json:"turnstile_token"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.HandleError(w, commonerrors.Wrap(commonerrors.ErrInvalidJSON, err), requestID)
		return
	}

	ip := common.GetClientIP(r)
	if err := turnstile.Check(r.Context(), h.turnstile, req.TurnstileToken, ip, turnstile.ResetPasswordAction); err != nil {
		if h.audit != nil {
			_ = h.audit.LogSecurityEvent(r.Context(), audit.Event{
				Action:    audit.ActionCaptchaFailure,
				Details:   map[string]interface{}{"action": turnstile.ResetPasswordAction, "code": captchaFailureCode(err)},
				IPAddress: ip,
				UserAgent: r.UserAgent(),
				Status:    audit.StatusFailure,
			})
		}
		middleware.HandleError(w, err, requestID)
		return
	}

	if err := h.service.ResetPassword(r.Context(), req.Token, req.Password); err != nil {
		middleware.HandleError(w, err, requestID)
		return
	}

	common.ResponseWithJSON(w, http.StatusOK, map[string]string{"message": "Password has been reset successfully."}, requestID)
}

func captchaFailureCode(err error) string {
	var appErr *commonerrors.AppError
	if std_errors.As(err, &appErr) {
		return appErr.Code
	}
	return "CAPTCHA_FAILED"
}

func setRefreshTokenCookie(w http.ResponseWriter, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:  "refresh_token",
		Value: token,
		// Path must match the browser-visible URL, not the backend-internal path.
		// Nginx strips /api/ before proxying, so the backend sees /auth/refresh,
		// but the browser sees /api/auth/refresh. Using /api/auth/refresh ensures
		// the cookie is scoped correctly and sent only to this one endpoint.
		Path:     "/api/auth/refresh",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		// SameSite=Lax (not Strict): Strict can suppress the cookie on same-site
		// navigations in some browsers. Lax is the correct mode for refresh tokens.
		SameSite: http.SameSiteLaxMode,
	})
}
