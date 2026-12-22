import assert from 'node:assert/strict';
import { describe, expect, it } from 'vitest';
import { AppError, AuthErrorCode, extractAPIError, getErrorMessage } from './errors';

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
