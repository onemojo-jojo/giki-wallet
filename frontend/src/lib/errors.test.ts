import assert from 'node:assert/strict';
import { describe, expect, it } from 'vitest';
import { AppError, AuthErrorCode, extractAPIError, getErrorMessage, normalizeRefreshFailure } from './errors';

function axiosEnvelope(status: number, code: string, message: string) {
    return {
        response: {
            status,
            data: {
                success: false,
                error: { code, message },
                meta: { request_id: 'req-1' },
            },
        },
        message: `Request failed with status code ${status}`,
    };
}

describe('getErrorMessage', () => {
    it('preserves the trip capacity conflict message', () => {
        const error = axiosEnvelope(
            409,
            'CONFLICT',
            'cannot reduce capacity below sold tickets count (12)',
        );

        assert.equal(
            getErrorMessage(error),
            'cannot reduce capacity below sold tickets count (12)',
        );
    });

    it('preserves the capacity conflict message from an interceptor-style AppError', () => {
        const interceptorError = extractAPIError(
            axiosEnvelope(
                409,
                'CONFLICT',
                'cannot reduce capacity below sold tickets count (12)',
            ),
        );

        assert.equal(interceptorError.code, 'CONFLICT');
        assert.equal(interceptorError.statusCode, 409);
        assert.equal(
            getErrorMessage(interceptorError),
            'cannot reduce capacity below sold tickets count (12)',
        );
    });

    it('shows the mapped expired reset-token message', () => {
        const error = axiosEnvelope(
            400,
            'VERIFICATION_TOKEN_EXPIRED',
            'Verification token has expired',
        );

        assert.equal(getErrorMessage(error), 'The verification link has expired');
    });

    it('retains the mapped invalid reset-token message', () => {
        const error = axiosEnvelope(
            400,
            'INVALID_VERIFICATION_TOKEN',
            'Invalid verification token',
        );

        assert.equal(getErrorMessage(error), 'The verification link is invalid');
    });

    it('preserves an actionable INVALID_INPUT backend message', () => {
        const error = axiosEnvelope(
            400,
            'INVALID_INPUT',
            'booking open offset must be greater than close offset',
        );

        assert.equal(
            getErrorMessage(error),
            'booking open offset must be greater than close offset',
        );
    });

    it('hides raw internal 500 messages behind a generic fallback', () => {
        const error = axiosEnvelope(500, 'INTERNAL_ERROR', 'pq: relation does not exist');
        const message = getErrorMessage(error);

        assert.equal(message, 'An unexpected error occurred. Please try again.');
        assert.equal(message.includes('pq: relation does not exist'), false);
    });

    it('hides HTML 5xx proxy responses behind a generic fallback', () => {
        const error = {
            isAxiosError: true,
            response: {
                status: 502,
                data: '<html>bad gateway</html>',
            },
            message: 'Request failed with status code 502',
        };
        const extracted = extractAPIError(error);
        const message = getErrorMessage(error);

        assert.equal(extracted.statusCode, 502);
        assert.equal(message, 'An unexpected error occurred. Please try again.');
        assert.equal(message.includes('<html>'), false);
        assert.equal(message.includes('bad gateway'), false);
    });

    it('keeps the mapped GATEWAY_UNAVAILABLE message for 5xx responses', () => {
        const error = axiosEnvelope(
            502,
            'GATEWAY_UNAVAILABLE',
            'Payment gateway is currently unavailable',
        );

        assert.equal(
            getErrorMessage(error),
            'Payment service is busy. Please try again later',
        );
    });

    it('explains a reused payment key without showing backend text', () => {
        const error = { response: { status: 409, data: { success: false, error: { code: 'DUPLICATE_IDEMPOTENCY_KEY', message: 'raw backend text' } } } };
        expect(getErrorMessage(error)).toBe(
            'These payment details do not match your earlier request. Please check your balance, then start a new top-up'
        );
    });

    it('explains the outage for TOPUPS_UNAVAILABLE without showing backend text', () => {
        const error = { response: { status: 503, data: { success: false, error: { code: 'TOPUPS_UNAVAILABLE', message: 'raw backend text' } } } };
        expect(getErrorMessage(error)).toBe(
            'JazzCash is currently down, so top-ups are unavailable. You can still book tickets if you have enough balance in your wallet.'
        );
    });

    it('retains the original AppError code and status', () => {
        const original = new AppError(
            'CONFLICT',
            'cannot reduce capacity below sold tickets count (12)',
            409,
        );
        const extracted = extractAPIError(original);

        assert.equal(extracted, original);
        assert.equal(extracted.code, 'CONFLICT');
        assert.equal(extracted.statusCode, 409);
        assert.notEqual(extracted.code, 'CLIENT_ERROR');
    });

    it('keeps mapped authentication and booking messages', () => {
        assert.equal(
            getErrorMessage(axiosEnvelope(401, 'INVALID_CREDENTIALS', 'Invalid email or password')),
            'Invalid email or password',
        );
        assert.equal(
            getErrorMessage(axiosEnvelope(409, 'TRIP_FULL', 'Trip is full')),
            'Sorry, this trip is fully booked',
        );
        assert.equal(
            getErrorMessage(axiosEnvelope(409, 'HOLD_EXPIRED', 'Hold has expired')),
            'Reservation expired. Please try again',
        );
    });

    it('hides duplicate-key PostgreSQL details on a 409 CONFLICT', () => {
        const error = axiosEnvelope(
            409,
            'CONFLICT',
            'ERROR: duplicate key value violates unique constraint users_email_key',
        );
        const message = getErrorMessage(error);

        assert.equal(message, 'The request could not be completed at this time');
        assert.equal(message.includes('duplicate key'), false);
        assert.equal(message.includes('users_email_key'), false);
    });

    it('hides foreign-key constraint details on a 409 CONFLICT', () => {
        const error = axiosEnvelope(
            409,
            'CONFLICT',
            'ERROR: update or delete on table trips violates foreign key constraint holds_trip_id_fkey',
        );
        const extracted = extractAPIError(error);
        const message = getErrorMessage(error);

        assert.equal(extracted.statusCode, 409);
        assert.equal(message.includes('foreign key'), false);
        assert.equal(message.includes('holds_trip_id_fkey'), false);
        assert.equal(message.includes('table trips'), false);
        assert.equal(message, 'The request could not be completed at this time');
    });

    it('still preserves legitimate capacity and trip-delete conflict messages', () => {
        assert.equal(
            getErrorMessage(
                axiosEnvelope(409, 'CONFLICT', 'cannot reduce capacity below sold tickets count (12)'),
            ),
            'cannot reduce capacity below sold tickets count (12)',
        );
        assert.equal(
            getErrorMessage(
                axiosEnvelope(
                    409,
                    'CONFLICT',
                    'Cannot delete trip: dependent records exist (e.g. holds/stops). Please cancel instead.',
                ),
            ),
            'Cannot delete trip: dependent records exist (e.g. holds/stops). Please cancel instead.',
        );
        assert.equal(
            getErrorMessage(
                axiosEnvelope(
                    409,
                    'USER_HAS_DATA',
                    'Cannot delete user: User has associated tickets or transactions.',
                ),
            ),
            'Cannot delete user: User has associated tickets or transactions.',
        );
        assert.equal(
            getErrorMessage(axiosEnvelope(400, 'INVALID_INPUT', 'Invalid input data')),
            'Invalid input data',
        );
    });

    it('hides remaining internal database and driver messages on generic 4xx errors', () => {
        const unsafeMessages = [
            'null value in column "email" of relation "users" violates not-null constraint',
            'invalid input syntax for type uuid: "abc"',
            'sql: Scan error on column index 0, name "id": converting NULL to string is unsupported',
            'conn closed',
            'permission denied for table users',
            'sorry, too many clients already',
            'canceling statement due to statement timeout',
            'could not obtain lock on row in relation trips',
            '23505',
            'null value in column "trip_id" violates not-null constraint',
            'invalid input syntax for type integer: "x"',
            'sql: converting NULL to string is unsupported',
            'driver: bad connection',
            'permission denied for relation wallets',
            'pq: sorry, too many clients already',
            'canceling statement due to user request',
            'could not obtain lock on relation tickets',
            '22P02',
            '08006',
            'failed to execute query',
            'Failed to execute query',
            'failed to execute query: timeout',
            'undefined_table',
            'UNDEFINED_TABLE',
            'undefined_column',
            'no rows in result set',
            'No rows in result set',
            'sql: no rows in result set',
            'unexpected EOF',
            'Unexpected EOF',
            'unexpected message',
            'Unexpected message',
            'unexpected message type',
            'failed to receive message',
            'server closed the connection unexpectedly',
        ];

        for (const unsafeMessage of unsafeMessages) {
            const conflictMessage = getErrorMessage(axiosEnvelope(409, 'CONFLICT', unsafeMessage));
            const invalidInputMessage = getErrorMessage(axiosEnvelope(400, 'INVALID_INPUT', unsafeMessage));

            assert.equal(conflictMessage, 'The request could not be completed at this time');
            assert.equal(invalidInputMessage, 'Please check your input and try again');
            assert.equal(conflictMessage.includes(unsafeMessage), false);
            assert.equal(invalidInputMessage.includes(unsafeMessage), false);
        }
    });

    it('does not classify a network error without a response as HTTP 500', () => {
        const error = {
            isAxiosError: true,
            code: 'ERR_NETWORK',
            message: 'Network Error',
            response: undefined,
        };
        const extracted = extractAPIError(error);

        assert.equal(extracted.statusCode === 500, false);
        assert.equal(extracted.code, 'NETWORK_ERROR');
        assert.equal(getErrorMessage(error), 'Network Error');
    });

    it('returns a safe timeout message when the request has no response', () => {
        const error = {
            isAxiosError: true,
            code: 'ECONNABORTED',
            message: 'timeout of 60000ms exceeded',
            response: undefined,
        };
        const extracted = extractAPIError(error);

        assert.equal(extracted.statusCode === 500, false);
        assert.equal(extracted.code, 'ECONNABORTED');
        assert.equal(getErrorMessage(error), 'The request timed out. Please try again.');
        assert.equal(getErrorMessage(error).includes('60000ms'), false);
    });

    it('retains cancellation identity for aborted requests', () => {
        const error = {
            isAxiosError: true,
            code: 'ERR_CANCELED',
            name: 'CanceledError',
            message: 'canceled',
            response: undefined,
        };
        const extracted = extractAPIError(error);

        assert.equal(extracted.code, 'ERR_CANCELED');
        assert.equal(extracted.statusCode === 500, false);
        assert.equal(getErrorMessage(error), 'canceled');
    });

    it('prevents an interceptor-style 500 AppError from exposing raw SQL text', () => {
        const interceptorError = extractAPIError(
            axiosEnvelope(500, 'INTERNAL_ERROR', 'pq: relation does not exist'),
        );
        const message = getErrorMessage(interceptorError);

        assert.equal(interceptorError.statusCode, 500);
        assert.equal(interceptorError.code, 'INTERNAL_ERROR');
        assert.equal(message, 'An unexpected error occurred. Please try again.');
        assert.equal(message.includes('pq: relation does not exist'), false);
        assert.equal(interceptorError.message.includes('pq: relation does not exist'), false);
    });

    it('keeps mapped messages for actual 5xx payment and refund errors', () => {
        assert.equal(
            getErrorMessage(
                axiosEnvelope(502, 'GATEWAY_UNAVAILABLE', 'Payment gateway is currently unavailable'),
            ),
            'Payment service is busy. Please try again later',
        );
        assert.equal(
            getErrorMessage(axiosEnvelope(500, 'REFUND_FAILED', 'Failed to process refund')),
            'Refund failed. Please contact support',
        );
    });
});

describe("extractAPIError", () => {
    it("maps API error codes to user-facing messages", () => {
        const err = extractAPIError({
            response: {
                status: 401,
                data: {
                    error: { code: AuthErrorCode.INVALID_CREDENTIALS, message: "raw" },
                    meta: { request_id: "req-1" },
                },
            },
        })

        expect(err).toBeInstanceOf(AppError)
        expect(err.code).toBe(AuthErrorCode.INVALID_CREDENTIALS)
        expect(err.getUserMessage()).toBe("Invalid email or password")
        expect(err.requestId).toBe("req-1")
    })

    it("wraps generic Error values", () => {
        const err = extractAPIError(new Error("network down"))
        expect(err.code).toBe("CLIENT_ERROR")
        expect(err.message).toBe("network down")
    })
})

describe("getErrorMessage", () => {
    it("returns mapped message for API errors", () => {
        const message = getErrorMessage({
            response: {
                status: 403,
                data: {
                    error: { code: "FORBIDDEN", message: "nope" },
                    meta: { request_id: "req-2" },
                },
            },
        })
        expect(message).toBe("You do not have permission to perform this action")
    })
})

describe('backend message allowlist', () => {
    const CONFLICT_FALLBACK = 'The request could not be completed at this time';
    const INVALID_INPUT_FALLBACK = 'Please check your input and try again';
    const GENERIC_FALLBACK = 'An unexpected error occurred. Please try again.';

    // Checks both the raw axios error and the AppError the interceptor passes on
    function expectShown(status: number, code: string, message: string, shown: string) {
        const appError = extractAPIError(axiosEnvelope(status, code, message));
        expect(appError.message).toBe(shown);
        expect(getErrorMessage(appError)).toBe(shown);
        expect(getErrorMessage(axiosEnvelope(status, code, message))).toBe(shown);
        expect(getErrorMessage(new AppError(code, message, status))).toBe(shown);
    }

    it('hides a database network error on a 409 CONFLICT', () => {
        expectShown(
            409,
            'CONFLICT',
            'failed to update trip: write tcp 10.0.0.4:5432: broken pipe',
            CONFLICT_FALLBACK,
        );
    });

    it('hides a Go JSON unmarshal error on a 400 INVALID_INPUT', () => {
        expectShown(
            400,
            'INVALID_INPUT',
            'json: cannot unmarshal string into Go struct field UpdateTripRequest.capacity of type int32',
            INVALID_INPUT_FALLBACK,
        );
    });

    it.each([
        ['CONFLICT', 'cannot reduce capacity below sold tickets count (12)'],
        ['CONFLICT', 'cannot reduce capacity below sold tickets count (0)'],
        [
            'CONFLICT',
            'cannot reduce capacity to 32: 30 confirmed ticket(s) and 10 outstanding hold(s) require at least 40 seat(s)',
        ],
        [
            'CONFLICT',
            'Cannot delete trip: dependent records exist (e.g. holds/stops). Please cancel instead.',
        ],
        ['INVALID_INPUT', 'Invalid input data'],
        ['INVALID_INPUT', 'booking open offset must be greater than close offset'],
        ['INVALID_INPUT', 'all user_ids must belong to active student accounts'],
    ])('shows the approved %s message: %s', (code, message) => {
        expectShown(code === 'CONFLICT' ? 409 : 400, code, message, message);
    });

    it.each([
        'cannot reduce capacity below sold tickets count (12): write tcp 10.0.0.4:5432: broken pipe',
        'cannot reduce capacity below sold tickets count (12)\nwrite tcp 10.0.0.4:5432: broken pipe',
        'failed to update trip: cannot reduce capacity below sold tickets count (12)',
        'cannot reduce capacity below sold tickets count (10.0.0.4)',
        'cannot reduce capacity to 32: 30 confirmed ticket(s) and 10 outstanding hold(s) require at least 40 seat(s): write tcp 10.0.0.4:5432: broken pipe',
        'cannot reduce capacity to 10.0.0.4: 30 confirmed ticket(s) and 10 outstanding hold(s) require at least 40 seat(s)',
    ])('hides an approved message with internal details added: %j', (message) => {
        expectShown(409, 'CONFLICT', message, CONFLICT_FALLBACK);
    });

    it('does not accept an approved message under a different code or on a 5xx', () => {
        const capacity = 'cannot reduce capacity below sold tickets count (12)';
        expectShown(400, 'INVALID_INPUT', capacity, INVALID_INPUT_FALLBACK);
        expectShown(400, 'INVALID_REQUEST', capacity, GENERIC_FALLBACK);
        expectShown(500, 'CONFLICT', capacity, CONFLICT_FALLBACK);
    });

    it('uses the generic message for an unknown code', () => {
        expectShown(400, 'INVALID_REQUEST', 'write tcp 10.0.0.4:5432: broken pipe', GENERIC_FALLBACK);
    });

    it('does not trust a backend error that reuses a browser error code', () => {
        expectShown(400, 'CLIENT_ERROR', 'write tcp 10.0.0.4:5432: broken pipe', GENERIC_FALLBACK);
    });

    it.each([
        ['without an error code', { error: { message: 'write tcp 10.0.0.4:5432: broken pipe' } }],
        ['without an error envelope', 'write tcp 10.0.0.4:5432: broken pipe'],
    ])('uses the generic message for a 4xx %s', (_case, data) => {
        const error = { response: { status: 400, data }, message: 'Request failed with status code 400' };
        const appError = extractAPIError(error);
        expect(appError.statusCode).toBe(400);
        expect(appError.message).toBe(GENERIC_FALLBACK);
        expect(getErrorMessage(appError)).toBe(GENERIC_FALLBACK);
    });

    it.each([
        ['INVALID_REFRESH_TOKEN', 'Your session has expired. Please log in again'],
        ['DATABASE_ERROR', "We couldn't refresh your session. Please try again."],
    ])('explains a refresh that failed with %s', (code, shown) => {
        const error = { ...axiosEnvelope(401, code, 'internal detail'), config: { url: '/auth/refresh' } };

        expect(getErrorMessage(normalizeRefreshFailure(error))).toBe(shown);
    });

    it.each([
        [400, 'CAPTCHA_REQUIRED', 'Security verification is required. Please complete the challenge and try again.'],
        [403, 'CAPTCHA_FAILED', 'Security verification failed. Please try again.'],
        [403, 'CAPTCHA_INVALID', 'Security verification is invalid or expired. Please try again.'],
        [401, 'INVALID_REFRESH_TOKEN', 'Your session has expired. Please log in again'],
        [401, 'REFRESH_TOKEN_EXPIRED', 'Your session has expired. Please log in again'],
        [409, 'EMAIL_TAKEN', 'Email address is already in use'],
        [400, 'STUDENT_EMAIL_AS_EMPLOYEE', 'Student emails must register as Student, not Employee'],
        [400, 'NOT_AN_EMPLOYEE', 'User is not an employee'],
        [400, 'ALREADY_VERIFIED', 'User is already verified'],
        [409, 'USER_HAS_DATA', 'Cannot delete user: User has associated tickets or transactions.'],
        [409, 'TRIP_NOT_OPEN', 'Trip is not open for booking'],
        [403, 'BUS_TYPE_MISMATCH', 'This trip is not available for your account type'],
        [409, 'TRIP_HAS_BOOKINGS', 'Cannot delete trip with active bookings'],
        [400, 'MISSING_TRIP_IDS', 'At least one trip ID is required for export'],
        [400, 'INVALID_RATING', 'Rating must be between 1 and 5'],
        [503, 'SESSION_REFRESH_FAILED', "We couldn't refresh your session. Please try again."],
        [200, 'UNEXPECTED_HTML_RESPONSE', 'The server returned an unexpected response. Please try again.'],
    ])('uses fixed text for %i %s', (status, code, shown) => {
        expectShown(status, code, 'write tcp 10.0.0.4:5432: broken pipe', shown);
    });
});
