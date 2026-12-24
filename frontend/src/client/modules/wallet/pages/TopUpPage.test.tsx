import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { act, cleanup, render, screen, waitFor } from "@testing-library/react"
import { MemoryRouter } from "react-router-dom"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import axios from "@/lib/axios"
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

const bannerText = "JazzCash is currently down."

describe("TopUpPage JazzCash banner", () => {
    beforeEach(() => {
        vi.mocked(axios.get).mockReset()
    })
    afterEach(cleanup)

    it("is shown when switched on, without blocking payments", async () => {
        mockBanner(() => Promise.resolve({ data: { enabled: true } }))
        renderPage()

        expect(await screen.findByText(bannerText)).toBeInTheDocument()
        expect(screen.getByRole("button", { name: "Pay with JazzCash" })).toBeInTheDocument()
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
