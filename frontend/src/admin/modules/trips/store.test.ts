import { beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { apiClient } from "@/lib/axios"
import { useTripCreateStore } from "./store"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), warning: vi.fn(), error: vi.fn() } }))

let reply: { status: number; body: unknown }
let requests: string[]

beforeEach(() => {
    vi.clearAllMocks()
    requests = []
    apiClient.defaults.adapter = async (config) => {
        requests.push(`${config.method} ${config.url}`)
        const { status, body } =
            config.method === "patch" ? reply : { status: 200, body: { success: true, data: [] } }
        const response = { data: body, status, statusText: "", headers: {}, config }
        if (status >= 400) {
            const { AxiosError } = await import("axios")
            throw new AxiosError("failed", "ERR_BAD_RESPONSE", config, null, response)
        }
        return response
    }
})

const update = (updated: number) => {
    reply = { status: 200, body: { success: true, data: { message: "", updated } } }
    return useTripCreateStore.getState().batchUpdateTripManualStatus(["a", "b", "c"], "OPEN")
}
const refreshed = () => requests.some((request) => request.startsWith("get "))

describe("batch trip status message", () => {
    it("shows the full count when every trip was updated", async () => {
        expect(await update(3)).toBe(true)
        expect(toast.success).toHaveBeenCalledWith("3 trip(s) updated!")
        expect(toast.warning).not.toHaveBeenCalled()
    })

    it("warns with the server's count when only some trips were updated", async () => {
        expect(await update(1)).toBe(true)
        expect(toast.warning).toHaveBeenCalledWith(
            "1 of 3 trips updated. The rest were cancelled or no longer exist."
        )
        expect(toast.success).not.toHaveBeenCalled()
        await vi.waitFor(() => expect(refreshed()).toBe(true))
    })

    it("does not claim success when nothing was updated", async () => {
        expect(await update(0)).toBe(false)
        expect(toast.error).toHaveBeenCalledWith(
            "No trips were updated. They were cancelled or no longer exist."
        )
        expect(toast.success).not.toHaveBeenCalled()
        await vi.waitFor(() => expect(refreshed()).toBe(true))
    })

    it("reports a failed request as an error", async () => {
        reply = { status: 500, body: { success: false, error: { code: "DB", message: "Database error" } } }
        const { batchUpdateTripManualStatus } = useTripCreateStore.getState()
        expect(await batchUpdateTripManualStatus(["a"], "OPEN")).toBe(false)
        expect(toast.error).toHaveBeenCalledTimes(1)
        expect(toast.success).not.toHaveBeenCalled()
    })
})
