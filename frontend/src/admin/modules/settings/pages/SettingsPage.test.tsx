import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { cleanup, render, screen } from "@testing-library/react"
import userEvent from "@testing-library/user-event"
import { settingsService } from "../service"
import { SettingsPage } from "./SettingsPage"

vi.mock("../service", () => ({
    settingsService: { getConfigs: vi.fn(), updateConfig: vi.fn() },
}))

const config = (value: string) => ({
    key: "JAZZCASH_DOWN_BANNER",
    value,
    description: "Show the banner",
    updated_at: "2026-12-23T00:00:00Z",
})

describe("SettingsPage JazzCash banner switch", () => {
    beforeEach(() => vi.resetAllMocks())
    afterEach(cleanup)

    it.each([
        ["on", "false", "true"],
        ["off", "true", "false"],
    ])("turns the banner %s", async (_, before, after) => {
        vi.mocked(settingsService.getConfigs)
            .mockResolvedValueOnce([config(before)])
            .mockResolvedValue([config(after)])
        vi.mocked(settingsService.updateConfig).mockResolvedValue()
        render(<SettingsPage />)

        const toggle = await screen.findByRole("switch", { name: "Show JazzCash down banner" })
        expect(toggle).toHaveAttribute("aria-checked", before)
        await userEvent.click(toggle)

        expect(settingsService.updateConfig).toHaveBeenCalledWith("JAZZCASH_DOWN_BANNER", after)
        expect(await screen.findByText(after === "true" ? "Banner is on" : "Banner is off")).toBeInTheDocument()
    })
})
