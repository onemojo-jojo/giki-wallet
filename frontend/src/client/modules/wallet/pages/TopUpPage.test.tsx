import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { act, cleanup, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import axios from "@/lib/axios"
import { AppError } from "@/lib/errors"
import { getTransactionStatus, topUp } from "../api"
import { useWalletModuleStore } from "../store"
import TopUpPage from "./TopUpPage"

vi.mock("@/lib/axios", () => ({ default: { get: vi.fn() } }))
vi.mock("../api", () => ({
    getBalance: vi.fn().mockResolvedValue({ balance: 0, currency: "PKR" }),
    getHistory: vi.fn(),
    topUp: vi.fn(),
    getTransactionStatus: vi.fn(),
}))

const mockBanner = (banner: () => Promise<unknown>) => {
    vi.mocked(axios.get).mockImplementation((url) =>
        url === "/payment/jazzcash-banner" ? banner() : Promise.resolve({ data: { max_limit_paisa: 80000 } })
    )
}

const renderPage = () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
        <QueryClientProvider client={client}>
            <MemoryRouter>
                <TopUpPage />
            </MemoryRouter>
        </QueryClientProvider>
    )
    return client
}

const bannerText = "JazzCash is currently down, so top-ups are unavailable."
const payButton = () => screen.queryByRole("button", { name: "Pay with JazzCash" })
const switchBanner = async (client: QueryClient, enabled: boolean) => {
    mockBanner(() => Promise.resolve({ data: { enabled } }))
    await act(() => client.refetchQueries({ queryKey: ["jazzcash-banner"] }))
}
const submitWalletPayment = async () => {
    await userEvent.type(screen.getByPlaceholderText("Enter amount"), "100")
    await userEvent.type(screen.getByPlaceholderText("03XX-XXXXXXX"), "03001234567")
    await userEvent.type(screen.getByPlaceholderText("XXXXXX"), "123456")
    await userEvent.click(payButton()!)
}

describe("TopUpPage JazzCash banner", () => {
    beforeEach(() => {
        vi.mocked(axios.get).mockReset()
        vi.mocked(topUp).mockReset()
        vi.mocked(getTransactionStatus).mockReset()
        useWalletModuleStore.getState().resetPaymentState()
    })
    afterEach(cleanup)

    it("replaces the top-up form when switched on, and restores it when switched off", async () => {
        mockBanner(() => Promise.resolve({ data: { enabled: true } }))
        const client = renderPage()

        expect(await screen.findByRole("status")).toHaveTextContent(
            "JazzCash is currently down, so top-ups are unavailable. You can still book tickets if you have enough balance in your wallet."
        )
        expect(payButton()).not.toBeInTheDocument()
        expect(screen.queryByPlaceholderText("Enter amount")).not.toBeInTheDocument()

        await switchBanner(client, false)
        await waitFor(() => expect(payButton()).toBeInTheDocument())
        expect(screen.queryByText(bannerText)).not.toBeInTheDocument()
    })

    it("still submits a top-up when switched off", async () => {
        mockBanner(() => Promise.resolve({ data: { enabled: false } }))
        vi.mocked(topUp).mockResolvedValue({ status: "SUCCESS" } as Awaited<ReturnType<typeof topUp>>)
        renderPage()

        await submitWalletPayment()
        expect(await screen.findByText("Payment Successful!")).toBeInTheDocument()
        expect(topUp).toHaveBeenCalledTimes(1)
    })

    it("keeps following a submitted payment when switched on midway", async () => {
        mockBanner(() => Promise.resolve({ data: { enabled: false } }))
        vi.mocked(topUp).mockResolvedValue({ status: "PENDING", txn_ref_no: "T1" } as Awaited<ReturnType<typeof topUp>>)
        vi.mocked(getTransactionStatus).mockResolvedValue({ status: "PENDING", txn_ref_no: "T1" } as Awaited<ReturnType<typeof getTransactionStatus>>)
        const client = renderPage()
        await submitWalletPayment()

        await switchBanner(client, true)
        expect(await screen.findByText(bannerText)).toBeInTheDocument()
        expect(screen.getByText("Waiting for Approval...")).toBeInTheDocument()
        expect(screen.queryByPlaceholderText("Enter amount")).not.toBeInTheDocument()

        vi.mocked(getTransactionStatus).mockResolvedValue({ status: "SUCCESS", txn_ref_no: "T1" } as Awaited<ReturnType<typeof getTransactionStatus>>)
        expect(await screen.findByText("Payment Successful!", {}, { timeout: 4000 })).toBeInTheDocument()
        expect(topUp).toHaveBeenCalledTimes(1)
    })

    it("shows the outage on a stale page once the backend refuses", async () => {
        mockBanner(() => Promise.resolve({ data: { enabled: false } }))
        renderPage()
        mockBanner(() => Promise.resolve({ data: { enabled: true } }))
        vi.mocked(topUp).mockRejectedValue(new AppError("TOPUPS_UNAVAILABLE", "raw", 503))
        await submitWalletPayment()

        expect(await screen.findByText(bannerText)).toBeInTheDocument()
        await userEvent.click(screen.getByRole("button", { name: "Try Again" }))
        expect(payButton()).not.toBeInTheDocument()
    })

    it("is hidden when switched off", async () => {
        mockBanner(() => Promise.resolve({ data: { enabled: false } }))
        const client = renderPage()

        await waitFor(() => expect(client.getQueryState(["jazzcash-banner"])?.status).toBe("success"))
        expect(screen.queryByText(bannerText)).not.toBeInTheDocument()
    })

    it("is hidden when the status cannot be loaded", async () => {
        mockBanner(() => Promise.reject(new Error("offline")))
        const client = renderPage()

        await waitFor(() => expect(client.getQueryState(["jazzcash-banner"])?.status).toBe("error"))
        expect(screen.queryByText(bannerText)).not.toBeInTheDocument()
        expect(screen.getByRole("heading", { name: "Top Up" })).toBeInTheDocument()
    })

    it("hides after a failed refresh and returns once the status loads again", async () => {
        mockBanner(() => Promise.resolve({ data: { enabled: true } }))
        const client = renderPage()
        expect(await screen.findByText(bannerText)).toBeInTheDocument()

        mockBanner(() => Promise.reject(new Error("offline")))
        await act(() => client.refetchQueries({ queryKey: ["jazzcash-banner"] }))
        await waitFor(() => expect(screen.queryByText(bannerText)).not.toBeInTheDocument())

        mockBanner(() => Promise.resolve({ data: { enabled: true } }))
        await act(() => client.refetchQueries({ queryKey: ["jazzcash-banner"] }))
        expect(await screen.findByText(bannerText)).toBeInTheDocument()
    })
})
