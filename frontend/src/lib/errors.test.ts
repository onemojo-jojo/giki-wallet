import { describe, expect, it } from "vitest"
import { AppError, AuthErrorCode, extractAPIError, getErrorMessage } from "./errors"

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