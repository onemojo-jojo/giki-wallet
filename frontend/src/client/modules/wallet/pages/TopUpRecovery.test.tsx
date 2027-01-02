import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react"
import { MemoryRouter } from "react-router-dom"
import { QueryClient, QueryClientProvider } from "@tanstack/react-query"
import { AxiosError, type InternalAxiosRequestConfig } from "axios"
import { apiClient } from "@/lib/axios"
import { toast } from "@/lib/toast"
import { bumpAuthSessionGeneration, getAuthSessionGeneration } from "@/shared/session/authSessionGeneration"
import { useAuthStore, type AuthUser } from "@/shared/stores/authStore"
import { forgetCardTopUp, useWalletModuleStore } from "../store"
import TopUpPage from "./TopUpPage"

// These run through the real HTTP client. The adapter answers every request, so nothing
// reaches the network.
type Reply = (config: InternalAxiosRequestConfig) => Promise<unknown>

const ok = (data: unknown): Reply => async (config) =>
    ({ data: { success: true, data, meta: {} }, status: 200, statusText: "", headers: {}, config })
const networkError: Reply = async (config) => {
    throw new AxiosError("Network Error", "ERR_NETWORK", config)
}
const timeoutError: Reply = async (config) => {
    throw new AxiosError("timeout exceeded", "ECONNABORTED", config)
}
const refused = (status: number, code: string): Reply => async (config) => {
    const data = { success: false, error: { code, message: "raw" }, meta: {} }
    throw new AxiosError("refused", "ERR_BAD_RESPONSE", config, null, { data, status, statusText: "", headers: {}, config })
}
const notFound = refused(404, "TRANSACTION_NOT_FOUND")
const payment = (status: string, extra = {}) =>
    ok({ id: "1", txn_ref_no: "T1", status, paymentMethod: "MWALLET", ...extra })

let topUp: Reply, byKey: Reply, byRef: Reply
let requests: InternalAxiosRequestConfig[]
const sent = (path: string) => requests.filter(({ url }) => url!.startsWith(path))
const lookups = () => sent("/payment/status/key/")
const topUps = () => sent("/payment/topup")
const sentKey = (index = 0) => JSON.parse(topUps()[index].data).idempotency_key

const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms))
const open = async () => {
    render(
        <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
            <MemoryRouter><TopUpPage /></MemoryRouter>
        </QueryClientProvider>
    )
    await advance(0)
}
const pay = async () => {
    await open()
    fireEvent.change(screen.getByPlaceholderText("Enter amount"), { target: { value: "100" } })
    fireEvent.change(screen.getByPlaceholderText("03XX-XXXXXXX"), { target: { value: "03001234567" } })
    fireEvent.click(screen.getByRole("button", { name: "Pay with JazzCash" }))
    await advance(0)
}
const payByCard = async () => {
    await open()
    fireEvent.click(screen.getByRole("button", { name: "Card" }))
    fireEvent.change(screen.getByPlaceholderText("Enter amount"), { target: { value: "100" } })
    fireEvent.click(screen.getByRole("button", { name: "Proceed to Payment" }))
    await advance(0)
}
const signIn = (id: string) => act(() => useAuthStore.setState({ user: { id } as AuthUser }))
const tryAgain = () => screen.queryByRole("button", { name: "Try Again" })
const expectConfirming = () => {
    expect(screen.getByText("Confirming Your Payment")).toBeInTheDocument()
    expect(screen.getByText(/Please do not pay again/)).toBeInTheDocument()
    expect(tryAgain()).not.toBeInTheDocument()
    expect(screen.queryByRole("button", { name: "Pay with JazzCash" })).not.toBeInTheDocument()
}

describe("top-up recovery over HTTP", () => {
    const adapter = apiClient.defaults.adapter

    beforeEach(() => {
        vi.useFakeTimers()
        vi.spyOn(console, "error").mockImplementation(() => {})
        vi.spyOn(console, "warn").mockImplementation(() => {})
        requests = []
        byKey = byRef = payment("PENDING")
        apiClient.defaults.adapter = (async (config: InternalAxiosRequestConfig) => {
            requests.push(config)
            const url = config.url!
            if (url === "/payment/topup") return topUp(config)
            if (url.startsWith("/payment/status/key/")) return byKey(config)
            if (url === "/payment/status/T1") return byRef(config)
            if (url === "/payment/limit") return ok({ max_limit_paisa: 80000 })(config)
            if (url === "/payment/jazzcash-banner") return ok({ enabled: false })(config)
            if (url === "/wallet/balance") return ok({ balance: 0, currency: "PKR" })(config)
            throw new Error(`unexpected request to ${url}`)
        }) as typeof adapter
        useWalletModuleStore.getState().resetPaymentState()
    })
    afterEach(() => {
        cleanup()
        for (const id of ["a", "b"]) {
            signIn(id)
            forgetCardTopUp()
        }
        apiClient.defaults.adapter = adapter
        vi.restoreAllMocks()
        vi.useRealTimers()
    })

    it.each([
        ["times out", timeoutError],
        ["is lost to a network error", networkError],
        ["is a gateway error", refused(502, "GATEWAY_UNAVAILABLE")],
        ["is unreadable", ok({ unexpected: true })],
    ])("finds the original payment when the first response %s", async (_, reply) => {
        topUp = reply
        await pay()
        await advance(10 * 60_000)
        expectConfirming()
        expect(screen.getByText(/reference T1/)).toBeInTheDocument()
        expect(lookups()[0].url).toBe(`/payment/status/key/${sentKey()}`)

        byRef = payment("SUCCESS")
        await advance(10_000)
        expect(screen.getByText("Payment Successful!")).toBeInTheDocument()
        expect(topUps()).toHaveLength(1)
        expect(topUps()[0].timeout).toBe(95_000)
    })

    it("keeps looking while the connection is down", async () => {
        topUp = byKey = networkError
        await pay()
        await advance(10 * 60_000)
        expectConfirming()

        byKey = payment("SUCCESS")
        await advance(10_000)
        expect(screen.getByText("Payment Successful!")).toBeInTheDocument()
        expect(topUps()).toHaveLength(1)
    })

    it("offers a retry with the same key only after repeated lookups find nothing", async () => {
        topUp = networkError
        byKey = notFound
        await pay()
        expect(lookups()).toHaveLength(1)
        expectConfirming()

        await advance(10_000)
        expect(screen.getByText(/could not find this payment/)).toBeInTheDocument()
        expect(topUps()).toHaveLength(1)

        topUp = payment("SUCCESS")
        fireEvent.click(tryAgain()!)
        fireEvent.click(screen.getByRole("button", { name: "Pay with JazzCash" }))
        await advance(0)
        expect(screen.getByText("Payment Successful!")).toBeInTheDocument()
        expect(sentKey(1)).toBe(sentKey(0))
    })

    const retry = async () => {
        fireEvent.click(tryAgain()!)
        expect(screen.getByPlaceholderText("Enter amount")).toHaveValue(100)
        expect(screen.getByPlaceholderText("03XX-XXXXXXX")).toHaveValue("03001234567")
        fireEvent.click(screen.getByRole("button", { name: "Pay with JazzCash" }))
        await advance(0)
    }

    it.each([
        ["at once", payment("FAILED"), 0],
        ["while waiting for approval", payment("PENDING"), 1_000],
        ["after an unknown status", payment("UNKNOWN"), 1_000],
        ["after a lost response", networkError, 0],
        ["after a timeout", timeoutError, 0],
    ])("retries with a new key once the payment has failed %s", async (_, reply, wait) => {
        topUp = reply
        byKey = byRef = payment("FAILED")
        await pay()
        await advance(wait)
        expect(screen.getByText("Payment Failed")).toBeInTheDocument()

        topUp = payment("SUCCESS", { txn_ref_no: "T2" })
        await retry()
        expect(screen.getByText("Payment Successful!")).toBeInTheDocument()
        expect(topUps()).toHaveLength(2)
        expect(sentKey(1)).not.toBe(sentKey(0))
    })

    it("retries a refused request with the same key", async () => {
        topUp = refused(400, "INVALID_PHONE")
        await pay()
        await retry()
        expect(topUps()).toHaveLength(2)
        expect(sentKey(1)).toBe(sentKey(0))
    })

    it.each([
        ["times out", timeoutError],
        ["is lost", networkError],
        ["is unknown", payment("UNKNOWN")],
    ])("offers no retry when the first response %s and the payment succeeds late", async (_, reply) => {
        topUp = reply
        byKey = byRef = payment("UNKNOWN")
        await pay()
        await advance(10 * 60_000)
        expectConfirming()
        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(sentKey())

        byRef = payment("SUCCESS")
        await advance(10_000)
        expect(screen.getByText("Payment Successful!")).toBeInTheDocument()
        expect(topUps()).toHaveLength(1)
    })

    it("treats UNKNOWN as still open", async () => {
        topUp = payment("UNKNOWN")
        await pay()
        expect(screen.getByText("Waiting for Approval...")).toBeInTheDocument()

        byRef = payment("SUCCESS")
        await advance(1_000)
        expect(screen.getByText("Payment Successful!")).toBeInTheDocument()
    })

    it.each([
        ["TOPUPS_UNAVAILABLE", 503, /JazzCash is currently down/],
        ["INVALID_PHONE", 400, /valid phone number/],
    ])("fails at once on %s, which charges nothing", async (code, status, message) => {
        topUp = refused(status, code)
        await pay()
        expect(screen.getByText(message)).toBeInTheDocument()
        expect(tryAgain()).toBeInTheDocument()
        await advance(60_000)
        expect(lookups()).toHaveLength(0)
    })

    it("recovers a response lost while the user was on another page", async () => {
        let drop!: () => void
        topUp = (config) => new Promise((_, reject) => { drop = () => reject(new AxiosError("Network Error", "ERR_NETWORK", config)) })
        await pay()
        cleanup()
        drop()
        await advance(10 * 60_000)
        expect(topUps()[0].signal).toBeUndefined()

        byKey = payment("SUCCESS")
        await open()
        await advance(0)
        expect(screen.getByText("Payment Successful!")).toBeInTheDocument()
        expect(topUps()).toHaveLength(1)
    })

    it("keeps one countdown and one polling loop across pages", async () => {
        topUp = payment("PENDING")
        await pay()
        await advance(500)
        for (let i = 0; i < 3; i++) {
            cleanup()
            await open()
        }
        const before = sent("/payment/status/T1").length
        await advance(10_000)
        expect(sent("/payment/status/T1").length - before).toBe(10)

        cleanup()
        await advance(170_000)
        expect(sent("/payment/status/T1").length - before).toBe(10)
        await open()
        expectConfirming()
    })

    it.each([
        ["success", payment("SUCCESS"), "Payment Successful!"],
        ["failure", payment("FAILED"), "Payment Failed"],
    ])("starts afresh after a %s the user has already seen", async (_, reply, title) => {
        const success = vi.spyOn(toast, "success")
        topUp = reply
        await pay()
        expect(screen.getByText(title)).toBeInTheDocument()
        success.mockClear()

        cleanup()
        await open()
        expect(screen.queryByText(title)).not.toBeInTheDocument()
        expect(screen.getByPlaceholderText("Enter amount")).toHaveValue(null)
        expect(success).not.toHaveBeenCalled()

        cleanup()
        await pay()
        expect(topUps()).toHaveLength(2)
        expect(sentKey(1)).not.toBe(sentKey(0))
    })

    it("shows a success that arrived while the user was away, once", async () => {
        const success = vi.spyOn(toast, "success")
        let reply!: (value: unknown) => void
        topUp = () => new Promise((resolve) => { reply = resolve })
        await pay()
        cleanup()
        reply(await payment("SUCCESS")(topUps()[0]))
        await advance(0)

        await open()
        expect(screen.getByText("RS 100 has been added to your wallet.")).toBeInTheDocument()
        expect(success.mock.calls).toEqual([["G-Bux 100 added to wallet!"]])

        cleanup()
        await open()
        expect(screen.getByRole("button", { name: "Pay with JazzCash" })).toBeInTheDocument()
    })

    it("shows a failure that arrived while the user was away, and can retry it", async () => {
        let fail!: () => void
        topUp = (config) => new Promise((_, reject) => { fail = () => refused(400, "INVALID_PHONE")(config).catch(reject) })
        await pay()
        cleanup()
        fail()
        await advance(0)

        await open()
        expect(screen.getByText(/valid phone number/)).toBeInTheDocument()
        fireEvent.click(tryAgain()!)
        expect(screen.getByPlaceholderText("Enter amount")).toHaveValue(100)
        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(sentKey())
    })

    it("locks the form, and so the key, while a payment is open", async () => {
        topUp = networkError
        await pay()
        expect(screen.getByPlaceholderText("Enter amount")).toBeDisabled()
        expect(screen.getByRole("button", { name: "Card" })).toBeDisabled()
        expect(useWalletModuleStore.getState().formData.idempotency_key).toBe(sentKey())
    })

    it("does not show the payment to another account", async () => {
        let reply!: (value: unknown) => void
        topUp = () => new Promise((resolve) => { reply = resolve })
        signIn("a")
        await pay()

        act(() => useAuthStore.setState({ user: null }))
        signIn("a")
        expect(screen.getByText("Waiting for Approval...")).toBeInTheDocument()

        signIn("b")
        reply(await payment("SUCCESS")(topUps()[0]))
        await advance(20_000)
        expect(screen.getByRole("button", { name: "Pay with JazzCash" })).toBeInTheDocument()
        expect(screen.queryByText("Payment Successful!")).not.toBeInTheDocument()
        expect(lookups()).toHaveLength(0)
    })

    // A hash stands in for the payment page, because jsdom cannot leave the current one.
    const cardPage = ok({ id: "1", txn_ref_no: "T1", status: "PENDING", paymentMethod: "CARD", redirect: "#card-page" })

    describe("card payment", () => {
        let finish!: (reply: Reply) => Promise<void>

        beforeEach(async () => {
            window.location.hash = ""
            vi.spyOn(toast, "info")
            vi.spyOn(toast, "error")
            topUp = (config) => new Promise((resolve, reject) => {
                finish = async (reply) => {
                    reply(config).then(resolve, reject)
                    await advance(0)
                }
            })
            signIn("a")
            await payByCard()
            expect(topUps()).toHaveLength(1)
        })
        afterEach(() => {
            window.location.hash = ""
        })

        it("opens the payment page while the session is unchanged", async () => {
            await finish(cardPage)
            expect(window.location.hash).toBe("#card-page")
        })

        it("shows a failure while the session is unchanged", async () => {
            await finish(networkError)
            expect(toast.error).toHaveBeenCalledTimes(1)
        })

        // The first case is another tab signing in before this tab hears about it.
        it.each([
            ["another tab changes the session", () => bumpAuthSessionGeneration()],
            ["another account signs in", () => { bumpAuthSessionGeneration(); signIn("b") }],
            ["the user signs out", () => {
                bumpAuthSessionGeneration()
                act(() => useAuthStore.setState({ user: null }))
                cleanup()
            }],
        ])("ignores a late reply after %s", async (_, changeSession) => {
            changeSession()
            const bannerChecks = sent("/payment/jazzcash-banner").length
            await finish(cardPage)
            expect(window.location.hash).toBe("")
            expect(toast.info).not.toHaveBeenCalled()
            expect(toast.error).not.toHaveBeenCalled()
            expect(sent("/payment/jazzcash-banner")).toHaveLength(bannerChecks)
        })

        it("ignores a late failure after another account signs in", async () => {
            bumpAuthSessionGeneration()
            signIn("b")
            const bannerChecks = sent("/payment/jazzcash-banner").length
            await finish(networkError)
            expect(toast.error).not.toHaveBeenCalled()
            expect(sent("/payment/jazzcash-banner")).toHaveLength(bannerChecks)
        })
    })

    describe("card payment recovery", () => {
        const proceed = () => screen.getByRole("button", { name: "Proceed to Payment" })
        const endSession = () => act(() => useAuthStore.getState().signOut())
        const startSession = (id: string) => {
            bumpAuthSessionGeneration()
            act(() => useAuthStore.setState({ authSessionGeneration: getAuthSessionGeneration() }))
            signIn(id)
        }
        const form = () => useWalletModuleStore.getState().formData
        const retryCard = async () => {
            fireEvent.click(proceed())
            await advance(0)
        }

        beforeEach(() => {
            window.location.hash = ""
            vi.spyOn(toast, "info")
            vi.spyOn(toast, "error")
            vi.spyOn(toast, "success")
            act(() => useAuthStore.setState({ user: null }))
        })
        afterEach(() => { window.location.hash = "" })

        describe.each([
            ["signs out", false],
            ["is replaced by B", true],
        ])("when A %s", (_, bSignsIn) => {
            it.each([
                ["a late success", cardPage],
                ["a lost response", networkError],
            ])("keeps the original key for A after %s", async (_, reply) => {
                let finish!: () => void
                topUp = (config) => new Promise((resolve, reject) => { finish = () => reply(config).then(resolve, reject) })
                startSession("a")
                await payByCard()
                const key = sentKey()

                cleanup()
                endSession()
                if (bSignsIn) {
                    startSession("b")
                    await open()
                }
                const before = useWalletModuleStore.getState()
                finish()
                await advance(0)
                expect(useWalletModuleStore.getState()).toBe(before)
                expect(form().idempotency_key).not.toBe(key)
                expect(form().amount).toBe("")
                expect(window.location.hash).toBe("")
                expect(toast.info).not.toHaveBeenCalled()
                expect(toast.error).not.toHaveBeenCalled()

                if (bSignsIn) {
                    cleanup()
                    endSession()
                }
                startSession("a")
                await open()
                expect(screen.getByPlaceholderText("Enter amount")).toHaveValue(100)
                topUp = cardPage
                await retryCard()
                expect(sentKey(1)).toBe(key)
                expect(window.location.hash).toBe("#card-page")
            })
        })

        it("gives each account only its own key", async () => {
            topUp = networkError
            startSession("a")
            await payByCard()
            cleanup()
            startSession("b")
            await payByCard()
            cleanup()
            startSession("a")
            await open()
            expect(form().idempotency_key).toBe(sentKey(0))
            expect(sentKey(1)).not.toBe(sentKey(0))
        })

        it("keeps the key when the user leaves the page and returns", async () => {
            topUp = networkError
            startSession("a")
            await payByCard()
            cleanup()
            await open()
            expect(form().idempotency_key).toBe(sentKey())
        })

        const retryAfterLostResponse = async (reply: Reply) => {
            topUp = networkError
            startSession("a")
            await payByCard()
            vi.mocked(toast.error).mockClear()
            topUp = reply
            await retryCard()
            expect(sentKey(1)).toBe(sentKey(0))
            expect(window.location.hash).toBe("")
        }
        const card = (status: string, extra = {}) => payment(status, { paymentMethod: "CARD", ...extra })

        it.each([
            ["is unclear", card("UNKNOWN")],
            ["is paid but not credited", card("PENDING", { credit_pending: true, redirect: "#card-page" })],
        ])("keeps the key and opens no page when the payment %s", async (_, reply) => {
            await retryAfterLostResponse(reply)
            expect(toast.info).toHaveBeenCalledTimes(1)
            expect(toast.error).not.toHaveBeenCalled()
            expect(form().idempotency_key).toBe(sentKey(0))
        })

        describe("while the outcome is unknown", () => {
            const amount = () => screen.getByPlaceholderText("Enter amount")
            const cardButton = () => screen.getByRole("button", { name: "Card" })
            const startNew = () => screen.queryByRole("button", { name: "Start a new top-up" })
            const edit = (value: string) => fireEvent.change(amount(), { target: { value } })
            const lose = async (reply: Reply = networkError) => {
                topUp = reply
                startSession("a")
                await payByCard()
            }

            it.each([
                ["a lost response", networkError],
                ["an unknown result", card("UNKNOWN")],
                ["too many requests", refused(429, "RATE_LIMITED")],
            ])("sends the same key after %s, whatever the user clicks or types", async (_, reply) => {
                await lose(reply)
                expect(amount()).toBeDisabled()
                expect(cardButton()).toBeDisabled()

                // The store refuses too, so no other caller can replace the key.
                fireEvent.click(cardButton())
                act(() => {
                    const { setMethod, setAmount } = useWalletModuleStore.getState()
                    setMethod("CARD")
                    setMethod("MWALLET")
                    setAmount("200")
                    setAmount("100")
                })
                topUp = cardPage
                await retryCard()
                expect(topUps().map(({ data }) => JSON.parse(data))).toEqual([
                    { idempotency_key: sentKey(), amount: 100, method: "CARD" },
                    { idempotency_key: sentKey(), amount: 100, method: "CARD" },
                ])
                expect(window.location.hash).toBe("#card-page")
            })

            it("locks the form while the first request is in flight", async () => {
                await lose(() => new Promise(() => {}))
                expect(amount()).toBeDisabled()
                expect(startNew()).not.toBeInTheDocument()
            })

            it("checks a payment that already reached the balance limit", async () => {
                await lose()
                act(() => useWalletModuleStore.setState({ balance: 800 }))
                topUp = card("SUCCESS")
                await retryCard()
                expect(topUps()).toHaveLength(2)
                expect(toast.success).toHaveBeenCalledTimes(1)
            })

            it("unlocks after a refusal, which records nothing", async () => {
                await lose(refused(400, "INVALID_INPUT"))
                expect(amount()).toBeEnabled()
                edit("50")
                topUp = cardPage
                await retryCard()
                expect(sentKey(1)).not.toBe(sentKey(0))
            })

            it("does not lock an amount that was never sent", async () => {
                startSession("a")
                await open()
                fireEvent.click(cardButton())
                edit("0.5")
                await retryCard()
                expect(topUps()).toHaveLength(0)
                expect(toast.error).toHaveBeenCalledTimes(1)
                expect(amount()).toBeEnabled()
            })

            it("starts a new top-up only after the user confirms", async () => {
                await lose()
                fireEvent.click(startNew()!)
                expect(screen.getByText(/could charge you twice/)).toBeInTheDocument()
                fireEvent.click(screen.getByRole("button", { name: "Keep this top-up" }))
                expect(form().idempotency_key).toBe(sentKey())

                fireEvent.click(startNew()!)
                fireEvent.click(screen.getByRole("button", { name: "Start new" }))
                expect(amount()).toBeEnabled()
                expect(startNew()).not.toBeInTheDocument()
                cleanup()
                await open()
                expect(form().amount).toBe("")
                expect(form().idempotency_key).not.toBe(sentKey())
            })

            it("does not lock another account's form", async () => {
                await lose()
                cleanup()
                startSession("b")
                await open()
                expect(amount()).toBeEnabled()
                expect(startNew()).not.toBeInTheDocument()
            })
        })

        it("keeps the key when the selected method is clicked again", async () => {
            startSession("a")
            await open()
            fireEvent.click(screen.getByRole("button", { name: "Card" }))
            const key = form().idempotency_key
            fireEvent.click(screen.getByRole("button", { name: "Card" }))
            expect(form().idempotency_key).toBe(key)
        })

        it("starts afresh once the payment has succeeded", async () => {
            await retryAfterLostResponse(card("SUCCESS"))
            expect(toast.success).toHaveBeenCalledTimes(1)
            expect(toast.error).not.toHaveBeenCalled()
            expect(form()).toMatchObject({ amount: "" })
            cleanup()
            await open()
            expect(form().idempotency_key).not.toBe(sentKey(0))
        })

        it("uses a new key once the payment has failed", async () => {
            await retryAfterLostResponse(card("FAILED", { message: "Card has expired. Please use a valid card" }))
            expect(toast.error).toHaveBeenCalledWith("Card has expired. Please use a valid card")
            topUp = cardPage
            await retryCard()
            expect(sentKey(2)).not.toBe(sentKey(0))
            expect(window.location.hash).toBe("#card-page")
        })
    })

    // React stops the old polling loop one microtask after the account changes. The switch is
    // tried at every step of the reply's way back, so that it also lands inside that gap.
    it.each([
        ["reference", "success", payment("SUCCESS")],
        ["reference", "failure", payment("FAILED")],
        ["key", "success", payment("SUCCESS")],
        ["key", "open payment", payment("PENDING")],
        ["key", "missing payment", notFound],
    ])("drops a status check by %s that returns a %s while another account signs in", async (kind, _, result) => {
        const path = kind === "key" ? "/payment/status/key/" : "/payment/status/T1"
        const cleared = { status: "idle", txnRefNo: null, errorMessage: null }
        let sawReplyFirst = false

        for (let steps = 0; !sawReplyFirst; steps++) {
            expect(steps).toBeLessThan(60)
            signIn("a")
            topUp = kind === "key" ? networkError : payment("PENDING")
            byKey = notFound
            await pay()

            let finish!: () => void
            byKey = byRef = (config) =>
                new Promise((resolve, reject) => { finish = () => result(config).then(resolve, reject) })
            await advance(kind === "key" ? 10_000 : 1_000)
            const checks = sent(path).length
            const balanceRequests = sent("/wallet/balance").length
            const open = useWalletModuleStore.getState()

            finish()
            for (let i = 0; i < steps; i++) await Promise.resolve()
            // Once the reply is applied before the switch, every earlier step has been tried.
            const now = useWalletModuleStore.getState()
            sawReplyFirst = now.status !== open.status || now.txnRefNo !== open.txnRefNo
            useAuthStore.setState({ user: { id: "b" } as AuthUser })

            await advance(0)
            expect(useWalletModuleStore.getState(), `after ${steps} steps`).toMatchObject(cleared)
            await advance(20_000)
            expect(useWalletModuleStore.getState()).toMatchObject(cleared)
            // A reply applied before the switch may refresh its own balance.
            if (!sawReplyFirst) expect(sent("/wallet/balance")).toHaveLength(balanceRequests)
            expect(sent(path)).toHaveLength(checks)
            cleanup()
        }
    }, 30_000)
})
