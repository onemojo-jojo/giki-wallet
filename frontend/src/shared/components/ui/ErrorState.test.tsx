import { describe, expect, it, vi } from "vitest"
import { render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { ErrorState } from "./ErrorState"

describe("ErrorState", () => {
    it("shows the default message when none is provided", () => {
        render(<ErrorState />)
        expect(screen.getByText("Something went wrong")).toBeInTheDocument()
        expect(screen.queryByRole("button", { name: "Try Again" })).not.toBeInTheDocument()
    })

    it("invokes onRetry when the user clicks Try Again", async () => {
        const user = userEvent.setup()
        const onRetry = vi.fn()
        render(<ErrorState message="Load failed" onRetry={onRetry} />)

        expect(screen.getByText("Load failed")).toBeInTheDocument()
        await user.click(screen.getByRole("button", { name: "Try Again" }))
        expect(onRetry).toHaveBeenCalledTimes(1)
    })
})