import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { toast } from "sonner"
import { apiClient } from "@/lib/axios"
import { UsersPage } from "./pages/UsersPage"
import { useUserStore } from "./store"
import type { User } from "./schema"

vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }))

const employee = (name: string, over: Partial<User> = {}): User => ({
    id: name, name, email: `${name}@giki.edu.pk`, phone_number: null, user_type: "EMPLOYEE",
    is_active: false, is_verified: false, created_at: "", updated_at: "", ...over,
})

let listed: User[]
let action: { status: number; body: unknown }
let requests: string[]

beforeEach(() => {
    vi.clearAllMocks()
    requests = []
    action = { status: 200, body: { success: true, data: null } }
    useUserStore.setState(useUserStore.getInitialState(), true)
    vi.stubGlobal("confirm", vi.fn(() => true))
    apiClient.defaults.adapter = async (config) => {
        requests.push(`${config.method} ${config.url}`)
        const list = { data: listed, total_count: listed.length, page: 1, page_size: 20 }
        const { status, body } =
            config.method === "post" ? action : { status: 200, body: { success: true, data: list } }
        const response = { data: body, status, statusText: "", headers: {}, config }
        if (status >= 400) {
            const { AxiosError } = await import("axios")
            throw new AxiosError("failed", "ERR_BAD_REQUEST", config, null, response)
        }
        return response
    }
})

afterEach(() => {
    cleanup()
    vi.unstubAllGlobals()
})

const open = async (...users: User[]) => {
    listed = users
    render(<UsersPage />)
    await screen.findByText(users[0].name)
}
const posts = () => requests.filter((request) => request.startsWith("post "))

describe("employee approval actions", () => {
    it("offers Reject only before approval, whatever the case of the role", async () => {
        await open(employee("pending", { user_type: "employee" }))
        expect(screen.getByText("Pending approval")).toBeInTheDocument()
        expect(screen.getByTitle("Reject Employee")).toBeInTheDocument()
        expect(screen.getByTitle("Approve Employee")).toBeInTheDocument()
    })

    it("offers only Approve while an approved employee has not verified their email", async () => {
        await open(employee("approved", { is_active: true }))
        expect(screen.getByText("Awaiting verification")).toBeInTheDocument()
        expect(screen.queryByTitle("Reject Employee")).not.toBeInTheDocument()
        expect(screen.getByTitle("Approve Employee")).toBeInTheDocument()
    })

    it("offers neither for verified employees and students", async () => {
        await open(
            employee("verified", { is_active: true, is_verified: true }),
            employee("student", { user_type: "STUDENT" })
        )
        expect(screen.queryByTitle("Reject Employee")).not.toBeInTheDocument()
        expect(screen.queryByTitle("Approve Employee")).not.toBeInTheDocument()
    })

    it("removes a rejected employee from the list", async () => {
        await open(employee("pending"), employee("other", { is_active: true, is_verified: true }))
        fireEvent.click(screen.getByTitle("Reject Employee"))
        await waitFor(() => expect(screen.queryByText("pending")).not.toBeInTheDocument())
        expect(posts()).toEqual(["post /admin/users/pending/reject"])
        expect(useUserStore.getState().pagination.totalCount).toBe(1)
        expect(toast.success).toHaveBeenCalledTimes(1)
    })

    it("does nothing when the admin does not confirm", async () => {
        vi.stubGlobal("confirm", vi.fn(() => false))
        await open(employee("pending"))
        fireEvent.click(screen.getByTitle("Reject Employee"))
        expect(posts()).toEqual([])
    })

    it.each([
        ["USER_HAS_RECORDS", /needs a separate review/],
        ["ALREADY_APPROVED", /Deactivate the account first/],
    ])("shows why a rejection was blocked (%s) and refreshes the list", async (code, message) => {
        action = { status: 409, body: { success: false, error: { code, message: "" } } }
        await open(employee("pending"))
        listed = [employee("pending", { is_active: true })]
        fireEvent.click(screen.getByTitle("Reject Employee"))
        await screen.findByText("Awaiting verification")
        expect(toast.error).toHaveBeenCalledWith(expect.stringMatching(message))
        expect(toast.success).not.toHaveBeenCalled()
    })
})
