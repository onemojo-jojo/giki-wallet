import { afterEach, describe, expect, it, vi } from "vitest"
import { cleanup, render, screen, waitFor } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { MemoryRouter } from "react-router-dom"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import axios from "@/lib/axios"
import { WalletProvider } from "@/context/WalletContext"
import { useAuthStore } from "@/shared/stores/authStore"
import PaymentResultPage from "@/client/modules/wallet/pages/PaymentResultPage"
import { HomePage } from "./HomePage"

vi.mock("@/lib/axios", () => ({ default: { get: vi.fn() }, apiClient: {} }))
vi.mock("@/client/modules/wallet/pages/WalletPage", () => ({ WalletPage: () => null }))

const onTopUp = vi.fn()

const renderWithBanner = (ui: React.ReactNode, enabled: boolean) => {
    vi.mocked(axios.get).mockResolvedValue({ data: { enabled } })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
        <QueryClientProvider client={client}>
            <MemoryRouter>
                <WalletProvider onHistoryClick={vi.fn()} onTopUpClick={onTopUp} onMyTicketsClick={vi.fn()} onMyAccountClick={vi.fn()}>
                    {ui}
                </WalletProvider>
            </MemoryRouter>
        </QueryClientProvider>
    )
    return client
}

const signIn = () => useAuthStore.setState({ user: { id: "u1" } as unknown as ReturnType<typeof useAuthStore.getState>["user"] })

describe("top-up links during a JazzCash outage", () => {
    afterEach(() => {
        cleanup()
        vi.clearAllMocks()
        useAuthStore.setState({ user: null })
    })

    it("explains the outage and disables only the top-up tile", async () => {
        signIn()
        renderWithBanner(<HomePage />, true)

        expect(await screen.findByRole("status")).toHaveTextContent("You can still book tickets")
        expect(screen.getByRole("button", { name: /Top up/ })).toBeDisabled()
        expect(screen.getByRole("button", { name: /Transport/ })).toBeEnabled()
        expect(screen.getByRole("button", { name: /Tickets/ })).toBeEnabled()
    })

    it("keeps the top-up tile working when there is no outage", async () => {
        signIn()
        const client = renderWithBanner(<HomePage />, false)
        await waitFor(() => expect(client.getQueryState(["jazzcash-banner"])?.status).toBe("success"))

        expect(screen.queryByRole("status")).not.toBeInTheDocument()
        await userEvent.click(screen.getByRole("button", { name: /Top up/ }))
        expect(onTopUp).toHaveBeenCalledTimes(1)
    })

    it("does not call the signed-in endpoint for visitors", () => {
        renderWithBanner(<HomePage />, true)
        expect(axios.get).not.toHaveBeenCalled()
    })

    it("disables the payment result page link to top-ups", async () => {
        renderWithBanner(<PaymentResultPage />, true)
        expect(await screen.findByRole("button", { name: "Top-ups unavailable" })).toBeDisabled()
        expect(screen.getByRole("button", { name: "Back to Home" })).toBeEnabled()
    })
})
