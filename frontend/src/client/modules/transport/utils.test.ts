import { describe, expect, it } from "vitest"
import type { TripStop } from "./validators"
import { filterPickupOptions, statusBadge } from "./utils"

describe("statusBadge", () => {
    it("returns known labels and classes for trip statuses", () => {
        expect(statusBadge("OPEN")).toEqual({
            label: "Open",
            cls: "bg-green-100 text-green-800",
        })
        expect(statusBadge("FULL")).toEqual({
            label: "Full",
            cls: "bg-red-100 text-red-800",
        })
    })

    it("falls back to the raw status for unknown values", () => {
        expect(statusBadge("MAINTENANCE")).toEqual({
            label: "MAINTENANCE",
            cls: "bg-gray-100 text-gray-700",
        })
    })
})

describe("filterPickupOptions", () => {
    const stops: TripStop[] = [
        { stop_id: "a", stop_name: "Stop A", sequence: 1 },
        { stop_id: "b", stop_name: "Stop B", sequence: 2 },
        { stop_id: "c", stop_name: "Stop C", sequence: 3 },
    ] as TripStop[]

    it("returns stops before the selected dropoff sequence", () => {
        const options = filterPickupOptions(stops, "c")
        expect(options.map((o) => o.value)).toEqual(["a", "b"])
    })

    it("returns all stop options when dropoff is not set", () => {
        const options = filterPickupOptions(stops, null)
        expect(options.map((o) => o.value)).toEqual(["a", "b", "c"])
    })
})